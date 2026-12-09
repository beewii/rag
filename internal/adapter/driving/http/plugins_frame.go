package httpadapter

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/a-h/templ"
	"github.com/axadrn/shadcn-templ/v2/components/icon"

	"github.com/beewii/rag/internal/adapter/driving/http/components/appshell"
	tenantdomain "github.com/beewii/rag/internal/core/tenancy/domain"
	"github.com/beewii/rag/pkg/pluginsdk"
)

// maxPluginFrame bounds the content of a framed plugin page, which the host
// reads whole before it renders the shell around it.
const maxPluginFrame = 4 << 20

var errPluginFrame = errors.New("plugin content cannot be framed")

// pluginFrame is a plugin page rendered in a host shell. Shell is the
// application shell of a tenant-host mount; a base-host mount has none and
// renders Links and Navigation in its header instead. Boost is false for a
// plugin with redirect origins, whose page carries a policy of its own, so
// every navigation from it loads a whole document.
type pluginFrame struct {
	Title      string
	Content    string
	Boost      bool
	Shell      *appshell.Props
	Links      []appshell.Item
	Navigation []appshell.Item
}

// wantsShell reports whether a request gets the page in the shell: a
// navigation, boosted or not, or an htmx history restore. Another HTMX
// request is the plugin's own and gets its content as is.
func wantsShell(r *http.Request) bool {
	return !isHTMX(r) || strings.EqualFold(r.Header.Get("HX-Boosted"), "true") || strings.EqualFold(r.Header.Get("HX-History-Restore-Request"), "true")
}

// matchRoute returns the most specific route on host covering path, by
// segment. With exactRoot, the root covers itself only.
func matchRoute(routes []pluginsdk.Route, host pluginsdk.RouteHost, path string, exactRoot bool) (pluginsdk.Route, bool) {
	best, found := pluginsdk.Route{}, false
	for _, route := range routes {
		if route.Host != host {
			continue
		}
		prefix := route.Prefix
		covers := path == prefix
		if prefix == "/" {
			covers = covers || !exactRoot
		} else {
			covers = covers || strings.HasPrefix(path, prefix+"/")
		}
		if covers && (!found || len(prefix) > len(best.Prefix)) {
			best, found = route, true
		}
	}
	return best, found
}

// effectivePermissions are the granted keys the manifest declares, sorted: a
// grant outlives a manifest that drops its key, and then counts no more.
func effectivePermissions(granted []string, manifest pluginsdk.Manifest) []string {
	var effective []string
	for _, permission := range manifest.Permissions {
		if slices.Contains(granted, permission.Key) {
			effective = append(effective, permission.Key)
		}
	}
	slices.Sort(effective)
	return effective
}

// tenantPluginRoles is the tenant role of the viewer, which counts on every
// tenant page.
func tenantPluginRoles(r *http.Request) []string {
	return []string{"tenant:" + string(actorFromRequest(r).TenantRole)}
}

// organizationPluginRoles adds the role of the viewer in the organization of
// a member page.
func organizationPluginRoles(r *http.Request, access tenantdomain.OrganizationAccess) []string {
	return append(tenantPluginRoles(r), "organization:"+string(access.Role))
}

// platformPluginRoles is admin:platform for the platform administrator of a
// standalone deployment, as requirePlatform reads it, and no role otherwise.
func (h *handler) platformPluginRoles(r *http.Request) []string {
	if h.standalone && identityFromRequest(r).PlatformRole == pluginsdk.RolePlatformAdmin {
		return []string{pluginsdk.RolePlatformAdmin}
	}
	return nil
}

// declaredRedirect reports whether target is an absolute https URL on one of
// the declared origins, compared by host and effective port.
func declaredRedirect(target string, origins []string) bool {
	if len(origins) == 0 {
		return false
	}
	parsed, err := url.Parse(target)
	if err != nil || parsed.Scheme != "https" || parsed.User != nil || parsed.Opaque != "" || parsed.Host == "" {
		return false
	}
	port, ok := effectivePort(parsed)
	if !ok {
		return false
	}
	for _, origin := range origins {
		declared, err := url.Parse(origin)
		if err != nil {
			continue
		}
		if declaredPort, ok := effectivePort(declared); ok && strings.EqualFold(declared.Hostname(), parsed.Hostname()) && declaredPort == port {
			return true
		}
	}
	return false
}

// framePluginResponse renders the HTML content of a framed route in the
// shell of the mount: the whole document, or the fragment of an HTMX
// navigation. A redirect, a response without content, a partial one, an
// attachment or one that is not HTML, such as a download, passes as is.
// Content above maxPluginFrame, compressed, or not in UTF-8 is a 502. A page
// of a plugin with redirect origins extends form-action with them.
func (h *handler) framePluginResponse(w http.ResponseWriter, r *http.Request, response *http.Response, mount pluginMount, frame pluginFrame, origins []string) error {
	if r.Method == http.MethodHead || !frameableStatus(response.StatusCode) || attachment(response.Header) {
		return nil
	}
	mediaType, parameters, err := mime.ParseMediaType(response.Header.Get("Content-Type"))
	if err != nil || mediaType != "text/html" {
		return nil
	}
	if charset := parameters["charset"]; charset != "" && !strings.EqualFold(charset, "utf-8") {
		return fmt.Errorf("%w: charset %q", errPluginFrame, charset)
	}
	if response.Header.Get("Content-Encoding") != "" {
		return fmt.Errorf("%w: encoded content", errPluginFrame)
	}
	content, err := io.ReadAll(io.LimitReader(response.Body, maxPluginFrame+1))
	_ = response.Body.Close()
	if err != nil {
		return err
	}
	if len(content) > maxPluginFrame {
		return fmt.Errorf("%w: content above %d bytes", errPluginFrame, maxPluginFrame)
	}
	if len(content) == 0 {
		response.Body = http.NoBody
		return nil
	}
	if !utf8.Valid(content) {
		return fmt.Errorf("%w: content is not UTF-8", errPluginFrame)
	}
	frame.Content = string(content)
	page, fragment := mount.frame(r, frame)
	component := page
	if isHTMX(r) {
		component = fragment
	}
	var rendered bytes.Buffer
	if err := component.Render(withSourceCodeURL(r.Context(), h.sourceCodeURL), &rendered); err != nil {
		return fmt.Errorf("render plugin frame: %w", err)
	}
	for _, header := range []string{"Content-Range", "Accept-Ranges", "ETag", "Last-Modified"} {
		response.Header.Del(header)
	}
	response.Header.Set("Content-Type", "text/html; charset=utf-8")
	response.Header.Set("Content-Length", strconv.Itoa(rendered.Len()))
	response.Header.Add("Vary", "HX-Request")
	response.ContentLength = int64(rendered.Len())
	response.Body = io.NopCloser(&rendered)
	if len(origins) > 0 {
		w.Header().Set("Content-Security-Policy", contentSecurityPolicy(append(slices.Clone(h.formActionOrigins), origins...)))
	}
	return nil
}

// effectivePort returns the port of an https URL as a number, 443 when it
// names none. An empty port after a colon is refused.
func effectivePort(target *url.URL) (int, bool) {
	raw := target.Port()
	if raw == "" {
		return 443, !strings.HasSuffix(target.Host, ":")
	}
	port, err := strconv.Atoi(raw)
	return port, err == nil
}

// frameableStatus reports a status whose answer is a page: a success with
// content, or a client or server error. A 1xx, 204, 205, 206 or 3xx passes as
// is.
func frameableStatus(status int) bool {
	switch {
	case status == http.StatusNoContent, status == http.StatusResetContent, status == http.StatusPartialContent:
		return false
	case status >= http.StatusOK && status < http.StatusMultipleChoices:
		return true
	}
	return status >= http.StatusBadRequest
}

// attachment reports an answer the browser saves rather than shows.
func attachment(header http.Header) bool {
	disposition, _, err := mime.ParseMediaType(header.Get("Content-Disposition"))
	return err == nil && disposition == "attachment"
}

// boostAttribute keeps htmx from boosting a link to a whole document of its
// own.
func boostAttribute(noBoost bool) templ.Attributes {
	if noBoost {
		return templ.Attributes{"hx-boost": "false"}
	}
	return nil
}

// tenantConsoleFrame renders a page of the tenant console mount in the
// tenant shell.
func (h *handler) tenantConsoleFrame(r *http.Request, frame pluginFrame) (templ.Component, templ.Component) {
	shell := h.tenantShell(r, sectionPlugins, appshell.Crumb{Label: t(r.Context(), "console.plugins"), Href: "/admin/plugins"}, appshell.Crumb{Label: frame.Title})
	frame.Shell = &shell
	return pluginFramePage(frame), pluginFrameMain(frame)
}

// organizationFrame renders a page of the member mount of the organization
// in its shell.
func (h *handler) organizationFrame(access tenantdomain.OrganizationAccess) func(*http.Request, pluginFrame) (templ.Component, templ.Component) {
	return func(r *http.Request, frame pluginFrame) (templ.Component, templ.Component) {
		shell := h.organizationShell(r, access, sectionNone, appshell.Crumb{Label: frame.Title})
		frame.Shell = &shell
		return pluginFramePage(frame), pluginFrameMain(frame)
	}
}

// baseFrame renders a page of a base-host mount in the header the platform
// pages share, with the navigation of the platform plugins on that mount.
func (h *handler) baseFrame(access pluginsdk.RouteAccess) func(*http.Request, pluginFrame) (templ.Component, templ.Component) {
	return func(r *http.Request, frame pluginFrame) (templ.Component, templ.Component) {
		ctx := r.Context()
		if access == pluginsdk.RouteAccessAdmin {
			frame.Links = []appshell.Item{{Href: "/platform", Label: t(ctx, "platform.title")}, {Href: "/platform/plugins", Label: t(ctx, "platform.plugins.title")}}
			frame.Navigation = h.pluginNavigation(r, pluginsdk.ScopePlatform, access, h.platformPluginRoles(r), platformPluginBase)
		} else {
			frame.Links = []appshell.Item{{Href: "/tenants", Label: t(ctx, "tenants.title")}}
			frame.Navigation = h.pluginNavigation(r, pluginsdk.ScopePlatform, access, h.platformPluginRoles(r), principalPluginBase)
		}
		return pluginFramePage(frame), pluginFrameMain(frame)
	}
}

func consolePluginBase(plugin string) string  { return "/plugins/" + plugin + "/" }
func platformPluginBase(plugin string) string { return "/platform/plugins/" + plugin + "/" }
func principalPluginBase(plugin string) string {
	return "/me/plugins/" + plugin + "/"
}

func organizationPluginBase(slug string) func(string) string {
	return func(plugin string) string { return "/o/" + slug + "/plugins/" + plugin + "/" }
}

// pluginNavigation lists the navigation entries of the plugins of scope that
// lead to a route of access, the most specific route covering the entry path,
// whose permission and the entry's own are granted to roles, linked under
// base. The entry nearest the current path is marked current. A link opens
// nothing by itself: the mount checks the route again.
func (h *handler) pluginNavigation(r *http.Request, scope pluginsdk.Scope, access pluginsdk.RouteAccess, roles []string, base func(string) string) []appshell.Item {
	if h.plugins == nil {
		return nil
	}
	host := pluginsdk.RouteHostTenant
	if scope == pluginsdk.ScopePlatform {
		host = pluginsdk.RouteHostBase
	}
	type candidate struct {
		plugin   string
		manifest pluginsdk.Manifest
		entry    pluginsdk.NavigationEntry
		route    pluginsdk.Route
	}
	var candidates []candidate
	for _, plugin := range h.plugins.List() {
		if !plugin.HasUI || plugin.Manifest.Scope != scope {
			continue
		}
		for _, entry := range plugin.Manifest.Navigation {
			if route, ok := matchRoute(plugin.Manifest.Routes, host, entry.Path, false); ok && route.Access == access {
				candidates = append(candidates, candidate{plugin: plugin.Name, manifest: plugin.Manifest, entry: entry, route: route})
			}
		}
	}
	if len(candidates) == 0 {
		return nil
	}
	// Read only when an entry could show, since every page of the shell
	// asks.
	active, ok := h.servingPlugins(r, scope)
	if !ok {
		return nil
	}
	if active != nil {
		candidates = slices.DeleteFunc(candidates, func(found candidate) bool { return !active[found.plugin] })
	}
	ctx := r.Context()
	granted, err := h.plugins.GrantedPermissions(ctx, roles)
	if err != nil {
		h.logger.ErrorContext(ctx, "read plugin grants for navigation", "error", err)
		return nil
	}
	var items []appshell.Item
	current, longest := -1, -1
	for _, found := range candidates {
		permissions := effectivePermissions(granted[found.plugin], found.manifest)
		if (found.route.Permission != "" && !slices.Contains(permissions, found.route.Permission)) || (found.entry.Permission != "" && !slices.Contains(permissions, found.entry.Permission)) {
			continue
		}
		href := base(found.plugin) + strings.TrimPrefix(found.entry.Path, "/")
		if covers(r.URL.Path, href) && len(href) > longest {
			current, longest = len(items), len(href)
		}
		// A whole document carries its own head, which a boosted swap would
		// leave out.
		items = append(items, appshell.Item{Href: href, Label: pluginLabel(ctx, found.entry.Label), Icon: icon.Puzzle, NoBoost: found.route.FullDocument})
	}
	if current >= 0 {
		items[current].Current = true
	}
	return items
}

// covers reports whether path is href or lies below it, by segment.
func covers(path, href string) bool {
	return path == href || strings.HasPrefix(path, strings.TrimSuffix(href, "/")+"/")
}

// pluginLabel picks the label of the page language, then of its base
// language, then the English one.
func pluginLabel(ctx context.Context, labels map[string]string) string {
	tag := lang(ctx)
	if label := labels[tag]; label != "" {
		return label
	}
	if base, _, ok := strings.Cut(tag, "-"); ok {
		if label := labels[base]; label != "" {
			return label
		}
	}
	return labels["en"]
}

// pluginConsoleOpen reports, by plugin, whether the viewer may open the
// console of a plugin of scope: an administration route at / it is granted.
func (h *handler) pluginConsoleOpen(r *http.Request, plugins []PluginInfo, scope pluginsdk.Scope, roles []string) map[string]bool {
	host := pluginsdk.RouteHostTenant
	if scope == pluginsdk.ScopePlatform {
		host = pluginsdk.RouteHostBase
	}
	open := map[string]bool{}
	active, ok := h.servingPlugins(r, scope)
	if !ok {
		return open
	}
	var granted map[string][]string
	for _, plugin := range plugins {
		route, ok := matchRoute(plugin.Manifest.Routes, host, "/", true)
		if !plugin.HasUI || plugin.Manifest.Scope != scope || !ok || route.Access != pluginsdk.RouteAccessAdmin || (active != nil && !active[plugin.Name]) {
			continue
		}
		if granted == nil {
			var err error
			if granted, err = h.plugins.GrantedPermissions(r.Context(), roles); err != nil {
				h.logger.ErrorContext(r.Context(), "read plugin grants for the plugin list", "error", err)
				return open
			}
		}
		open[plugin.Name] = slices.Contains(effectivePermissions(granted[plugin.Name], plugin.Manifest), route.Permission)
	}
	return open
}

// servingPlugins returns, for the tenant scope, the plugins active for the
// tenant of the request, and nil for the platform scope, where every plugin
// serves. A failed read is logged and lists nothing.
func (h *handler) servingPlugins(r *http.Request, scope pluginsdk.Scope) (map[string]bool, bool) {
	if scope != pluginsdk.ScopeTenant {
		return nil, true
	}
	active, err := h.activePlugins(r.Context(), tenantFromRequest(r).ID)
	if err != nil {
		h.logger.ErrorContext(r.Context(), "read plugin activations", "error", err)
		return nil, false
	}
	return active, true
}
