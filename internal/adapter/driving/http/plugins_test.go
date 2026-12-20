package httpadapter

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	plugindomain "github.com/beewii/rag/internal/core/plugins/domain"
	"github.com/beewii/rag/pkg/pluginsdk"
)

type fakePluginHost struct {
	target   PluginTarget
	err      error
	plugins  []PluginInfo
	resolved int
	// liveRoutes, when set, are the routes of the serving process instead of
	// the listed manifest, as after a restart into another binary.
	liveRoutes []pluginsdk.Route
	// grants are the keys granted by role, then by plugin; nil grants every
	// declared permission to every role.
	grants     map[string]map[string][]string
	grantsErr  error
	grantRoles [][]string
}

func (f *fakePluginHost) List() []PluginInfo { return f.plugins }

var (
	tenantManifest   = pluginsdk.Manifest{Scope: pluginsdk.ScopeTenant}
	platformManifest = pluginsdk.Manifest{Scope: pluginsdk.ScopePlatform}
	// exampleManifest is the console of the example plugin, unless the
	// target declares another manifest.
	exampleManifest = pluginsdk.Manifest{
		Scope:       pluginsdk.ScopeTenant,
		Routes:      []pluginsdk.Route{{Prefix: "/", Host: pluginsdk.RouteHostTenant, Access: pluginsdk.RouteAccessAdmin, Permission: "manage", FullDocument: true}},
		Permissions: []pluginsdk.Permission{{Key: "manage", DefaultRoles: []string{pluginsdk.RoleTenantOwner}}},
	}
)

func (f *fakePluginHost) exampleManifest() pluginsdk.Manifest {
	if len(f.target.Manifest.Routes) > 0 {
		return f.target.Manifest
	}
	return exampleManifest
}

// UITarget serves example as a tenant plugin, and any listed plugin with a UI
// in its own scope.
func (f *fakePluginHost) UITarget(_ context.Context, name string, scope pluginsdk.Scope) (PluginTarget, error) {
	f.resolved++
	if name == "example" && scope == pluginsdk.ScopeTenant {
		target := f.target
		target.Manifest = f.exampleManifest()
		return target, f.err
	}
	for _, plugin := range f.plugins {
		if plugin.Name == name && name != "example" && plugin.HasUI && plugin.Manifest.Scope == scope {
			target := f.target
			target.DisplayName, target.Manifest = plugin.DisplayName, plugin.Manifest
			if f.liveRoutes != nil {
				target.Manifest.Routes = f.liveRoutes
			}
			return target, f.err
		}
	}
	return PluginTarget{}, ErrPluginNotFound
}

func (f *fakePluginHost) GrantedPermissions(_ context.Context, roles []string) (map[string][]string, error) {
	f.grantRoles = append(f.grantRoles, slices.Clone(roles))
	if f.grantsErr != nil {
		return nil, f.grantsErr
	}
	granted := map[string][]string{}
	if len(roles) == 0 {
		return granted, nil
	}
	if f.grants == nil {
		for _, permission := range f.exampleManifest().Permissions {
			granted["example"] = append(granted["example"], permission.Key)
		}
		for _, plugin := range f.plugins {
			for _, permission := range plugin.Manifest.Permissions {
				granted[plugin.Name] = append(granted[plugin.Name], permission.Key)
			}
		}
		return granted, nil
	}
	for _, role := range roles {
		for plugin, keys := range f.grants[role] {
			granted[plugin] = append(granted[plugin], keys...)
		}
	}
	return granted, nil
}

// pluginUpstream is a plugin UI that records what it receives.
type pluginUpstream struct {
	mu       sync.Mutex
	requests []*http.Request
	bodies   []string
	respond  func(http.ResponseWriter, *http.Request)
	server   *httptest.Server
}

func newPluginUpstream(t *testing.T, respond func(http.ResponseWriter, *http.Request)) *pluginUpstream {
	t.Helper()
	upstream := &pluginUpstream{respond: respond}
	upstream.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		upstream.mu.Lock()
		upstream.requests = append(upstream.requests, r)
		upstream.bodies = append(upstream.bodies, string(body))
		upstream.mu.Unlock()
		upstream.respond(w, r)
	}))
	t.Cleanup(upstream.server.Close)
	return upstream
}

func (u *pluginUpstream) port(t *testing.T) uint32 {
	t.Helper()
	parsed, err := url.Parse(u.server.URL)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.ParseUint(parsed.Port(), 10, 32)
	if err != nil {
		t.Fatal(err)
	}
	return uint32(port)
}

func (u *pluginUpstream) count() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return len(u.requests)
}

func newPluginTestHandler(auth *fakeAuth, tenancy *fakeTenancy, plugins PluginHost) http.Handler {
	return NewHandler(Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Readiness: fakeReadiness{}, Auth: auth, Tenancy: tenancy, Plugins: plugins, PluginActivation: newFakeActivation(plugins), BaseURL: "http://app.localhost:8080", SourceCodeURL: "https://git.example.test/app", SessionTTL: time.Hour, AuthRequestTTL: 10 * time.Minute, AuthHandoffTTL: time.Minute, AuthRateLimitPerClient: 30, AuthRateLimitGlobal: 100, TenantConsoleWrites: true, Development: true})
}

func pluginRequest(method, target string, body io.Reader, fragment bool) *http.Request {
	request := httptest.NewRequest(method, "http://demo.localhost"+target, body)
	request.AddCookie(session())
	if fragment {
		request.Header.Set("HX-Request", "true")
	}
	return request
}

func serve(handler http.Handler, request *http.Request) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder
}

func TestPluginProxyForwardsAsTheHostStates(t *testing.T) {
	upstream := newPluginUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Set-Cookie", "plugin=1")
		w.Header().Set("Content-Security-Policy", "script-src *")
		w.Header().Set("X-Frame-Options", "ALLOWALL")
		w.Header().Set("Clear-Site-Data", `"cookies"`)
		w.Header().Set("Refresh", "0;url=https://evil.example/")
		w.Header().Set("Service-Worker-Allowed", "/")
		w.Header().Set("X-Plugin-Tenant-Id", "echo")
		w.Header().Set("X-Plugin-Foo", "echo")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if r.Header.Get("HX-Request") == "true" {
			_, _ = io.WriteString(w, "<main>fragment</main>")
			return
		}
		_, _ = io.WriteString(w, "<!doctype html><main>document</main>")
	})
	auth, tenancy := ownerFakes()
	handler := newPluginTestHandler(auth, tenancy, &fakePluginHost{target: PluginTarget{Port: upstream.port(t), Token: "s3cret"}})

	for _, fragment := range []bool{false, true} {
		request := pluginRequest(http.MethodPost, "/plugins/example/settings/a%3Fb?x=1&y=2", strings.NewReader("greeting=hi"), fragment)
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		request.Header.Set("Authorization", "Bearer client")
		request.Header.Set("X-Plugin-Tenant-Id", "forged")
		request.Header.Set("X-Plugin-Token", "forged")
		request.Header.Set("X-Plugin-Origin", "https://evil.example")
		request.Header.Set("X-Plugin-Base-Origin", "https://evil.example")
		request.Header["x-plugin-foo"] = []string{"forged"}
		request.Header.Set("HX-Target", "#main")
		request.AddCookie(&http.Cookie{Name: developmentThemeCookieName, Value: "dark"})
		response := serve(handler, request)
		if response.Code != http.StatusOK {
			t.Fatalf("status = %d: %s", response.Code, response.Body)
		}
		want := "<!doctype html><main>document</main>"
		if fragment {
			want = "<main>fragment</main>"
		}
		if response.Body.String() != want {
			t.Fatalf("body = %q, want %q", response.Body, want)
		}
		if response.Header().Get("Set-Cookie") != "" || len(response.Header().Values("Content-Security-Policy")) != 1 || strings.Contains(response.Header().Get("Content-Security-Policy"), "script-src *") || response.Header().Get("X-Frame-Options") != "DENY" || response.Header().Get("X-Plugin-Tenant-Id") != "" || response.Header().Get("X-Plugin-Foo") != "" || response.Header().Get("Clear-Site-Data") != "" || response.Header().Get("Refresh") != "" || response.Header().Get("Service-Worker-Allowed") != "" {
			t.Fatalf("response headers = %v", response.Header())
		}
	}

	if upstream.count() != 2 {
		t.Fatalf("upstream requests = %d", upstream.count())
	}
	got := upstream.requests[1]
	for _, mount := range []string{"/plugins/%65xample", "/%70lugins/example"} {
		response := serve(handler, pluginRequest(http.MethodGet, mount+"/items/a%3Fb", nil, true))
		if path := upstream.requests[len(upstream.requests)-1].URL.EscapedPath(); response.Code != http.StatusOK || path != "/items/a%3Fb" {
			t.Fatalf("escaped mount %s: status %d, upstream path %q", mount, response.Code, path)
		}
	}
	if got.Method != http.MethodPost || got.URL.EscapedPath() != "/settings/a%3Fb" || got.URL.RawQuery != "x=1&y=2" || upstream.bodies[1] != "greeting=hi" {
		t.Fatalf("upstream request = %s %s ? %s body=%q", got.Method, got.URL.EscapedPath(), got.URL.RawQuery, upstream.bodies[1])
	}
	for header, value := range map[string]string{
		"X-Plugin-Tenant-Id":   httpTenantID,
		"X-Plugin-User-Id":     httpUserID,
		"X-Plugin-Locale":      "en",
		"X-Plugin-Base-Path":   "/plugins/example/",
		"X-Plugin-Source-URL":  "https://git.example.test/app",
		"X-Plugin-Token":       "s3cret",
		"X-Plugin-Theme":       "dark",
		"X-Plugin-Origin":      "http://demo.localhost:8080",
		"X-Plugin-Base-Origin": "http://app.localhost:8080",
		"Hx-Target":            "#main",
		"Hx-Request":           "true",
	} {
		if got.Header.Get(header) != value {
			t.Errorf("upstream %s = %q, want %q", header, got.Header.Get(header), value)
		}
	}
	if got.Header.Get("X-Plugin-Request-Id") == "" || got.Header.Get("Cookie") != "" || got.Header.Get("Authorization") != "" || got.Header.Get("X-Plugin-Foo") != "" {
		t.Fatalf("upstream headers = %v", got.Header)
	}
}

func TestPluginProxyConfinesRedirects(t *testing.T) {
	var location string
	upstream := newPluginUpstream(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", location)
		w.Header().Set("HX-Redirect", location)
		w.WriteHeader(http.StatusSeeOther)
	})
	auth, tenancy := ownerFakes()
	handler := newPluginTestHandler(auth, tenancy, &fakePluginHost{target: PluginTarget{Port: upstream.port(t), Token: "s3cret"}})
	for _, tt := range []struct{ location, want string }{
		{"/", "/plugins/example/"},
		{"/saved?ok=1", "/plugins/example/saved?ok=1"},
		{"/?done=greeting", "/plugins/example/?done=greeting"},
		{"done", "/plugins/example/settings/done"},
		{"../../../admin", "/plugins/example/admin"},
		{"/a/../b/", "/plugins/example/b/"},
	} {
		location = tt.location
		response := serve(handler, pluginRequest(http.MethodPost, "/plugins/example/settings/form", nil, false))
		if response.Code != http.StatusSeeOther || response.Header().Get("Location") != tt.want || response.Header().Get("HX-Redirect") != tt.want {
			t.Fatalf("Location %q: status=%d location=%q hx=%q, want %q", tt.location, response.Code, response.Header().Get("Location"), response.Header().Get("HX-Redirect"), tt.want)
		}
	}
	for _, own := range []struct{ location, want string }{
		{upstream.server.URL, "/plugins/example/"},
		{upstream.server.URL + "?x=1", "/plugins/example/?x=1"},
	} {
		location = own.location
		if response := serve(handler, pluginRequest(http.MethodPost, "/plugins/example/settings/form", nil, false)); response.Header().Get("Location") != own.want {
			t.Fatalf("own-origin Location %q = %q, want %q", own.location, response.Header().Get("Location"), own.want)
		}
	}
	location = upstream.server.URL + "/done?x=1"
	if response := serve(handler, pluginRequest(http.MethodPost, "/plugins/example/form", nil, false)); response.Header().Get("Location") != "/plugins/example/done?x=1" {
		t.Fatalf("own-origin Location = %d %q", response.Code, response.Header().Get("Location"))
	}
	for _, outside := range []string{"https://evil.example/", "//evil.example/", "http://127.0.0.1:1/x", "https" + strings.TrimPrefix(upstream.server.URL, "http") + "/x"} {
		location = outside
		for _, fragment := range []bool{false, true} {
			response := serve(handler, pluginRequest(http.MethodPost, "/plugins/example/form", nil, fragment))
			if response.Code != http.StatusBadGateway || response.Header().Get("Location") != "" {
				t.Fatalf("Location %q: status=%d location=%q, want 502 without it", outside, response.Code, response.Header().Get("Location"))
			}
			assertDocumentShape(t, response, fragment)
		}
	}
}

func TestPluginProxyAccess(t *testing.T) {
	upstream := newPluginUpstream(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") })
	host := &fakePluginHost{target: PluginTarget{Port: upstream.port(t), Token: "s3cret"}}

	auth, tenancy := defaultFakes()
	anonymous := httptest.NewRequest(http.MethodGet, "http://demo.localhost/plugins/example/", nil)
	if response := serve(newPluginTestHandler(auth, tenancy, host), anonymous); response.Code != http.StatusSeeOther || !strings.HasPrefix(response.Header().Get("Location"), "/sign-in") {
		t.Fatalf("anonymous: status=%d location=%q", response.Code, response.Header().Get("Location"))
	}
	if response := serve(newPluginTestHandler(auth, tenancy, host), pluginRequest(http.MethodGet, "/plugins/example/", nil, false)); response.Code != http.StatusForbidden {
		t.Fatalf("member: status=%d", response.Code)
	}

	auth, tenancy = ownerFakes()
	handler := newPluginTestHandler(auth, tenancy, host)
	if response := serve(handler, pluginRequest(http.MethodGet, "/plugins/example/", nil, false)); response.Code != http.StatusOK {
		t.Fatalf("owner: status=%d", response.Code)
	}
	crossOrigin := pluginRequest(http.MethodPost, "/plugins/example/", strings.NewReader("a=1"), false)
	crossOrigin.Header.Set("Origin", "https://evil.example")
	if response := serve(handler, crossOrigin); response.Code != http.StatusForbidden {
		t.Fatalf("cross-origin POST: status=%d", response.Code)
	}
	before := upstream.count()
	if response := serve(handler, pluginRequest(http.MethodPost, "/plugins/example/", bytes.NewReader(make([]byte, maxRequestBody)), false)); response.Code != http.StatusOK {
		t.Fatalf("body at the limit: status=%d", response.Code)
	}
	known := pluginRequest(http.MethodPost, "/plugins/example/", bytes.NewReader(make([]byte, maxRequestBody+1)), false)
	unknown := pluginRequest(http.MethodPost, "/plugins/example/", io.MultiReader(bytes.NewReader(make([]byte, maxRequestBody)), strings.NewReader("x")), false)
	unknown.ContentLength = -1
	for name, request := range map[string]*http.Request{"known length": known, "unknown length": unknown} {
		if response := serve(handler, request); response.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("oversized body with %s: status=%d", name, response.Code)
		}
	}
	if upstream.count() != before+1 {
		t.Fatalf("a refused request reached the plugin: %d requests, want %d", upstream.count(), before+1)
	}
	unavailable := &fakePluginHost{err: ErrPluginUnavailable}
	oversized := pluginRequest(http.MethodPost, "/plugins/example/", bytes.NewReader(make([]byte, maxRequestBody+1)), false)
	if response := serve(newPluginTestHandler(auth, tenancy, unavailable), oversized); response.Code != http.StatusRequestEntityTooLarge || unavailable.resolved != 0 {
		t.Fatalf("oversized body: status %d after %d resolutions, want 413 before any", response.Code, unavailable.resolved)
	}
}

func TestPluginProxyErrors(t *testing.T) {
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closedPort := uint32(closed.Addr().(*net.TCPAddr).Port)
	_ = closed.Close()
	for _, tt := range []struct {
		name string
		path string
		host *fakePluginHost
		code int
	}{
		{name: "unknown", path: "/plugins/missing/", host: &fakePluginHost{}, code: http.StatusNotFound},
		{name: "without UI", path: "/plugins/example/", host: &fakePluginHost{err: ErrPluginNotFound}, code: http.StatusNotFound},
		{name: "unavailable", path: "/plugins/example/", host: &fakePluginHost{err: ErrPluginUnavailable}, code: http.StatusServiceUnavailable},
		{name: "upstream down", path: "/plugins/example/", host: &fakePluginHost{target: PluginTarget{Port: closedPort, Token: "t"}}, code: http.StatusBadGateway},
	} {
		for _, fragment := range []bool{false, true} {
			auth, tenancy := ownerFakes()
			response := serve(newPluginTestHandler(auth, tenancy, tt.host), pluginRequest(http.MethodGet, tt.path, nil, fragment))
			if response.Code != tt.code {
				t.Fatalf("%s fragment=%v: status=%d, want %d", tt.name, fragment, response.Code, tt.code)
			}
			assertDocumentShape(t, response, fragment)
		}
	}
}

func TestPluginRoutesAbsentWithoutPlugins(t *testing.T) {
	auth, tenancy := ownerFakes()
	if response := serve(newPluginTestHandler(auth, tenancy, nil), pluginRequest(http.MethodGet, "/plugins/example/", nil, false)); response.Code != http.StatusNotFound {
		t.Fatalf("status=%d", response.Code)
	}
}

func assertDocumentShape(t *testing.T, response *httptest.ResponseRecorder, fragment bool) {
	t.Helper()
	if isDocument := strings.Contains(response.Body.String(), "<!doctype html>"); isDocument == fragment {
		t.Fatalf("document=%v, want %v:\n%s", isDocument, !fragment, response.Body)
	}
}

func TestPluginProxyResponsePolicy(t *testing.T) {
	var respond func(http.ResponseWriter)
	upstream := newPluginUpstream(t, func(w http.ResponseWriter, _ *http.Request) { respond(w) })
	auth, tenancy := ownerFakes()
	handler := newPluginTestHandler(auth, tenancy, &fakePluginHost{target: PluginTarget{Port: upstream.port(t), Token: "s3cret"}})
	request := func() *httptest.ResponseRecorder {
		return serve(handler, pluginRequest(http.MethodGet, "/plugins/example/page", nil, true))
	}

	respond = func(w http.ResponseWriter) {
		w.Header().Set("Cache-Control", "public, max-age=3600")
		w.Header().Set("Expires", "Wed, 21 Oct 2099 07:28:00 GMT")
		_, _ = io.WriteString(w, "page")
	}
	if response := request(); response.Header().Get("Cache-Control") != "no-store" || response.Header().Get("Expires") != "" {
		t.Fatalf("cache headers = %v", response.Header())
	}

	respond = func(w http.ResponseWriter) {
		w.Header().Set("HX-Location", `{"path":"/next","target":"#main"}`)
		w.Header().Set("HX-Push-Url", "false")
		w.Header().Set("HX-Push", "/admin")
		w.Header().Set("HX-Replace-Url", "/replaced")
		w.Header().Set("HX-Redirect", "false")
	}
	response := request()
	var location map[string]string
	if err := json.Unmarshal([]byte(response.Header().Get("HX-Location")), &location); err != nil || location["path"] != "/plugins/example/next" || location["target"] != "#main" {
		t.Fatalf("HX-Location = %q", response.Header().Get("HX-Location"))
	}
	if response.Header().Get("HX-Push-Url") != "false" || response.Header().Get("HX-Push") != "/plugins/example/admin" || response.Header().Get("HX-Replace-Url") != "/plugins/example/replaced" || response.Header().Get("HX-Redirect") != "/plugins/example/false" {
		t.Fatalf("HX history headers = %v", response.Header())
	}

	respond = func(w http.ResponseWriter) {
		w.Header().Set("Location", "/items/a%2Fb")
		w.WriteHeader(http.StatusFound)
	}
	if response := request(); response.Header().Get("Location") != "/plugins/example/items/a%2Fb" {
		t.Fatalf("escaped Location = %q", response.Header().Get("Location"))
	}
	respond = func(w http.ResponseWriter) {
		w.Header().Set("Location", "#details")
		w.WriteHeader(http.StatusFound)
	}
	if response := serve(handler, pluginRequest(http.MethodGet, "/plugins/example/items?tab=archived", nil, true)); response.Header().Get("Location") != "/plugins/example/items?tab=archived#details" {
		t.Fatalf("fragment-only redirect = %q", response.Header().Get("Location"))
	}
	respond = func(w http.ResponseWriter) {
		w.Header().Set("Location", "details")
		w.WriteHeader(http.StatusFound)
	}
	if response := serve(handler, pluginRequest(http.MethodGet, "/plugins/example/items/a%3Fb/edit", nil, true)); response.Header().Get("Location") != "/plugins/example/items/a%3Fb/details" {
		t.Fatalf("relative redirect from an escaped path = %q", response.Header().Get("Location"))
	}
	respond = func(w http.ResponseWriter) {
		w.Header().Set("Location", "/%2e%2e/admin")
		w.WriteHeader(http.StatusFound)
	}
	if response := request(); response.Code != http.StatusBadGateway {
		t.Fatalf("escaped dot segment: status %d", response.Code)
	}

	// An interim response must not carry headers past the filter, nor
	// replace the host's own headers or the final status.
	respond = func(w http.ResponseWriter) {
		w.Header().Set("Set-Cookie", "early=1")
		w.Header().Set("Link", "</style.css>; rel=preload")
		w.WriteHeader(http.StatusEarlyHints)
		w.Header().Del("Set-Cookie")
		w.Header().Del("Link")
		w.Header().Set("Location", "/done")
		w.WriteHeader(http.StatusFound)
	}
	response = request()
	if response.Code != http.StatusFound || response.Header().Get("Set-Cookie") != "" || response.Header().Get("Content-Security-Policy") == "" || response.Header().Get("Location") != "/plugins/example/done" {
		t.Fatalf("after an interim response: status=%d headers=%v", response.Code, response.Header())
	}
}

func TestAdminPluginsPage(t *testing.T) {
	host := &fakePluginHost{plugins: []PluginInfo{
		{Name: "example", Version: "0.1.0", DisplayName: "Example plugin", Description: "Reference plugin bundled with the application.", HasUI: true, Manifest: exampleManifest},
		{Name: "third-party", Version: "2.0.0", DisplayName: "<b>Third</b> party", Description: "Exports rows.", HasUI: false, Manifest: tenantManifest},
		{Name: "unnamed", Version: "1.0.0", HasUI: false, Manifest: tenantManifest},
		{Name: "billing", Version: "3.0.0", DisplayName: "Billing", HasUI: true, Manifest: platformManifest},
	}}
	auth, tenancy := ownerFakes()
	handler := newPluginTestHandler(auth, tenancy, host)
	for _, fragment := range []bool{false, true} {
		response := serve(handler, pluginRequest(http.MethodGet, "/admin/plugins", nil, fragment))
		if response.Code != http.StatusOK {
			t.Fatalf("status = %d", response.Code)
		}
		assertDocumentShape(t, response, fragment)
		body := response.Body.String()
		for _, want := range []string{
			"Example plugin", "Reference plugin bundled with the application",
			`href="/plugins/example/"`,
			"&lt;b&gt;Third&lt;/b&gt; party", "Exports rows.", "No pages", "Version 2.0.0",
			`aria-current="page"`, `href="/admin/plugins"`,
		} {
			if !strings.Contains(body, want) {
				t.Errorf("fragment=%v: page lacks %q", fragment, want)
			}
		}
		if open := regexp.MustCompile(`<a [^>]*href="/plugins/example/"[^>]*>`).FindString(body); !strings.Contains(open, `hx-boost="false"`) {
			t.Errorf("fragment=%v: the Open link is boosted: %s", fragment, open)
		}
		if strings.Contains(body, `href="/plugins/third-party/"`) {
			t.Fatalf("headless link: %s", body)
		}
		// A plugin without a display name is listed by name.
		if !strings.Contains(body, ">unnamed<") {
			t.Fatalf("unnamed plugin: %s", body)
		}
	}

	// The host translates its own controls, never the plugin text.
	french := pluginRequest(http.MethodGet, "/admin/plugins", nil, true)
	french.Header.Set("Accept-Language", "fr")
	if body := serve(handler, french).Body.String(); !strings.Contains(body, "Example plugin") || !strings.Contains(body, "Reference plugin bundled with the application.") || !strings.Contains(body, "Aucune page") {
		t.Fatalf("French page: %s", body)
	}
	for name, plugins := range map[string]PluginHost{"empty": &fakePluginHost{}, "disabled": nil} {
		response := serve(newPluginTestHandler(auth, tenancy, plugins), pluginRequest(http.MethodGet, "/admin/plugins", nil, true))
		if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "No plugin is installed.") {
			t.Fatalf("%s: %d %s", name, response.Code, response.Body)
		}
	}
	if response := serve(handler, pluginRequest(http.MethodGet, "/admin", nil, true)); !strings.Contains(response.Body.String(), `href="/admin/plugins"`) {
		t.Fatal("console navigation lacks the plugins link")
	}

	member, memberTenancy := defaultFakes()
	if response := serve(newPluginTestHandler(member, memberTenancy, host), pluginRequest(http.MethodGet, "/admin/plugins", nil, false)); response.Code != http.StatusForbidden {
		t.Fatalf("member: status %d", response.Code)
	}
	anonymous := httptest.NewRequest(http.MethodGet, "http://demo.localhost/admin/plugins", nil)
	if response := serve(handler, anonymous); response.Code != http.StatusSeeOther || !strings.HasPrefix(response.Header().Get("Location"), "/sign-in") {
		t.Fatalf("anonymous: %d %q", response.Code, response.Header().Get("Location"))
	}
}

func TestPluginProxyDropsTrailers(t *testing.T) {
	upstream := newPluginUpstream(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Trailer", "Set-Cookie, X-Plugin-Tenant-Id")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "body")
		w.(http.Flusher).Flush()
		w.Header().Set("Set-Cookie", "late=1")
		w.Header().Set("X-Plugin-Tenant-Id", "late")
	})
	auth, tenancy := ownerFakes()
	host := httptest.NewServer(newPluginTestHandler(auth, tenancy, &fakePluginHost{target: PluginTarget{Port: upstream.port(t), Token: "s3cret"}}))
	defer host.Close()
	request, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, host.URL+"/plugins/example/", nil)
	request.Host = "demo.localhost"
	request.AddCookie(session())
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK || string(body) != "body" {
		t.Fatalf("status=%d body=%q", response.StatusCode, body)
	}
	if len(response.Trailer) != 0 || response.Header.Get("Trailer") != "" {
		t.Fatalf("trailers relayed: header=%v trailer=%v", response.Header, response.Trailer)
	}
}

func TestPluginProxyDropsRequestTrailers(t *testing.T) {
	upstream := newPluginUpstream(t, func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "ok") })
	auth, tenancy := ownerFakes()
	host := httptest.NewServer(newPluginTestHandler(auth, tenancy, &fakePluginHost{target: PluginTarget{Port: upstream.port(t), Token: "s3cret"}}))
	defer host.Close()
	body := strings.NewReader("")
	request, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, host.URL+"/plugins/example/", io.NopCloser(body))
	request.Host = "demo.localhost"
	request.AddCookie(session())
	request.ContentLength = -1
	request.Trailer = http.Header{"Authorization": {"Bearer trailer"}, pluginsdk.HeaderTenantID: {"forged"}}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK || upstream.count() != 1 {
		t.Fatalf("status=%d upstream requests=%d", response.StatusCode, upstream.count())
	}
	if got := upstream.requests[0]; len(got.Trailer) != 0 || got.Header.Get("Authorization") != "" || got.Header.Get(pluginsdk.HeaderTenantID) != httpTenantID {
		t.Fatalf("upstream trailers=%v tenant=%q", got.Trailer, got.Header.Get(pluginsdk.HeaderTenantID))
	}
}

func TestPluginProxyAbortsACutOffResponse(t *testing.T) {
	upstream := newPluginUpstream(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "partial")
		w.(http.Flusher).Flush()
		connection, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			_ = connection.Close()
		}
	})
	auth, tenancy := ownerFakes()
	host := httptest.NewServer(newPluginTestHandler(auth, tenancy, &fakePluginHost{target: PluginTarget{Port: upstream.port(t), Token: "s3cret"}}))
	defer host.Close()
	request, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, host.URL+"/plugins/example/", nil)
	request.Host = "demo.localhost"
	request.AddCookie(session())
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return
	}
	body, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err == nil {
		t.Fatalf("a cut-off plugin response ended cleanly: %q", body)
	}
}

func TestPluginTransportEndsAStalledBody(t *testing.T) {
	release := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	// Release the handler before Close waits for it.
	defer upstream.Close()
	defer close(release)
	transport := withoutInterimResponses{base: &http.Transport{}, timeout: 200 * time.Millisecond}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	request, _ := http.NewRequestWithContext(ctx, http.MethodGet, upstream.URL, nil)
	response, err := transport.RoundTrip(request)
	if err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	_, err = io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err == nil || time.Since(started) > 5*time.Second {
		t.Fatalf("stalled body: err=%v after %s", err, time.Since(started))
	}
}

// fakeActivation offers example and every tenant plugin of its host to every
// tenant and enables it, except the plugins off lists. It records the changes asked.
type fakeActivation struct {
	mu        sync.Mutex
	host      PluginHost
	off       map[string]bool
	offers    map[string]plugindomain.Offer
	err       error
	changeErr error
	changes   []string
	reads     int
}

func newFakeActivation(host PluginHost) *fakeActivation {
	return &fakeActivation{host: host, off: map[string]bool{}, offers: map[string]plugindomain.Offer{}}
}

func (f *fakeActivation) Offers(context.Context) (map[string]plugindomain.Offer, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return maps.Clone(f.offers), f.err
}

func (f *fakeActivation) SetOffer(_ context.Context, actor plugindomain.PlatformActor, offer plugindomain.Offer, expected int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.changes = append(f.changes, fmt.Sprintf("offer %s all=%t tenants=%v revision=%d by %s", offer.Plugin, offer.AllTenants, offer.TenantIDs, expected, actor.PrincipalID))
	return f.changeErr
}

func (f *fakeActivation) Activations(_ context.Context, tenantID string) ([]plugindomain.Activation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	if f.err != nil {
		return nil, f.err
	}
	if f.host == nil || tenantID == "" {
		return nil, nil
	}
	// The fake host always serves example as a tenant plugin.
	names := []string{"example"}
	for _, plugin := range f.host.List() {
		if plugin.Manifest.Scope == pluginsdk.ScopeTenant && plugin.Name != "example" {
			names = append(names, plugin.Name)
		}
	}
	var activations []plugindomain.Activation
	for _, name := range names {
		activations = append(activations, plugindomain.Activation{Plugin: name, Offered: true, Enabled: !f.off[name], Recorded: true})
	}
	return activations, nil
}

func (f *fakeActivation) Enable(_ context.Context, actor plugindomain.TenantActor, plugin string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.changes = append(f.changes, "enable "+plugin+" for "+actor.TenantID+" by "+actor.UserID)
	return f.changeErr
}

func (f *fakeActivation) Disable(_ context.Context, actor plugindomain.TenantActor, plugin string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.changes = append(f.changes, "disable "+plugin+" for "+actor.TenantID+" by "+actor.UserID)
	return f.changeErr
}
