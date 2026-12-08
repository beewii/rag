package httpadapter

import (
	"cmp"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/beewii/rag/pkg/pluginsdk"
)

// reservedPluginPaths are the first path segments the host keeps, whether or
// not the route behind them is enabled: a plugin never claims them directly.
// /api, which dispatch routes to the retrieval API and the MCP server before
// any mux, /home, the signed-in landing when a plugin owns the base root, and
// /me, the member plugin mount, are kept too. NewHandler also
// refuses a direct claim the base mux already routes.
var reservedPluginPaths = map[string]bool{
	"admin": true, "api": true, "assets": true, "auth": true, "health": true, "home": true, "locale": true, "o": true,
	"me": true, "oauth": true, "oidc": true, "organizations": true, "p": true, "platform": true,
	"plugins": true, "search": true, "sign-in": true, "sign-out": true, "tenants": true, "theme": true,
}

// publicRoute is an anonymous plugin route the host serves: pattern on the
// base or tenant mux, and the mount that forwards it.
type publicRoute struct {
	plugin string
	scope  pluginsdk.Scope
	host   pluginsdk.RouteHost
	// path is the public path of the declared prefix, such as /pricing or
	// /p/billing/pricing; the plugin sees the declared prefix.
	path     string
	basePath string
	segments int
	// prefix is the declared prefix the mount comes from.
	prefix string
}

// key identifies what two plugins cannot both claim.
func (r publicRoute) key() string { return hostName(r.host) + " " + r.path }

// direct reports a claim on the base host outside /p/, such as / or /pricing.
func (r publicRoute) direct() bool { return r.basePath == "/" }

// patterns are the mux patterns of the route. The root is exact; any other
// path also covers its descendants, for every method, so a provider POST to
// the exact path is not redirected.
func (r publicRoute) patterns() []string {
	switch {
	case r.path == "/":
		return []string{"/{$}"}
	case strings.HasSuffix(r.path, "/"):
		return []string{strings.TrimSuffix(r.path, "/"), r.path + "{path...}"}
	default:
		return []string{r.path, r.path + "/{path...}"}
	}
}

type publicRouteRefusal struct {
	plugin, host, path, reason string
}

// publicPluginRoutes maps the anonymous routes of the plugins with a UI to
// public routes. A platform plugin claims the base root and first-level
// paths directly; every other route lives under /p/<plugin>/. A tenant plugin
// serves tenant hosts and a platform plugin the base host only, so it stays
// invisible to tenants. A reserved first segment is refused, and two plugins
// claiming one path on one host are both refused, whatever their order.
// Other access levels are not public.
func publicPluginRoutes(plugins []PluginInfo) ([]publicRoute, []publicRouteRefusal) {
	var candidates []publicRoute
	var refused []publicRouteRefusal
	for _, plugin := range plugins {
		if !plugin.HasUI {
			continue
		}
		for _, declared := range plugin.Manifest.Routes {
			if declared.Access != pluginsdk.RouteAccessAnonymous {
				continue
			}
			route := publicRoute{plugin: plugin.Name, scope: plugin.Manifest.Scope, host: declared.Host, prefix: declared.Prefix}
			refuse := func(reason string) {
				refused = append(refused, publicRouteRefusal{plugin: plugin.Name, host: hostName(declared.Host), path: declared.Prefix, reason: reason})
			}
			switch {
			case plugin.Manifest.Scope == pluginsdk.ScopePlatform && declared.Host == pluginsdk.RouteHostTenant:
				refuse("a platform plugin serves no tenant host")
				continue
			case plugin.Manifest.Scope == pluginsdk.ScopeTenant && declared.Host != pluginsdk.RouteHostTenant:
				refuse("a tenant plugin serves tenant hosts only")
				continue
			}
			first, rest, _ := strings.Cut(strings.TrimPrefix(declared.Prefix, "/"), "/")
			if plugin.Manifest.Scope == pluginsdk.ScopePlatform && rest == "" {
				if reservedPluginPaths[first] {
					refuse("the host reserves this path")
					continue
				}
				route.path, route.basePath, route.segments = declared.Prefix, "/", 0
			} else {
				route.path, route.basePath, route.segments = "/p/"+plugin.Name+declared.Prefix, "/p/"+plugin.Name+"/", 2
			}
			candidates = append(candidates, route)
		}
	}
	claimants := map[string]map[string]bool{}
	for _, route := range candidates {
		if claimants[route.key()] == nil {
			claimants[route.key()] = map[string]bool{}
		}
		claimants[route.key()][route.plugin] = true
	}
	var accepted []publicRoute
	for _, route := range candidates {
		if len(claimants[route.key()]) > 1 {
			refused = append(refused, publicRouteRefusal{plugin: route.plugin, host: hostName(route.host), path: route.path, reason: "another plugin claims this path"})
			continue
		}
		accepted = append(accepted, route)
	}
	slices.SortFunc(accepted, func(a, b publicRoute) int { return cmp.Compare(a.key()+a.plugin, b.key()+b.plugin) })
	return accepted, refused
}

func hostName(host pluginsdk.RouteHost) string {
	if host == pluginsdk.RouteHostBase {
		return "base"
	}
	return "tenant"
}

// publicPluginHandler forwards a public route. It states no user: on a
// tenant host it names the tenant only, and on the base host nobody.
func (h *handler) publicPluginHandler(route publicRoute) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// Every answer, the plugin's or the host's 404 and 503, depends on
		// HX-Request (document or fragment) and on the Service-Worker guard,
		// so no cache may serve one for another.
		w.Header().Add("Vary", "HX-Request, Service-Worker")
		// A signed-in visitor gets the language of the account, as on every
		// host page; the plugin still receives no identity.
		if identity := h.signedInIdentity(r); identity != nil {
			r = h.withAccountLanguage(w, r, *identity)
		}
		tenantID := tenantFromRequest(r).ID
		// A worker script gets the directory of its URL as scope: at the top
		// of the site, or at the slashless /p/<plugin>, it would control host
		// pages or other plugins.
		if r.Header.Get("Service-Worker") != "" && (route.direct() || !strings.HasPrefix(r.URL.EscapedPath(), route.basePath)) {
			w.Header().Set("Cache-Control", "no-store")
			h.notFound(w, r)
			return
		}
		h.proxyPlugin(w, r, pluginMount{name: route.plugin, basePath: route.basePath, segments: route.segments, scope: route.scope, public: true, prefix: route.prefix, exactRoot: route.scope == pluginsdk.ScopePlatform && route.host == pluginsdk.RouteHostBase, host: route.host, identity: func(header http.Header) {
			if route.host == pluginsdk.RouteHostTenant {
				header.Set(pluginsdk.HeaderTenantID, tenantID)
			}
		}})
	}
}

// publicAllowed reports whether the plugin process that serves the target
// declares path, on host, as anonymous: the most specific declared prefix
// covering it decides, so a deeper route of other access stays private. A
// process restarted with other routes than the ones mounted at start is
// refused. The base root of a platform plugin covers itself only, as its
// exact pattern does, so a live root never admits a route the plugin dropped,
// direct or under /p/.
func publicAllowed(routes []pluginsdk.Route, host pluginsdk.RouteHost, path string, exactRoot bool) bool {
	best := -1
	var access pluginsdk.RouteAccess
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
		if covers {
			if len(prefix) > best {
				best, access = len(prefix), route.Access
			}
		}
	}
	return best >= 0 && access == pluginsdk.RouteAccessAnonymous
}

// declaresAnonymous reports whether routes declare prefix on host as
// anonymous.
func declaresAnonymous(routes []pluginsdk.Route, host pluginsdk.RouteHost, prefix string) bool {
	for _, route := range routes {
		if route.Host == host && route.Prefix == prefix {
			return route.Access == pluginsdk.RouteAccessAnonymous
		}
	}
	return false
}

// registerPublicPluginRoutes mounts the accepted public routes, behind the
// rate limiter, and logs every refused one. A direct claim on a path the base
// mux already routes is refused too. It reports whether a plugin owns the
// base root, which then replaces the home page there.
func (h *handler) registerPublicPluginRoutes(limiter *authRateLimiter) bool {
	if h.plugins == nil {
		return false
	}
	accepted, refused := publicPluginRoutes(h.plugins.List())
	for _, refusal := range refused {
		h.logger.Warn("plugin route refused", "plugin", refusal.plugin, "host", refusal.host, "path", refusal.path, "reason", refusal.reason)
	}
	root := false
	for _, route := range accepted {
		mux := h.tenantMux
		if route.host == pluginsdk.RouteHostBase {
			mux = h.baseMux
		}
		if route.direct() && route.path != "/" && routedByHost(mux, route.path) {
			h.logger.Warn("plugin route refused", "plugin", route.plugin, "host", hostName(route.host), "path", route.path, "reason", "the host routes this path")
			continue
		}
		handler := limiter.middleware(h.publicPluginHandler(route))
		for _, pattern := range route.patterns() {
			mux.HandleFunc(pattern, handler)
		}
		root = root || route.direct() && route.path == "/"
	}
	return root
}

// routedByHost reports whether mux already routes path or a path below it.
func routedByHost(mux *http.ServeMux, path string) bool {
	for _, target := range []string{path, path + "/", path + "/x"} {
		for _, method := range []string{http.MethodGet, http.MethodPost} {
			if _, pattern := mux.Handler(&http.Request{Method: method, Host: "localhost", URL: &url.URL{Path: target}}); pattern != "" {
				return true
			}
		}
	}
	return false
}
