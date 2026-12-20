package httpadapter

import (
	"bytes"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	tenantdomain "github.com/beewii/rag/internal/core/tenancy/domain"
	"github.com/beewii/rag/pkg/pluginsdk"
)

func anonymous(prefix string, host pluginsdk.RouteHost) pluginsdk.Route {
	return pluginsdk.Route{Prefix: prefix, Host: host, Access: pluginsdk.RouteAccessAnonymous}
}

func platformPlugin(name string, routes ...pluginsdk.Route) PluginInfo {
	return PluginInfo{Name: name, Version: "1.0.0", HasUI: true, Manifest: pluginsdk.Manifest{Scope: pluginsdk.ScopePlatform, Routes: routes}}
}

func tenantPlugin(name string, routes ...pluginsdk.Route) PluginInfo {
	return PluginInfo{Name: name, Version: "1.0.0", HasUI: true, Manifest: pluginsdk.Manifest{Scope: pluginsdk.ScopeTenant, Routes: routes}}
}

func TestPublicPluginRoutes(t *testing.T) {
	base, tenant := pluginsdk.RouteHostBase, pluginsdk.RouteHostTenant
	plugins := []PluginInfo{
		platformPlugin("site", anonymous("/", base), anonymous("/pricing", base), anonymous("/docs/api", base), anonymous("/admins", base),
			pluginsdk.Route{Prefix: "/account", Host: base, Access: pluginsdk.RouteAccessPrincipal}, anonymous("/shop", tenant)),
		platformPlugin("reserved", anonymous("/admin", base), anonymous("/sign-in", base), anonymous("/p", base), anonymous("/api", base), anonymous("/me", base), anonymous("/home", base)),
		platformPlugin("rival-a", anonymous("/legal", base)),
		platformPlugin("rival-b", anonymous("/legal", base), anonymous("/about", base)),
		tenantPlugin("store", anonymous("/", tenant), anonymous("/pricing", tenant)),
		tenantPlugin("other", anonymous("/pricing", tenant)),
		{Name: "headless", HasUI: false, Manifest: pluginsdk.Manifest{Scope: pluginsdk.ScopePlatform, Routes: []pluginsdk.Route{anonymous("/headless", base)}}},
	}
	for _, order := range [][]PluginInfo{plugins, {plugins[6], plugins[5], plugins[4], plugins[3], plugins[2], plugins[1], plugins[0]}} {
		accepted, refused := publicPluginRoutes(order)
		got := map[string]string{}
		for _, route := range accepted {
			got[route.plugin+" "+hostName(route.host)+" "+route.path] = route.basePath
		}
		want := map[string]string{
			"site base /":                   "/",
			"site base /pricing":            "/",
			"site base /admins":             "/",
			"site base /p/site/docs/api":    "/p/site/",
			"rival-b base /about":           "/",
			"store tenant /p/store/":        "/p/store/",
			"store tenant /p/store/pricing": "/p/store/",
			"other tenant /p/other/pricing": "/p/other/",
		}
		if len(got) != len(want) {
			t.Fatalf("accepted = %v, want %v", got, want)
		}
		for key, basePath := range want {
			if got[key] != basePath {
				t.Errorf("%s: base path %q, want %q", key, got[key], basePath)
			}
		}
		reasons := map[string]string{}
		for _, refusal := range refused {
			reasons[refusal.plugin+" "+refusal.path] = refusal.reason
		}
		for key, reason := range map[string]string{
			"reserved /admin":   "the host reserves this path",
			"reserved /sign-in": "the host reserves this path",
			"reserved /p":       "the host reserves this path",
			"reserved /api":     "the host reserves this path",
			"reserved /me":      "the host reserves this path",
			"reserved /home":    "the host reserves this path",
			"rival-a /legal":    "another plugin claims this path",
			"rival-b /legal":    "another plugin claims this path",
			"site /shop":        "a platform plugin serves no tenant host",
		} {
			if reasons[key] != reason {
				t.Errorf("%s: reason %q, want %q", key, reasons[key], reason)
			}
		}
	}
}

func TestPublicAllowedFollowsTheMostSpecificRoute(t *testing.T) {
	base := pluginsdk.RouteHostBase
	routes := []pluginsdk.Route{anonymous("/", base), anonymous("/pricing", base), {Prefix: "/pricing/private", Host: base, Access: pluginsdk.RouteAccessPrincipal}}
	// A tenant plugin's root covers every path; a platform plugin's base
	// root covers the root only, like its exact pattern.
	for path, want := range map[string][2]bool{
		"/": {true, true}, "/about": {true, false}, "/pricing": {true, true}, "/pricing/annual": {true, true},
		"/pricing/private": {false, false}, "/pricing/private/x": {false, false}, "/pricing/privatex": {true, true},
	} {
		for index, exactRoot := range []bool{false, true} {
			if got := publicAllowed(routes, base, path, exactRoot); got != want[index] {
				t.Errorf("publicAllowed(%q, exactRoot=%v) = %v, want %v", path, exactRoot, got, want[index])
			}
		}
	}
	if publicAllowed(routes, pluginsdk.RouteHostTenant, "/", false) {
		t.Error("a base route allowed a tenant host path")
	}
	if publicAllowed(nil, base, "/", false) {
		t.Error("a process without routes allowed a path")
	}
}

func newPublicPluginHandler(t *testing.T, plugins PluginHost) (http.Handler, *bytes.Buffer) {
	t.Helper()
	auth, tenancy := defaultFakes()
	return newPublicPluginHandlerWith(plugins, auth, tenancy)
}

func newPublicPluginHandlerWith(plugins PluginHost, auth *fakeAuth, tenancy *fakeTenancy) (http.Handler, *bytes.Buffer) {
	return newPublicPluginHandlerActivated(plugins, auth, tenancy, newFakeActivation(plugins))
}

func newPublicPluginHandlerActivated(plugins PluginHost, auth *fakeAuth, tenancy *fakeTenancy, activation *fakeActivation) (http.Handler, *bytes.Buffer) {
	var logs bytes.Buffer
	return NewHandler(Options{Logger: slog.New(slog.NewTextHandler(&logs, nil)), Readiness: fakeReadiness{}, Auth: auth, Tenancy: tenancy, Platform: fakePlatform{}, Plugins: plugins, PluginActivation: activation, BaseURL: "http://app.localhost:8080", SourceCodeURL: "https://git.example.test/app", SessionTTL: time.Hour, AuthRequestTTL: 10 * time.Minute, AuthHandoffTTL: time.Minute, AuthRateLimitPerClient: 30, AuthRateLimitGlobal: 100, TenantConsoleWrites: true, Standalone: true, PlatformPlugins: true, Development: true}), &logs
}

func publicRequest(method, rawURL string, body io.Reader, fragment bool) *http.Request {
	request := httptest.NewRequest(method, rawURL, body)
	if fragment {
		request.Header.Set("HX-Request", "true")
	}
	return request
}

func TestPublicPluginPagesOnTheBaseHost(t *testing.T) {
	upstream := newPluginUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/pricing" {
			w.Header().Set("Cache-Control", "public, max-age=60")
		}
		w.Header().Set("Set-Cookie", "plugin=1")
		_, _ = io.WriteString(w, "site "+r.URL.Path)
	})
	base := pluginsdk.RouteHostBase
	plugins := &fakePluginHost{target: PluginTarget{Port: upstream.port(t), Token: "s3cret"}, plugins: []PluginInfo{
		platformPlugin("site", anonymous("/", base), anonymous("/pricing", base), anonymous("/docs/api", base),
			pluginsdk.Route{Prefix: "/pricing/private", Host: base, Access: pluginsdk.RouteAccessPrincipal}),
	}}
	handler, _ := newPublicPluginHandler(t, plugins)
	for _, fragment := range []bool{false, true} {
		for path, want := range map[string]string{
			"/": "site /", "/pricing": "site /pricing", "/pricing/annual": "site /pricing/annual", "/p/site/docs/api": "site /docs/api", "/p/site/docs/api/v2": "site /docs/api/v2",
		} {
			request := publicRequest(http.MethodGet, "http://app.localhost:8080"+path, nil, fragment)
			request.AddCookie(session())
			response := serve(handler, request)
			if response.Code != http.StatusOK || response.Body.String() != want {
				t.Fatalf("fragment=%v %s: %d %q", fragment, path, response.Code, response.Body)
			}
			if response.Header().Get("Set-Cookie") != "" || response.Header().Get("Content-Security-Policy") == "" || !strings.Contains(strings.Join(response.Header().Values("Vary"), ","), "HX-Request") {
				t.Fatalf("%s headers: %v", path, response.Header())
			}
			wantCache := "no-store"
			if path == "/pricing" {
				wantCache = "public, max-age=60"
			}
			if got := response.Header().Get("Cache-Control"); got != wantCache {
				t.Fatalf("%s: Cache-Control %q, want %q", path, got, wantCache)
			}
		}
	}
	// A signed-in visitor is still anonymous to the plugin, and its
	// credentials never reach it.
	for _, received := range upstream.requests {
		for _, header := range []string{"X-Plugin-Tenant-Id", "X-Plugin-User-Id", "X-Plugin-Principal-Id", "X-Plugin-Platform-Role", "Cookie"} {
			if received.Header.Get(header) != "" {
				t.Fatalf("%s reached the plugin: %q", header, received.Header.Get(header))
			}
		}
		if received.Header.Get("X-Plugin-Base-Path") == "" || received.Header.Get("X-Plugin-Token") != "s3cret" {
			t.Fatalf("host headers: %v", received.Header)
		}
	}
	served := upstream.count()
	for _, path := range []string{"/pricingx", "/docs/api", "/pricing/private", "/pricing/private/x", "/p/site/pricing/private"} {
		if response := serve(handler, publicRequest(http.MethodGet, "http://app.localhost:8080"+path, nil, false)); response.Code != http.StatusNotFound {
			t.Fatalf("%s: status %d", path, response.Code)
		}
	}
	if upstream.count() != served {
		t.Fatal("a private or unclaimed path reached the plugin")
	}
	// The platform plugin is not on tenant hosts.
	if response := serve(handler, publicRequest(http.MethodGet, "http://demo.localhost/pricing", nil, false)); response.Code == http.StatusOK {
		t.Fatalf("tenant host serves a platform plugin page: %d", response.Code)
	}
}

func TestPublicPluginPagesOnTenantHosts(t *testing.T) {
	upstream := newPluginUpstream(t, func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "store "+r.URL.Path) })
	tenant := pluginsdk.RouteHostTenant
	handler, _ := newPublicPluginHandler(t, &fakePluginHost{target: PluginTarget{Port: upstream.port(t), Token: "s3cret"}, plugins: []PluginInfo{tenantPlugin("store", anonymous("/", tenant))}})
	for _, fragment := range []bool{false, true} {
		request := publicRequest(http.MethodGet, "http://demo.localhost/p/store/catalog?page=2", nil, fragment)
		request.AddCookie(session())
		response := serve(handler, request)
		if response.Code != http.StatusOK || response.Body.String() != "store /catalog" {
			t.Fatalf("fragment=%v: %d %q", fragment, response.Code, response.Body)
		}
	}
	received := upstream.requests[0]
	if received.Header.Get("X-Plugin-Tenant-Id") != httpTenantID || received.Header.Get("X-Plugin-User-Id") != "" || received.Header.Get("Cookie") != "" || received.URL.RawQuery != "page=2" || received.Header.Get("X-Plugin-Base-Path") != "/p/store/" || received.Header.Get("X-Plugin-Origin") != "http://demo.localhost:8080" {
		t.Fatalf("forwarded %v %q", received.Header, received.URL.RawQuery)
	}
	// The tenant home stays the host's, and the route is not on the base host.
	if response := serve(handler, publicRequest(http.MethodGet, "http://demo.localhost/", nil, false)); response.Code != http.StatusSeeOther {
		t.Fatalf("tenant home: %d", response.Code)
	}
	if response := serve(handler, publicRequest(http.MethodGet, "http://app.localhost:8080/p/store/", nil, false)); response.Code != http.StatusNotFound {
		t.Fatalf("base host /p/store/: %d", response.Code)
	}
}

func TestPublicPluginRoutesNeverShadowTheHost(t *testing.T) {
	upstream := newPluginUpstream(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "plugin") })
	base := pluginsdk.RouteHostBase
	handler, logs := newPublicPluginHandler(t, &fakePluginHost{target: PluginTarget{Port: upstream.port(t)}, plugins: []PluginInfo{
		platformPlugin("grabber", anonymous("/admin", base), anonymous("/sign-in", base), anonymous("/health", base)),
		platformPlugin("rival-a", anonymous("/", base), anonymous("/legal", base)),
		platformPlugin("rival-b", anonymous("/", base), anonymous("/legal", base), anonymous("/about", base)),
	}})
	for _, path := range []string{"/admin", "/sign-in", "/health/live", "/legal", "/"} {
		serve(handler, publicRequest(http.MethodGet, "http://app.localhost:8080"+path, nil, false))
	}
	if upstream.count() != 0 {
		t.Fatalf("a reserved or contested path reached a plugin %d times", upstream.count())
	}
	// Both root claims are refused, so the host home answers the root.
	if response := serve(handler, publicRequest(http.MethodGet, "http://app.localhost:8080/", nil, false)); response.Code != http.StatusSeeOther || response.Header().Get("Location") != "/sign-in" {
		t.Fatalf("base root: %d %q", response.Code, response.Header().Get("Location"))
	}
	if response := serve(handler, publicRequest(http.MethodGet, "http://app.localhost:8080/about", nil, false)); response.Code != http.StatusOK {
		t.Fatalf("an uncontested route of a rival: %d", response.Code)
	}
	for _, want := range []string{
		`msg="plugin route refused" plugin=grabber host=base path=/admin reason="the host reserves this path"`,
		`plugin=grabber host=base path=/health reason="the host reserves this path"`,
		`plugin=rival-a host=base path=/ reason="another plugin claims this path"`,
		`plugin=rival-b host=base path=/legal reason="another plugin claims this path"`,
	} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("logs lack %s\n%s", want, logs)
		}
	}
}

// A provider calls a payment callback without a browser: no Origin, a
// signature header and a body the plugin verifies byte for byte.
func TestPublicPluginRouteForwardsAProviderCallback(t *testing.T) {
	upstream := newPluginUpstream(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	base := pluginsdk.RouteHostBase
	plugins := &fakePluginHost{target: PluginTarget{Port: upstream.port(t), Token: "s3cret"}, plugins: []PluginInfo{platformPlugin("billing", anonymous("/webhooks", base))}}
	handler, _ := newPublicPluginHandler(t, plugins)
	body := "{\"id\": \"evt_1\",  \"amount\": 10}\n"
	request := httptest.NewRequest(http.MethodPost, "http://app.localhost:8080/webhooks/stripe?attempt=1", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Stripe-Signature", "t=1,v1=abc")
	request.Header.Set("X-Plugin-Tenant-Id", "forged")
	request.Header.Set("Authorization", "Bearer client")
	if response := serve(handler, request); response.Code != http.StatusNoContent {
		t.Fatalf("provider callback: %d %s", response.Code, response.Body)
	}
	received := upstream.requests[0]
	if upstream.bodies[0] != body || received.Header.Get("Stripe-Signature") != "t=1,v1=abc" || received.URL.Path != "/webhooks/stripe" || received.URL.RawQuery != "attempt=1" || received.Method != http.MethodPost {
		t.Fatalf("forwarded %s %s?%s %q %v", received.Method, received.URL.Path, received.URL.RawQuery, upstream.bodies[0], received.Header)
	}
	if received.Header.Get("X-Plugin-Tenant-Id") != "" || received.Header.Get("Authorization") != "" {
		t.Fatalf("client headers reached the plugin: %v", received.Header)
	}

	crossSite := httptest.NewRequest(http.MethodPost, "http://app.localhost:8080/webhooks/stripe", strings.NewReader("{}"))
	crossSite.Header.Set("Sec-Fetch-Site", "cross-site")
	if response := serve(handler, crossSite); response.Code != http.StatusForbidden {
		t.Fatalf("cross-site browser POST: %d", response.Code)
	}
	resolved := plugins.resolved
	oversized := httptest.NewRequest(http.MethodPost, "http://app.localhost:8080/webhooks/stripe", strings.NewReader(strings.Repeat("a", maxRequestBody+1)))
	if response := serve(handler, oversized); response.Code != http.StatusRequestEntityTooLarge || plugins.resolved != resolved {
		t.Fatalf("oversized body: %d, resolved %d times", response.Code, plugins.resolved-resolved)
	}
}

func TestPublicPluginRoutesAreRateLimitedPerClient(t *testing.T) {
	upstream := newPluginUpstream(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") })
	handler, _ := newPublicPluginHandler(t, &fakePluginHost{target: PluginTarget{Port: upstream.port(t)}, plugins: []PluginInfo{platformPlugin("site", anonymous("/pricing", pluginsdk.RouteHostBase))}})
	limited := false
	for range 40 {
		request := publicRequest(http.MethodGet, "http://app.localhost:8080/pricing", nil, false)
		request.RemoteAddr = "198.51.100.7:4000"
		if response := serve(handler, request); response.Code == http.StatusTooManyRequests {
			if response.Header().Get("Retry-After") == "" {
				t.Fatal("429 without Retry-After")
			}
			limited = true
			break
		}
	}
	if !limited {
		t.Fatal("no per-client limit on a public route")
	}
	other := publicRequest(http.MethodGet, "http://app.localhost:8080/pricing", nil, false)
	other.RemoteAddr = "198.51.100.8:4000"
	if response := serve(handler, other); response.Code != http.StatusOK {
		t.Fatalf("another client: %d", response.Code)
	}
}

// A process restarted into a binary that no longer declares the route as
// anonymous is not served under the route mounted at start.
func TestPublicPluginRouteFailsClosedAfterARestart(t *testing.T) {
	upstream := newPluginUpstream(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") })
	base := pluginsdk.RouteHostBase
	plugins := &fakePluginHost{target: PluginTarget{Port: upstream.port(t)}, plugins: []PluginInfo{platformPlugin("site", anonymous("/pricing", base), anonymous("/docs/api", base))}}
	handler, _ := newPublicPluginHandler(t, plugins)
	plugins.liveRoutes = []pluginsdk.Route{anonymous("/", base)}
	if response := serve(handler, publicRequest(http.MethodGet, "http://app.localhost:8080/p/site/docs/api", nil, false)); response.Code != http.StatusNotFound {
		t.Fatalf("a namespaced route dropped for the root only: status %d", response.Code)
	}
	for name, live := range map[string][]pluginsdk.Route{
		"dropped":        {anonymous("/other", base)},
		"made principal": {{Prefix: "/pricing", Host: base, Access: pluginsdk.RouteAccessPrincipal}},
		"root only":      {anonymous("/", base)},
		"child only":     {anonymous("/pricing/annual", base)},
	} {
		plugins.liveRoutes = live
		for _, path := range []string{"/pricing", "/pricing/annual"} {
			if response := serve(handler, publicRequest(http.MethodGet, "http://app.localhost:8080"+path, nil, false)); response.Code != http.StatusNotFound || response.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("%s %s: status %d, Cache-Control %q", name, path, response.Code, response.Header().Get("Cache-Control"))
			}
		}
	}
	// A boosted click from an open plugin page loads the notice as a page.
	boosted := publicRequest(http.MethodGet, "http://app.localhost:8080/pricing", nil, true)
	boosted.Header.Set("HX-Boosted", "true")
	if response := serve(handler, boosted); response.Code != http.StatusNotFound || response.Header().Get("HX-Redirect") != "/pricing" {
		t.Fatalf("boosted refusal: %d, HX-Redirect %q", response.Code, response.Header().Get("HX-Redirect"))
	}
	if upstream.count() != 0 {
		t.Fatal("the restarted plugin was served under a route it no longer declares")
	}
}

// A host notice of the base host links home outside boosted navigation: a
// platform plugin may own the root, and its document must load with its own
// head. Signed-in pages of the base host redirect to a tenant, so notices are
// the only base-host pages linking home.
func TestBaseHostPagesLinkHomeWithoutBoost(t *testing.T) {
	base := pluginsdk.RouteHostBase
	handler, _ := newPublicPluginHandler(t, &fakePluginHost{plugins: []PluginInfo{platformPlugin("site", anonymous("/", base))}})
	homeLink := regexp.MustCompile(`<a\b[^>]*\shref="/"[^>]*>`)
	for path, status := range map[string]int{"/admin/nothing": http.StatusNotFound, "/nothing": http.StatusNotFound} {
		request := publicRequest(http.MethodGet, "http://app.localhost:8080"+path, nil, false)
		request.AddCookie(session())
		response := serve(handler, request)
		links := homeLink.FindAllString(response.Body.String(), -1)
		if response.Code != status || len(links) == 0 {
			t.Fatalf("%s: %d, %d home links", path, response.Code, len(links))
		}
		for _, link := range links {
			if !strings.Contains(link, `hx-boost="false"`) {
				t.Fatalf("%s: boosted home link %s", path, link)
			}
		}
	}
}

func TestPublicPluginRefusesAnOversizedBodyNoStore(t *testing.T) {
	upstream := newPluginUpstream(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") })
	base := pluginsdk.RouteHostBase
	handler, _ := newPublicPluginHandler(t, &fakePluginHost{target: PluginTarget{Port: upstream.port(t)}, plugins: []PluginInfo{platformPlugin("site", anonymous("/pay", base))}})
	request := publicRequest(http.MethodPost, "http://app.localhost:8080/pay", strings.NewReader(strings.Repeat("a", maxRequestBody+1)), false)
	if response := serve(handler, request); response.Code != http.StatusRequestEntityTooLarge || response.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("oversized body: %d, Cache-Control %q", response.Code, response.Header().Get("Cache-Control"))
	}
	if upstream.count() != 0 {
		t.Fatal("an oversized body reached the plugin")
	}
}

func TestPublicPluginRedirectsStayOnTheOrigin(t *testing.T) {
	var location string
	upstream := newPluginUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", location)
		w.WriteHeader(http.StatusSeeOther)
	})
	handler, _ := newPublicPluginHandler(t, &fakePluginHost{target: PluginTarget{Port: upstream.port(t)}, plugins: []PluginInfo{platformPlugin("site", anonymous("/", pluginsdk.RouteHostBase))}})
	for target, want := range map[string]string{"/thanks": "/thanks", "thanks": "/thanks", "//evil.example/x": "", "/.//evil.example/x": "", "https://evil.example/": ""} {
		location = target
		response := serve(handler, publicRequest(http.MethodGet, "http://app.localhost:8080/", nil, false))
		if want == "" {
			if response.Code != http.StatusBadGateway {
				t.Errorf("Location %q: status %d, header %q", target, response.Code, response.Header().Get("Location"))
			}
			continue
		}
		if response.Code != http.StatusSeeOther || response.Header().Get("Location") != want {
			t.Errorf("Location %q: %d %q, want %q", target, response.Code, response.Header().Get("Location"), want)
		}
	}
}

// Console pages stay no-store whatever the plugin says.
func TestPluginConsolePagesStayNoStore(t *testing.T) {
	upstream := newPluginUpstream(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=600")
		_, _ = io.WriteString(w, "console")
	})
	auth, tenancy := ownerFakes()
	handler := newPluginTestHandler(auth, tenancy, &fakePluginHost{target: PluginTarget{Port: upstream.port(t)}})
	if response := serve(handler, pluginRequest(http.MethodGet, "/plugins/example/", nil, false)); response.Code != http.StatusOK || response.Header().Get("Cache-Control") != "no-store" || strings.Contains(strings.Join(response.Header().Values("Vary"), ","), "HX-Request") {
		t.Fatalf("console page: %d %v", response.Code, response.Header())
	}
}

func TestPublicPluginMountsKeepEveryCacheDirective(t *testing.T) {
	upstream := newPluginUpstream(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Add("Cache-Control", "max-age=60")
		w.Header().Add("Cache-Control", "private")
		_, _ = io.WriteString(w, "ok")
	})
	handler, _ := newPublicPluginHandler(t, &fakePluginHost{target: PluginTarget{Port: upstream.port(t)}, plugins: []PluginInfo{platformPlugin("site", anonymous("/pricing", pluginsdk.RouteHostBase))}})
	response := serve(handler, publicRequest(http.MethodGet, "http://app.localhost:8080/pricing", nil, false))
	if got := strings.Join(response.Header().Values("Cache-Control"), ", "); got != "max-age=60, private" {
		t.Fatalf("Cache-Control = %q", got)
	}
}

func TestPublicPluginMountsRefuseWorkersAndEscapedPaths(t *testing.T) {
	upstream := newPluginUpstream(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") })
	base := pluginsdk.RouteHostBase
	handler, _ := newPublicPluginHandler(t, &fakePluginHost{target: PluginTarget{Port: upstream.port(t)}, plugins: []PluginInfo{
		platformPlugin("site", anonymous("/", base), anonymous("/pricing", base), anonymous("/assets-cdn/js", base)),
	}})
	for _, path := range []string{"/", "/pricing/sw.js"} {
		request := publicRequest(http.MethodGet, "http://app.localhost:8080"+path, nil, false)
		request.Header.Set("Service-Worker", "script")
		if response := serve(handler, request); response.Code != http.StatusNotFound || response.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("worker script at %s: %d, Cache-Control %q", path, response.Code, response.Header().Get("Cache-Control"))
		}
	}
	tenant := pluginsdk.RouteHostTenant
	store, _ := newPublicPluginHandler(t, &fakePluginHost{target: PluginTarget{Port: upstream.port(t)}, plugins: []PluginInfo{tenantPlugin("store", anonymous("/", tenant))}})
	slashless := publicRequest(http.MethodGet, "http://demo.localhost/p/store", nil, false)
	slashless.Header.Set("Service-Worker", "script")
	if response := serve(store, slashless); response.Code != http.StatusNotFound {
		t.Fatalf("worker script at the slashless /p/store: %d", response.Code)
	}
	// Under /p/<plugin>/ a worker's scope stays inside the plugin.
	worker := publicRequest(http.MethodGet, "http://app.localhost:8080/p/site/assets-cdn/js/sw.js", nil, false)
	worker.Header.Set("Service-Worker", "script")
	if response := serve(handler, worker); response.Code != http.StatusOK {
		t.Fatalf("worker script under /p/: %d", response.Code)
	}
	for _, path := range []string{"/pricing/%252e%252e/admin", "/pricing/a%252Fb", "/pricing/a%255cb", "/pricing/%2e%2e/admin", "/pricing/%2e/x", "/pricing/a%2F%2Fb", "/pricing/a%5cb", "/pricing/a%2Fb", "/pricing/a%2fb", "/pricing/%2570rivate"} {
		if response := serve(handler, publicRequest(http.MethodGet, "http://app.localhost:8080"+path, nil, false)); response.Code != http.StatusNotFound {
			t.Fatalf("%s: %d", path, response.Code)
		}
	}
	// A literal dot or empty segment is redirected to the canonical path,
	// method kept, which is checked again when the client follows it.
	for _, path := range []string{"/pricing//a", "/pricing/./a", "/pricing/a/../b"} {
		response := serve(handler, publicRequest(http.MethodPost, "http://app.localhost:8080"+path, nil, false))
		if response.Code != http.StatusTemporaryRedirect || !strings.HasPrefix(response.Header().Get("Location"), "/pricing/") {
			t.Fatalf("%s: %d %q", path, response.Code, response.Header().Get("Location"))
		}
	}
	if upstream.count() != 1 {
		t.Fatalf("upstream requests = %d, want the /p/ worker only", upstream.count())
	}
}

// Browsing public pages never spends the sign-in budget of the client.
func TestPublicPluginRoutesKeepTheSignInBudget(t *testing.T) {
	upstream := newPluginUpstream(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") })
	handler, _ := newPublicPluginHandler(t, &fakePluginHost{target: PluginTarget{Port: upstream.port(t)}, plugins: []PluginInfo{platformPlugin("site", anonymous("/pricing", pluginsdk.RouteHostBase))}})
	for range 40 {
		request := publicRequest(http.MethodGet, "http://app.localhost:8080/pricing", nil, false)
		request.RemoteAddr = "198.51.100.9:4000"
		serve(handler, request)
	}
	signIn := httptest.NewRequest(http.MethodPost, "http://app.localhost:8080/sign-in/oidc", nil)
	signIn.RemoteAddr = "198.51.100.9:4000"
	if response := serve(handler, signIn); response.Code == http.StatusTooManyRequests {
		t.Fatal("public pages spent the sign-in budget")
	}
}

func TestPublicPluginPagesFollowTheAccountLanguageAndVaryOnWorkers(t *testing.T) {
	upstream := newPluginUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, r.Header.Get(pluginsdk.HeaderLocale)+" "+r.Header.Get(pluginsdk.HeaderUserID)+r.Header.Get(pluginsdk.HeaderPrincipalID))
	})
	auth, tenancy := defaultFakes()
	auth.identity = platformAdmin
	auth.identity.Locale = "fr"
	plugins := &fakePluginHost{target: PluginTarget{Port: upstream.port(t)}, plugins: []PluginInfo{platformPlugin("site", anonymous("/", pluginsdk.RouteHostBase))}}
	handler := newPlatformPluginHandler(auth, tenancy, plugins, true, true)
	signedIn := publicRequest(http.MethodGet, "http://app.localhost:8080/", nil, false)
	signedIn.Header.Set("Accept-Language", "es")
	signedIn.AddCookie(session())
	response := serve(handler, signedIn)
	if response.Code != http.StatusOK || response.Body.String() != "fr " {
		t.Fatalf("signed-in visitor: %d %q", response.Code, response.Body)
	}
	anonymousVisitor := publicRequest(http.MethodGet, "http://app.localhost:8080/", nil, false)
	anonymousVisitor.Header.Set("Accept-Language", "es")
	if response := serve(handler, anonymousVisitor); response.Body.String() != "es " {
		t.Fatalf("anonymous visitor: %q", response.Body)
	}
	worker := publicRequest(http.MethodGet, "http://app.localhost:8080/", nil, false)
	worker.Header.Set("Service-Worker", "script")
	for name, response := range map[string]*httptest.ResponseRecorder{"page": serve(handler, anonymousVisitor), "worker": serve(handler, worker)} {
		if !strings.Contains(strings.Join(response.Header().Values("Vary"), ","), "Service-Worker") {
			t.Fatalf("%s: Vary = %v", name, response.Header().Values("Vary"))
		}
	}
}

// The host's own answers on a public mount vary like the plugin's, and the
// locale inputs are part of the cache key.
func TestPublicPluginResponsesCarryTheirCacheKey(t *testing.T) {
	upstream := newPluginUpstream(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") })
	base := pluginsdk.RouteHostBase
	handler, _ := newPublicPluginHandler(t, &fakePluginHost{target: PluginTarget{Port: upstream.port(t)}, plugins: []PluginInfo{
		platformPlugin("site", anonymous("/pricing", base), pluginsdk.Route{Prefix: "/pricing/private", Host: base, Access: pluginsdk.RouteAccessPrincipal}),
	}})
	for _, fragment := range []bool{false, true} {
		for _, path := range []string{"/pricing", "/pricing/private"} {
			response := serve(handler, publicRequest(http.MethodGet, "http://app.localhost:8080"+path, nil, fragment))
			vary := strings.Join(response.Header().Values("Vary"), ",")
			for _, want := range []string{"HX-Request", "Service-Worker", "Accept-Language", "Cookie"} {
				if !strings.Contains(vary, want) {
					t.Errorf("fragment=%v %s (%d): Vary %q lacks %s", fragment, path, response.Code, vary, want)
				}
			}
		}
	}
}

// A plugin owning the base root moves the signed-in landing to /home: sign-in
// and tenant selection still reach the workspace, never the plugin page.
func TestBaseRootPluginKeepsTheSignedInLanding(t *testing.T) {
	upstream := newPluginUpstream(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "landing page") })
	base := pluginsdk.RouteHostBase
	// A tenant owner with one organization, whose session selected the tenant.
	auth, tenancy := ownerFakes()
	tenancy.organizations = []tenantdomain.Organization{tenancy.resolveOrganization}
	owned, _ := newPublicPluginHandlerWith(&fakePluginHost{target: PluginTarget{Port: upstream.port(t)}, plugins: []PluginInfo{platformPlugin("site", anonymous("/", base))}}, auth, tenancy)
	plain, _ := newPublicPluginHandlerWith(&fakePluginHost{}, auth, tenancy)
	for name, test := range map[string]struct {
		handler http.Handler
		landing string
	}{"plugin root": {owned, "/home"}, "host root": {plain, "/"}} {
		signIn := publicRequest(http.MethodGet, "http://app.localhost:8080/sign-in", nil, false)
		signIn.AddCookie(session())
		selectTenant := publicRequest(http.MethodPost, "http://app.localhost:8080/tenants/"+httpTenantID+"/select", nil, false)
		selectTenant.AddCookie(session())
		for _, request := range []*http.Request{signIn, selectTenant} {
			if response := serve(test.handler, request); response.Code != http.StatusSeeOther || response.Header().Get("Location") != test.landing {
				t.Fatalf("%s: %s %s = %d %q, want %q", name, request.Method, request.URL.Path, response.Code, response.Header().Get("Location"), test.landing)
			}
		}
		landing := publicRequest(http.MethodGet, "http://app.localhost:8080"+test.landing, nil, false)
		landing.AddCookie(session())
		if response := serve(test.handler, landing); response.Code != http.StatusSeeOther || response.Header().Get("Location") != "/o/main/" {
			t.Fatalf("%s: landing = %d %q, want the organization", name, response.Code, response.Header().Get("Location"))
		}
		// The workspace a base-host session opens never links the plugin root;
		// without an organization the tenant shell links home to the landing.
		for _, organizations := range [][]tenantdomain.Organization{{tenancy.resolveOrganization}, nil} {
			tenancy.organizations = organizations
			workspace := publicRequest(http.MethodGet, "http://app.localhost:8080/admin", nil, false)
			workspace.AddCookie(session())
			response := serve(test.handler, workspace)
			body := response.Body.String()
			if response.Code != http.StatusOK || organizations == nil && !strings.Contains(body, `href="`+test.landing+`"`) {
				t.Fatalf("%s, %d organizations: workspace = %d, no link to %s", name, len(organizations), response.Code, test.landing)
			}
			if test.landing != "/" && strings.Contains(body, `href="/"`) {
				t.Fatalf("%s, %d organizations: the workspace links the plugin root", name, len(organizations))
			}
		}
		tenancy.organizations = []tenantdomain.Organization{tenancy.resolveOrganization}
	}
	// On a tenant host the root stays the landing.
	tenantSignIn := publicRequest(http.MethodGet, "http://demo.localhost/sign-in", nil, false)
	tenantSignIn.AddCookie(session())
	if response := serve(owned, tenantSignIn); response.Header().Get("Location") != "/" {
		t.Fatalf("tenant host landing = %q", response.Header().Get("Location"))
	}
	if upstream.count() != 0 {
		t.Fatal("a signed-in landing reached the plugin")
	}
}

// A refused redirect names its origin only in the log: the query of a
// callback may carry a code.
func TestRefusedPluginRedirectLogsItsOriginOnly(t *testing.T) {
	upstream := newPluginUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://elsewhere.example/callback?code=marker-7f3a", http.StatusFound)
	})
	base := pluginsdk.RouteHostBase
	handler, logs := newPublicPluginHandler(t, &fakePluginHost{target: PluginTarget{Port: upstream.port(t)}, plugins: []PluginInfo{platformPlugin("site", anonymous("/callback", base))}})
	if response := serve(handler, publicRequest(http.MethodGet, "http://app.localhost:8080/callback", nil, false)); response.Code != http.StatusBadGateway {
		t.Fatalf("status %d", response.Code)
	}
	if strings.Contains(logs.String(), "marker-7f3a") || !strings.Contains(logs.String(), "https://elsewhere.example") {
		t.Fatalf("log:\n%s", logs)
	}
}

func TestTenantPluginServesTheBaseHostWithoutATenant(t *testing.T) {
	upstream := newPluginUpstream(t, func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "store "+r.URL.Path) })
	base, tenant := pluginsdk.RouteHostBase, pluginsdk.RouteHostTenant
	handler, _ := newPublicPluginHandler(t, &fakePluginHost{target: PluginTarget{Port: upstream.port(t), Token: "s3cret"}, plugins: []PluginInfo{
		tenantPlugin("store", anonymous("/callback", base), anonymous("/catalog", tenant)),
	}})
	request := publicRequest(http.MethodGet, "http://app.localhost:8080/p/store/callback?state=s", nil, false)
	request.Header.Set("X-Plugin-Tenant-Id", "forged")
	request.AddCookie(session())
	if response := serve(handler, request); response.Code != http.StatusOK || response.Body.String() != "store /callback" {
		t.Fatalf("base host: %d %q", response.Code, response.Body)
	}
	received := upstream.requests[0]
	for header, want := range map[string]string{
		"X-Plugin-Tenant-Id":   "",
		"X-Plugin-User-Id":     "",
		"Cookie":               "",
		"X-Plugin-Base-Path":   "/p/store/",
		"X-Plugin-Origin":      "http://app.localhost:8080",
		"X-Plugin-Base-Origin": "http://app.localhost:8080",
	} {
		if got := received.Header.Get(header); got != want {
			t.Errorf("%s = %q, want %q", header, got, want)
		}
	}
	// Each host serves the routes declared for it only, and a base route
	// is never a direct claim.
	for _, address := range []string{
		"http://app.localhost:8080/p/store/catalog",
		"http://app.localhost:8080/callback",
		"http://demo.localhost/p/store/callback",
	} {
		if response := serve(handler, publicRequest(http.MethodGet, address, nil, false)); response.Code == http.StatusOK {
			t.Errorf("%s: %d", address, response.Code)
		}
	}
	if upstream.count() != 1 {
		t.Fatalf("the plugin was reached %d times", upstream.count())
	}
	// On a tenant host the base origin stays the base host.
	if response := serve(handler, publicRequest(http.MethodGet, "http://demo.localhost/p/store/catalog", nil, false)); response.Code != http.StatusOK {
		t.Fatalf("tenant host: %d", response.Code)
	}
	if received := upstream.requests[1]; received.Header.Get("X-Plugin-Origin") != "http://demo.localhost:8080" || received.Header.Get("X-Plugin-Base-Origin") != "http://app.localhost:8080" {
		t.Fatalf("forwarded %v", received.Header)
	}
}

func TestTenantPluginBaseRouteNeedsNoActivation(t *testing.T) {
	upstream := newPluginUpstream(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "store") })
	base, tenant := pluginsdk.RouteHostBase, pluginsdk.RouteHostTenant
	plugins := &fakePluginHost{target: PluginTarget{Port: upstream.port(t), Token: "s3cret"}, plugins: []PluginInfo{
		tenantPlugin("store", anonymous("/callback", base), anonymous("/catalog", tenant)),
	}}
	// No tenant enabled the plugin.
	activation := newFakeActivation(plugins)
	activation.off["store"] = true
	auth, tenancy := defaultFakes()
	handler, _ := newPublicPluginHandlerActivated(plugins, auth, tenancy, activation)
	// The base route names no tenant: no activation decides, signed in or not.
	for _, signedIn := range []bool{false, true} {
		request := publicRequest(http.MethodGet, "http://app.localhost:8080/p/store/callback", nil, false)
		if signedIn {
			request.AddCookie(session())
		}
		if response := serve(handler, request); response.Code != http.StatusOK || response.Body.String() != "store" {
			t.Fatalf("signedIn=%v: %d %q", signedIn, response.Code, response.Body)
		}
	}
	// The tenant host still answers for the tenants that enabled it only.
	if response := serve(handler, publicRequest(http.MethodGet, "http://demo.localhost/p/store/catalog", nil, false)); response.Code != http.StatusNotFound {
		t.Fatalf("tenant host: %d", response.Code)
	}
	if upstream.count() != 2 {
		t.Fatalf("the plugin was reached %d times", upstream.count())
	}
}
