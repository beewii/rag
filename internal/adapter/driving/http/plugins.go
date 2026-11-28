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
	"strconv"
	"strings"
	"time"

	"github.com/beewii/rag/internal/adapter/driving/http/components/appshell"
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
}

// PluginInfo describes a loaded plugin for the console.
type PluginInfo struct {
	Name        string
	Version     string
	DisplayName string
	Description string
	HasUI       bool
}

// PluginHost lists the loaded plugins and resolves the UI target of one; it
// returns errors wrapping ErrPluginNotFound or ErrPluginUnavailable.
type PluginHost interface {
	List() []PluginInfo
	UITarget(ctx context.Context, name string) (PluginTarget, error)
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

// pluginProxy forwards a request under /plugins/{plugin}/ to the plugin UI.
// It runs after authentication and the permission check, inside every global
// middleware. The client's credentials never reach the plugin: the host
// states who is asking through its own headers.
func (h *handler) pluginProxy(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("plugin")
	// The body is read first so an oversized one is refused before the
	// plugin is resolved, which may restart it, or sees anything.
	body, err := io.ReadAll(r.Body)
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			http.Error(w, http.StatusText(http.StatusRequestEntityTooLarge), http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, http.StatusText(http.StatusBadRequest), http.StatusBadRequest)
		return
	}
	target, err := h.plugins.UITarget(r.Context(), name)
	switch {
	case errors.Is(err, ErrPluginNotFound):
		h.notFound(w, r)
		return
	case err != nil:
		if !errors.Is(err, ErrPluginUnavailable) {
			h.logger.ErrorContext(r.Context(), "resolve plugin UI", "plugin", name, "error", err)
		}
		h.renderPageOrFragment(w, r, http.StatusServiceUnavailable, pluginUnavailablePage(), pluginUnavailableMain())
		return
	}
	prefix := "/plugins/" + name
	upstreamPath, escapedUpstreamPath, err := pluginRequestPath(r.URL)
	if err != nil {
		http.Error(w, http.StatusText(http.StatusBadRequest), http.StatusBadRequest)
		return
	}
	basePath := prefix + "/"
	actor := actorFromRequest(r)
	upstream := "127.0.0.1:" + strconv.FormatUint(uint64(target.Port), 10)
	proxy := &httputil.ReverseProxy{
		Transport: h.pluginTransport,
		Rewrite: func(proxied *httputil.ProxyRequest) {
			out := proxied.Out
			out.URL.Scheme, out.URL.Host, out.Host = "http", upstream, upstream
			out.URL.Path, out.URL.RawPath = upstreamPath, escapedUpstreamPath
			out.URL.RawQuery = r.URL.RawQuery
			for header := range out.Header {
				if strings.HasPrefix(http.CanonicalHeaderKey(header), http.CanonicalHeaderKey(pluginsdk.HeaderPrefix)) {
					out.Header.Del(header)
				}
			}
			out.Header.Del("Cookie")
			out.Header.Del("Authorization")
			out.Header.Del("Proxy-Authorization")
			out.Header.Set(pluginsdk.HeaderTenantID, actor.TenantID)
			out.Header.Set(pluginsdk.HeaderUserID, actor.UserID)
			out.Header.Set(pluginsdk.HeaderLocale, lang(r.Context()))
			out.Header.Set(pluginsdk.HeaderBasePath, basePath)
			out.Header.Set(pluginsdk.HeaderRequestID, actor.RequestID)
			out.Header.Set(pluginsdk.HeaderSourceURL, h.sourceCodeURL)
			out.Header.Set(pluginsdk.HeaderToken, target.Token)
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
			for _, header := range pluginResponseHeaders {
				response.Header.Del(header)
			}
			// Trailers would carry fields past this filter after the body.
			response.Trailer = nil
			response.Header.Del("Trailer")
			response.Body = &withoutTrailers{ReadCloser: response.Body, response: response}
			// Plugin pages are owner-only: no shared cache may keep one.
			response.Header.Set("Cache-Control", "no-store")
			for header := range response.Header {
				if strings.HasPrefix(http.CanonicalHeaderKey(header), http.CanonicalHeaderKey(pluginsdk.HeaderPrefix)) {
					response.Header.Del(header)
				}
			}
			if location := response.Header.Get("Location"); location != "" {
				confined, ok := confinePluginLocation(location, response.Request.URL, basePath)
				if !ok {
					return fmt.Errorf("%w: %q", errPluginLocation, location)
				}
				response.Header.Set("Location", confined)
			}
			for _, header := range pluginNavigationHeaders {
				value := response.Header.Get(header)
				if value == "" || (value == "false" && pluginHistoryHeaders[header]) {
					continue
				}
				if confined, ok := confinePluginNavigation(value, response.Request.URL, basePath); ok {
					response.Header.Set(header, confined)
				} else {
					response.Header.Del(header)
				}
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			h.logger.WarnContext(r.Context(), "plugin UI request failed", "plugin", name, "error", err)
			h.renderPageOrFragment(w, r, http.StatusBadGateway, pluginUpstreamPage(), pluginUpstreamMain())
		},
	}
	proxy.ServeHTTP(w, r)
}

func (h *handler) adminPlugins(w http.ResponseWriter, r *http.Request) {
	var plugins []PluginInfo
	if h.plugins != nil {
		plugins = h.plugins.List()
	}
	state := adminPluginsState{Plugins: plugins, Shell: h.tenantShell(r, sectionPlugins, appshell.Crumb{Label: t(r.Context(), "console.plugins")})}
	h.renderPageOrFragment(w, r, http.StatusOK, adminPluginsPage(state), adminPluginsMain(state))
}

// pluginTitle is the translated plugin.<name>.title when the catalog has it.
// Otherwise it is the display name the plugin describes itself with: the only
// UI text the host does not take from its catalogs, since a third-party
// plugin brings no key. templ escapes it like any value.
func pluginTitle(ctx context.Context, plugin PluginInfo) string {
	if key := "plugin." + plugin.Name + ".title"; localizationFrom(ctx).bundle.Has(key) {
		return t(ctx, key)
	}
	if plugin.DisplayName != "" {
		return plugin.DisplayName
	}
	return plugin.Name
}

// pluginDescription follows pluginTitle with plugin.<name>.description.
func pluginDescription(ctx context.Context, plugin PluginInfo) string {
	if key := "plugin." + plugin.Name + ".description"; localizationFrom(ctx).bundle.Has(key) {
		return t(ctx, key)
	}
	return plugin.Description
}

// pluginRequestPath is the request path below /plugins/{plugin}, decoded and
// escaped. The mount is removed by segment from the escaped form: the plugin
// name may itself be escaped, and the remainder keeps its escaped segments.
func pluginRequestPath(requestURL *url.URL) (string, string, error) {
	// Either of the two mount segments may be escaped, so they are skipped
	// by position, not matched.
	segments := strings.SplitN(strings.TrimPrefix(requestURL.EscapedPath(), "/"), "/", 3)
	if len(segments) < 3 {
		return "/", "", nil
	}
	escaped := "/" + segments[2]
	decoded, err := url.PathUnescape(escaped)
	if err != nil {
		return "", "", err
	}
	return decoded, escaped, nil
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
	return resolved.String(), true
}
