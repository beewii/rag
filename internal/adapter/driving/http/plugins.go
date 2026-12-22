package httpadapter

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/a-h/templ"

	"github.com/beewii/rag/internal/adapter/driving/http/components/appshell"
	plugindomain "github.com/beewii/rag/internal/core/plugins/domain"
	"github.com/beewii/rag/pkg/pluginsdk"
)

var (
	// ErrPluginNotFound reports an unknown plugin or one that serves no UI.
	ErrPluginNotFound = errors.New("plugin not found")
	// ErrPluginUnavailable reports a plugin that cannot answer now.
	ErrPluginUnavailable = errors.New("plugin unavailable")
)

// PluginTarget is where the UI of a running plugin listens, on 127.0.0.1, and
// the token every request to it carries.
type PluginTarget struct {
	Port  uint32
	Token string
	// DisplayName and Manifest are those of the process that serves the
	// target: its routes, permissions and redirect origins decide the
	// request.
	DisplayName string
	Manifest    pluginsdk.Manifest
}

// PluginInfo describes a loaded plugin for the consoles.
type PluginInfo struct {
	Name        string
	Version     string
	DisplayName string
	Description string
	HasUI       bool
	Manifest    pluginsdk.Manifest
}

// PluginHost lists the loaded plugins and resolves the UI target of one of
// the given scope; it returns errors wrapping ErrPluginNotFound, also for a
// plugin of another scope, or ErrPluginUnavailable. GrantedPermissions
// returns, by plugin, the permission keys granted to any of roles, which
// count only while the live plugin declares them.
type PluginHost interface {
	List() []PluginInfo
	UITarget(ctx context.Context, name string, scope pluginsdk.Scope) (PluginTarget, error)
	GrantedPermissions(ctx context.Context, roles []string) (map[string][]string, error)
}

// pluginMount is where a plugin UI is served and who it is served to: the
// public base path, the number of path segments before the plugin path, the
// scope a plugin needs there, and the identity headers the host states.
type pluginMount struct {
	name     string
	basePath string
	segments int
	scope    pluginsdk.Scope
	identity func(http.Header)
	host     pluginsdk.RouteHost
	// tenantID is the tenant a tenant plugin serves the request for: the
	// plugin must be active there.
	tenantID string
	// public marks an anonymous route of host: it is served only while the
	// plugin declares the path anonymous, and keeps its own Cache-Control.
	public    bool
	prefix    string
	exactRoot bool
	// access is the route access a signed-in mount serves: the most specific
	// route of the path must have it. roles are the viewer's roles there,
	// which the route permission must be granted to.
	access pluginsdk.RouteAccess
	roles  []string
	// frame renders the content of a route that is not FullDocument in the
	// shell of the mount.
	frame func(r *http.Request, frame pluginFrame) (page, fragment templ.Component)
}

// pluginResponseHeaders are the upstream headers the host never relays: a
// plugin sets no cookie, and the host's security headers are the only ones.
var pluginResponseHeaders = []string{
	"Set-Cookie", "Content-Security-Policy", "Content-Security-Policy-Report-Only", "X-Frame-Options",
	"X-Content-Type-Options", "Referrer-Policy", "Permissions-Policy", "Strict-Transport-Security",
	"Cross-Origin-Opener-Policy", "Cross-Origin-Embedder-Policy", "Cross-Origin-Resource-Policy", "X-Request-Id",
	"Cache-Control", "Expires", "Pragma",
	// Clear-Site-Data would sign the owner out of the host; Refresh would
	// navigate past the Location confinement; Service-Worker-Allowed would let
	// a plugin worker control host pages.
	"Clear-Site-Data", "Refresh", "Service-Worker-Allowed",
}

// pluginNavigationHeaders carry an HTMX navigation target, which the host
// confines under the plugin base path like Location.
var pluginNavigationHeaders = []string{"HX-Redirect", "HX-Location", "HX-Push", "HX-Push-Url", "HX-Replace-Url"}

// pluginHistoryHeaders accept false, which skips the history update.
var pluginHistoryHeaders = map[string]bool{"HX-Push": true, "HX-Push-Url": true, "HX-Replace-Url": true}

var errPluginLocation = errors.New("plugin redirect outside its base path")

// escapedOctet is an escape left in a path once decoded, which a plugin
// decoding again would read as another character.
var escapedOctet = regexp.MustCompile(`%[0-9A-Fa-f]{2}`)

// pluginRequestTimeout bounds a whole plugin exchange, body included, like
// the public server's write timeout: a plugin that stops writing after its
// headers must not hold the request.
const pluginRequestTimeout = 30 * time.Second

func newPluginTransport() http.RoundTripper {
	return withoutInterimResponses{timeout: pluginRequestTimeout, base: &http.Transport{
		Proxy:                 nil,
		DialContext:           (&net.Dialer{Timeout: 2 * time.Second}).DialContext,
		ResponseHeaderTimeout: 15 * time.Second,
		MaxIdleConnsPerHost:   4,
		IdleConnTimeout:       90 * time.Second,
	}}
}

// withoutInterimResponses sends a request in a context without the client
// trace ReverseProxy installs, so the transport skips 1xx responses instead
// of relaying them: ReverseProxy would copy their headers past
// ModifyResponse, then clear the host's own headers. Cancellation of the
// incoming request still reaches the transport, and the exchange ends after
// timeout.
type withoutInterimResponses struct {
	base    http.RoundTripper
	timeout time.Duration
}

func (t withoutInterimResponses) RoundTrip(request *http.Request) (*http.Response, error) {
	ctx, cancel := context.WithTimeout(context.Background(), t.timeout)
	stop := context.AfterFunc(request.Context(), cancel)
	response, err := t.base.RoundTrip(request.WithContext(ctx))
	if err != nil {
		stop()
		cancel()
		return nil, err
	}
	response.Body = &cancelOnClose{ReadCloser: response.Body, release: func() { stop(); cancel() }}
	return response, nil
}

// withoutTrailers drops the trailers the transport records once the body is
// read, before ReverseProxy relays them.
type withoutTrailers struct {
	io.ReadCloser
	response *http.Response
}

func (b *withoutTrailers) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil {
		b.response.Trailer = nil
	}
	return n, err
}

type cancelOnClose struct {
	io.ReadCloser
	release func()
}

func (b *cancelOnClose) Close() error {
	err := b.ReadCloser.Close()
	b.release()
	return err
}

// pluginProxy forwards a request under /plugins/{plugin}/ to an
// administration route of a tenant plugin, for the tenant user asking, with
// the tenant role.
func (h *handler) pluginProxy(w http.ResponseWriter, r *http.Request) {
	name, actor := r.PathValue("plugin"), actorFromRequest(r)
	h.proxyPlugin(w, r, pluginMount{name: name, basePath: "/plugins/" + name + "/", segments: 2, scope: pluginsdk.ScopeTenant, host: pluginsdk.RouteHostTenant, tenantID: actor.TenantID, access: pluginsdk.RouteAccessAdmin, roles: tenantPluginRoles(r), identity: func(header http.Header) {
		header.Set(pluginsdk.HeaderTenantID, actor.TenantID)
		header.Set(pluginsdk.HeaderUserID, actor.UserID)
	}, frame: h.tenantConsoleFrame})
}

// organizationPluginProxy forwards a request under
// /o/{organizationSlug}/plugins/{plugin}/ to a member route of a tenant
// plugin, for a member of the organization, with the tenant role and the
// organization role.
func (h *handler) organizationPluginProxy(w http.ResponseWriter, r *http.Request) {
	name, actor, access := r.PathValue("plugin"), actorFromRequest(r), organizationAccessFromRequest(r)
	h.proxyPlugin(w, r, pluginMount{name: name, basePath: "/o/" + access.Organization.Slug + "/plugins/" + name + "/", segments: 4, scope: pluginsdk.ScopeTenant, host: pluginsdk.RouteHostTenant, tenantID: actor.TenantID, access: pluginsdk.RouteAccessMember, roles: organizationPluginRoles(r, access), identity: func(header http.Header) {
		header.Set(pluginsdk.HeaderTenantID, actor.TenantID)
		header.Set(pluginsdk.HeaderUserID, actor.UserID)
		header.Set(pluginsdk.HeaderOrganizationID, access.Organization.ID)
	}, frame: h.organizationFrame(access)})
}

// platformPluginProxy forwards a request under /platform/plugins/{plugin}/
// to an administration route of a platform plugin, for the platform
// administrator asking. It names no tenant or user, even for an
// administrator who owns a tenant.
func (h *handler) platformPluginProxy(w http.ResponseWriter, r *http.Request) {
	name, actor := r.PathValue("plugin"), platformActor(r)
	h.proxyPlugin(w, r, pluginMount{name: name, basePath: "/platform/plugins/" + name + "/", segments: 3, scope: pluginsdk.ScopePlatform, host: pluginsdk.RouteHostBase, access: pluginsdk.RouteAccessAdmin, roles: h.platformPluginRoles(r), identity: func(header http.Header) {
		header.Set(pluginsdk.HeaderPrincipalID, actor.PrincipalID)
		header.Set(pluginsdk.HeaderPlatformRole, actor.PlatformRole)
	}, frame: h.baseFrame(pluginsdk.RouteAccessAdmin)})
}

// principalPluginProxy forwards a request under /me/plugins/{plugin}/ on the
// base host to a principal route of a platform plugin, for any signed-in
// principal. It states the principal only: no tenant, user, organization or
// platform role, even when the session has selected a tenant; the platform
// role still counts for the grants.
func (h *handler) principalPluginProxy(w http.ResponseWriter, r *http.Request) {
	name, principal := r.PathValue("plugin"), identityFromRequest(r).PrincipalID
	h.proxyPlugin(w, r, pluginMount{name: name, basePath: "/me/plugins/" + name + "/", segments: 3, scope: pluginsdk.ScopePlatform, host: pluginsdk.RouteHostBase, access: pluginsdk.RouteAccessPrincipal, roles: h.platformPluginRoles(r), identity: func(header http.Header) {
		header.Set(pluginsdk.HeaderPrincipalID, principal)
	}, frame: h.baseFrame(pluginsdk.RouteAccessPrincipal)})
}

// proxyPlugin forwards a request under a mount to the plugin UI. It runs
// after authentication and the access check, inside every global middleware.
// The client's credentials never reach the plugin: the host states who is
// asking through its own headers.
func (h *handler) proxyPlugin(w http.ResponseWriter, r *http.Request, mount pluginMount) {
	name := mount.name
	// The body is read first so an oversized one is refused before the
	// plugin is resolved, which may restart it, or sees anything.
	body, err := io.ReadAll(r.Body)
	if err != nil {
		w.Header().Set("Cache-Control", "no-store")
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			http.Error(w, http.StatusText(http.StatusRequestEntityTooLarge), http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, http.StatusText(http.StatusBadRequest), http.StatusBadRequest)
		return
	}
	// A tenant plugin off for the tenant is unknown there, before it is
	// resolved, which may restart it.
	// A public route of a tenant plugin on the base host names no tenant,
	// so no activation decides: the Host service still checks the one of
	// each tenant the plugin then names.
	if mount.scope == pluginsdk.ScopeTenant && !(mount.public && mount.host == pluginsdk.RouteHostBase) {
		active, err := h.activePlugins(r.Context(), mount.tenantID)
		if err != nil {
			h.logger.ErrorContext(r.Context(), "read plugin activations", "plugin", name, "error", err)
			h.pluginNotice(w, r, http.StatusServiceUnavailable, pluginUnavailablePage(), pluginUnavailableMain())
			return
		}
		if !active[name] {
			h.pluginNotice(w, r, http.StatusNotFound, notFoundPage(), notFoundMain())
			return
		}
	}
	target, err := h.plugins.UITarget(r.Context(), name, mount.scope)
	switch {
	case errors.Is(err, ErrPluginNotFound):
		h.pluginNotice(w, r, http.StatusNotFound, notFoundPage(), notFoundMain())
		return
	case err != nil:
		if !errors.Is(err, ErrPluginUnavailable) {
			h.logger.ErrorContext(r.Context(), "resolve plugin UI", "plugin", name, "error", err)
		}
		h.pluginNotice(w, r, http.StatusServiceUnavailable, pluginUnavailablePage(), pluginUnavailableMain())
		return
	}
	upstreamPath, escapedUpstreamPath, err := pluginRequestPath(r.URL, mount.segments)
	if err != nil {
		http.Error(w, http.StatusText(http.StatusBadRequest), http.StatusBadRequest)
		return
	}
	// The check reads the path once decoded, which the plugin must read the
	// same way: a dot or empty segment, or a segment still escaped, could
	// lead it to another path than the one checked.
	if ambiguousPath(upstreamPath, escapedUpstreamPath) {
		h.pluginNotice(w, r, http.StatusNotFound, notFoundPage(), notFoundMain())
		return
	}
	manifest := target.Manifest
	var route pluginsdk.Route
	var permissions []string
	if mount.public {
		// The live process must still declare the prefix the mount comes
		// from, anonymous, and the path must be anonymous for it.
		if !declaresAnonymous(manifest.Routes, mount.host, mount.prefix) || !publicAllowed(manifest.Routes, mount.host, upstreamPath, mount.exactRoot) {
			h.pluginNotice(w, r, http.StatusNotFound, notFoundPage(), notFoundMain())
			return
		}
		route.FullDocument = true
	} else {
		// The most specific route the live process declares decides: a
		// deeper route of another access is never reached from this mount.
		matched, ok := matchRoute(manifest.Routes, mount.host, upstreamPath, false)
		if !ok || matched.Access != mount.access {
			h.pluginNotice(w, r, http.StatusNotFound, notFoundPage(), notFoundMain())
			return
		}
		route = matched
		granted, err := h.plugins.GrantedPermissions(r.Context(), mount.roles)
		if err != nil {
			h.logger.ErrorContext(r.Context(), "read plugin grants", "plugin", name, "error", err)
			h.pluginNotice(w, r, http.StatusServiceUnavailable, pluginUnavailablePage(), pluginUnavailableMain())
			return
		}
		permissions = effectivePermissions(granted[name], manifest)
		if route.Permission != "" && !slices.Contains(permissions, route.Permission) {
			h.pluginNotice(w, r, http.StatusForbidden, forbiddenAdminPage(), forbiddenAdminMain())
			return
		}
	}
	// A framed page is rendered in the shell for a navigation, and relayed
	// as is for the plugin's own HTMX requests, which swap part of it.
	framed := !route.FullDocument && wantsShell(r)
	external := manifest.RedirectOrigins
	if framed && len(external) > 0 && strings.EqualFold(r.Header.Get("HX-Boosted"), "true") && r.Method == http.MethodGet {
		// Its form-action policy only takes effect with a document of its
		// own, which a boosted swap never installs. A history restore gets
		// its fragment: htmx swaps it without reading HX-Redirect, and it
		// restores an entry the document that carries the policy pushed,
		// since links leave such a page without boosting.
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Add("Vary", "HX-Request")
		w.Header().Set("HX-Redirect", r.URL.RequestURI())
		w.WriteHeader(http.StatusOK)
		return
	}
	title := target.DisplayName
	if title == "" {
		title = name
	}
	basePath := mount.basePath
	requestID, _ := r.Context().Value(requestIDKey).(string)
	upstream := "127.0.0.1:" + strconv.FormatUint(uint64(target.Port), 10)
	proxy := &httputil.ReverseProxy{
		Transport: h.pluginTransport,
		Rewrite: func(proxied *httputil.ProxyRequest) {
			out := proxied.Out
			out.URL.Scheme, out.URL.Host, out.Host = "http", upstream, upstream
			out.URL.Path, out.URL.RawPath = upstreamPath, escapedUpstreamPath
			out.URL.RawQuery = r.URL.RawQuery
			for header := range out.Header {
				// delete, not Del: Del canonicalizes the key and would miss a
				// field stored under another spelling.
				if strings.HasPrefix(http.CanonicalHeaderKey(header), http.CanonicalHeaderKey(pluginsdk.HeaderPrefix)) {
					delete(out.Header, header)
				}
			}
			out.Header.Del("Cookie")
			out.Header.Del("Authorization")
			out.Header.Del("Proxy-Authorization")
			mount.identity(out.Header)
			out.Header.Set(pluginsdk.HeaderLocale, lang(r.Context()))
			out.Header.Set(pluginsdk.HeaderBasePath, basePath)
			out.Header.Set(pluginsdk.HeaderRequestID, requestID)
			out.Header.Set(pluginsdk.HeaderSourceURL, h.sourceCodeURL)
			out.Header.Set(pluginsdk.HeaderTheme, themeFromContext(r.Context()))
			// The host of the request named the base origin or an active
			// tenant, or dispatch would not have routed it here.
			out.Header.Set(pluginsdk.HeaderOrigin, h.trustedTenantURL(tenantHostname(r), ""))
			out.Header.Set(pluginsdk.HeaderBaseOrigin, h.sharedURL("", nil))
			out.Header.Set(pluginsdk.HeaderToken, target.Token)
			if !mount.public {
				out.Header.Set(pluginsdk.HeaderPermissions, strings.Join(permissions, ","))
			}
			// A framed page is read whole, as the host renders it: the host
			// never decodes a compressed one, and a range of the client
			// names bytes of the host document, not of the plugin content.
			if framed {
				out.Header.Del("Accept-Encoding")
				out.Header.Del("Range")
				out.Header.Del("If-Range")
			}
			// Trailers of the client request would carry fields past this
			// filter; an empty body is sent without chunking, which carries
			// them.
			out.Trailer = nil
			out.Body, out.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
			if len(body) == 0 {
				out.Body = http.NoBody
			}
			out.TransferEncoding = nil
		},
		ModifyResponse: func(response *http.Response) error {
			cacheControl := strings.Join(response.Header.Values("Cache-Control"), ", ")
			for _, header := range pluginResponseHeaders {
				response.Header.Del(header)
			}
			// Trailers would carry fields past this filter after the body.
			response.Trailer = nil
			response.Header.Del("Trailer")
			response.Body = &withoutTrailers{ReadCloser: response.Body, response: response}
			// Console pages are private: no cache may keep one. A public page
			// keeps the plugin's choice, no-store by default, and varies with
			// HX-Request, which selects the document or the fragment.
			switch {
			case !mount.public || cacheControl == "":
				response.Header.Set("Cache-Control", "no-store")
			default:
				response.Header.Set("Cache-Control", cacheControl)
			}
			for header := range response.Header {
				if strings.HasPrefix(http.CanonicalHeaderKey(header), http.CanonicalHeaderKey(pluginsdk.HeaderPrefix)) {
					delete(response.Header, header)
				}
			}
			if location := response.Header.Get("Location"); location != "" {
				confined, ok := confinePluginLocation(location, response.Request.URL, basePath)
				switch {
				case ok:
					response.Header.Set("Location", confined)
				case !declaredRedirect(location, external):
					return fmt.Errorf("%w: %s", errPluginLocation, redirectOrigin(location))
				}
			}
			for _, header := range pluginNavigationHeaders {
				value := response.Header.Get(header)
				if value == "" || (value == "false" && pluginHistoryHeaders[header]) {
					continue
				}
				if confined, ok := confinePluginNavigation(value, response.Request.URL, basePath); ok {
					response.Header.Set(header, confined)
				} else if header != "HX-Redirect" || !declaredRedirect(value, external) {
					response.Header.Del(header)
				}
			}
			if framed {
				return h.framePluginResponse(w, r, response, mount, pluginFrame{Title: title, Boost: len(external) == 0}, external)
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			h.logger.WarnContext(r.Context(), "plugin UI request failed", "plugin", name, "error", err)
			h.pluginNotice(w, r, http.StatusBadGateway, pluginUpstreamPage(), pluginUpstreamMain())
		},
	}
	proxy.ServeHTTP(w, r)
}

// pluginNotice answers a request under a plugin mount with a host notice. A
// plugin document carries its own head, without the host handler that swaps
// a boosted 4xx or 5xx notice, so a boosted GET is also told to load the
// same URL as a full page: htmx follows HX-Redirect whatever the status.
// Other HTMX requests, such as a plugin's polling, keep htmx's handling. The
// fragment and the document share the URL, so neither is stored.
func (h *handler) pluginNotice(w http.ResponseWriter, r *http.Request, status int, page, fragment templ.Component) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Add("Vary", "HX-Request")
	if r.Method == http.MethodGet && isHTMX(r) && strings.EqualFold(r.Header.Get("HX-Boosted"), "true") {
		w.Header().Set("HX-Redirect", r.URL.RequestURI())
	}
	h.renderPageOrFragment(w, r, status, page, fragment)
}

// adminPlugins lists the tenant plugins: a platform plugin stays invisible
// to every tenant role.
func (h *handler) adminPlugins(w http.ResponseWriter, r *http.Request) {
	h.renderAdminPlugins(w, r, http.StatusOK, "")
}

// renderAdminPlugins lists the tenant plugins with their state for the
// tenant, and errorKey, when set, above them.
func (h *handler) renderAdminPlugins(w http.ResponseWriter, r *http.Request, status int, errorKey string) {
	var plugins []PluginInfo
	if h.plugins != nil {
		for _, plugin := range h.plugins.List() {
			if plugin.Manifest.Scope == pluginsdk.ScopeTenant {
				plugins = append(plugins, plugin)
			}
		}
	}
	state := adminPluginsState{Plugins: plugins, Error: errorKey, Shell: h.tenantShell(r, sectionPlugins, appshell.Crumb{Label: t(r.Context(), "console.plugins")}), Activations: map[string]plugindomain.Activation{}}
	if h.activation != nil {
		activations, err := h.activation.Activations(r.Context(), tenantFromRequest(r).ID)
		if err != nil {
			h.logger.ErrorContext(r.Context(), "read plugin activations", "error", err)
			http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
			return
		}
		for _, activation := range activations {
			state.Activations[activation.Plugin] = activation
		}
	}
	if h.plugins != nil {
		state.Open = h.pluginConsoleOpen(r, plugins, pluginsdk.ScopeTenant, tenantPluginRoles(r))
	}
	h.renderPageOrFragment(w, r, status, adminPluginsPage(state), adminPluginsMain(state))
}

// platformPlugins lists every plugin with its manifest for the platform
// administrator.
func (h *handler) platformPlugins(w http.ResponseWriter, r *http.Request) {
	h.renderPlatformPlugins(w, r, http.StatusOK, "")
}

// renderPlatformPlugins lists every plugin, with the offer of each tenant
// plugin, and errorKey, when set, above them.
func (h *handler) renderPlatformPlugins(w http.ResponseWriter, r *http.Request, status int, errorKey string) {
	state := platformPluginsState{Error: errorKey}
	if h.plugins != nil {
		state.Plugins = h.plugins.List()
		state.Open = h.pluginConsoleOpen(r, state.Plugins, pluginsdk.ScopePlatform, h.platformPluginRoles(r))
	}
	if h.activation != nil && slices.ContainsFunc(state.Plugins, func(plugin PluginInfo) bool { return plugin.Manifest.Scope == pluginsdk.ScopeTenant }) {
		offers, err := h.activation.Offers(r.Context())
		if err == nil {
			state.Tenants, err = h.platform.ListTenants(r.Context(), platformActor(r))
		}
		if err != nil {
			h.logger.ErrorContext(r.Context(), "read plugin offers", "error", err)
			http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
			return
		}
		state.Offers = offers
	}
	// A failed read of the delivery state never hides the plugins.
	if h.pluginEvents != nil && slices.ContainsFunc(state.Plugins, func(plugin PluginInfo) bool { return len(plugin.Manifest.EventTypes) > 0 }) {
		statuses, err := h.pluginEvents.Statuses(r.Context())
		if err != nil {
			h.logger.ErrorContext(r.Context(), "read plugin event statuses", "error", err)
			state.EventsFailed = true
		}
		state.Events = map[string]plugindomain.EventStatus{}
		for _, status := range statuses {
			state.Events[status.Plugin] = status
		}
	}
	h.renderPageOrFragment(w, r, status, platformPluginsPage(state), platformPluginsMain(state))
}

// routeHostKey is the message key naming a route host.
func routeHostKey(host pluginsdk.RouteHost) string {
	if host == pluginsdk.RouteHostBase {
		return "platform.plugins.host_base"
	}
	return "platform.plugins.host_tenant"
}

// routeAccessKey is the message key naming a route access.
func routeAccessKey(access pluginsdk.RouteAccess) string {
	switch access {
	case pluginsdk.RouteAccessAnonymous:
		return "platform.plugins.access_anonymous"
	case pluginsdk.RouteAccessPrincipal:
		return "platform.plugins.access_principal"
	case pluginsdk.RouteAccessMember:
		return "platform.plugins.access_member"
	}
	return "platform.plugins.access_admin"
}

// pluginTitle is the display name the plugin describes itself with, or its
// name. A plugin ships its own catalogs, so the host translates no plugin
// text; templ escapes it like any value.
func pluginTitle(plugin PluginInfo) string {
	if plugin.DisplayName != "" {
		return plugin.DisplayName
	}
	return plugin.Name
}

// pluginRequestPath is the request path below the first mount segments, such
// as /plugins/{plugin}, decoded and escaped. The mount is removed by segment
// from the escaped form: the plugin name may itself be escaped, and the
// remainder keeps its escaped segments.
func pluginRequestPath(requestURL *url.URL, mount int) (string, string, error) {
	// Any mount segment may be escaped, so they are skipped by position, not
	// matched.
	segments := strings.SplitN(strings.TrimPrefix(requestURL.EscapedPath(), "/"), "/", mount+1)
	if len(segments) <= mount {
		return "/", "", nil
	}
	escaped := "/" + segments[mount]
	decoded, err := url.PathUnescape(escaped)
	if err != nil {
		return "", "", err
	}
	return decoded, escaped, nil
}

// ambiguousPath reports a path the plugin could split otherwise than the
// host checks it: an escaped slash or backslash in the escaped form, which a
// plugin router keeps inside one segment, or, once decoded, a dot or empty
// segment or a segment still escaped. A trailing slash is kept.
func ambiguousPath(path, escaped string) bool {
	if lower := strings.ToLower(escaped); strings.Contains(lower, "%2f") || strings.Contains(lower, "%5c") {
		return true
	}
	if escapedOctet.MatchString(path) || strings.Contains(path, "\\") {
		return true
	}
	segments := strings.Split(strings.TrimPrefix(path, "/"), "/")
	for index, segment := range segments {
		if segment == "." || segment == ".." || segment == "" && index < len(segments)-1 {
			return true
		}
	}
	return false
}

// redirectOrigin names a refused redirect target by its origin only: its path
// and query may carry a one-time code or a signature, which no log keeps.
func redirectOrigin(location string) string {
	target, err := url.Parse(location)
	if err != nil || target.Host == "" {
		return "a target without an origin"
	}
	return target.Scheme + "://" + target.Host
}

// confinePluginNavigation confines an HTMX navigation header. HX-Location
// may also be a JSON object whose path field is the target.
func confinePluginNavigation(value string, request *url.URL, basePath string) (string, bool) {
	if !strings.HasPrefix(strings.TrimSpace(value), "{") {
		return confinePluginLocation(value, request, basePath)
	}
	var object map[string]any
	if err := json.Unmarshal([]byte(value), &object); err != nil {
		return "", false
	}
	target, ok := object["path"].(string)
	if !ok {
		return "", false
	}
	if object["path"], ok = confinePluginLocation(target, request, basePath); !ok {
		return "", false
	}
	encoded, err := json.Marshal(object)
	return string(encoded), err == nil
}

// confinePluginLocation maps a redirect target of the plugin, resolved
// against the upstream request path, under the plugin base path, keeping its
// escaped segments. A target on another origin, or with a dot segment left
// after resolution (such as an escaped one), is refused.
func confinePluginLocation(location string, request *url.URL, basePath string) (string, bool) {
	target, err := url.Parse(location)
	if err != nil || target.User != nil || target.Opaque != "" {
		return "", false
	}
	// An absolute target on the plugin's own loopback origin is a plugin
	// path; any other origin is refused.
	if target.Scheme != "" || target.Host != "" {
		if target.Scheme != request.Scheme || target.Host != request.Host {
			return "", false
		}
		target.Scheme, target.Host = "", ""
		if target.Path == "" {
			target.Path = "/"
		}
	}
	// The base keeps the escaped form of the upstream path, so a relative
	// target keeps its escaped segments too.
	resolved := (&url.URL{Path: request.Path, RawPath: request.RawPath, RawQuery: request.RawQuery, ForceQuery: request.ForceQuery}).ResolveReference(target)
	for _, segment := range strings.Split(resolved.Path, "/") {
		if segment == "." || segment == ".." {
			return "", false
		}
	}
	prefix := strings.TrimSuffix(basePath, "/")
	escaped := resolved.EscapedPath()
	resolved.Path, resolved.RawPath = prefix+resolved.Path, prefix+escaped
	// Under the root mount a path starting with // would read as another
	// host.
	if strings.HasPrefix(resolved.Path, "//") || strings.HasPrefix(resolved.Path, "/\\") {
		return "", false
	}
	return resolved.String(), true
}
