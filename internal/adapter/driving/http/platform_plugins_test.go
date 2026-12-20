package httpadapter

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	authdomain "github.com/beewii/rag/internal/core/auth/domain"
	"github.com/beewii/rag/pkg/pluginsdk"
)

var platformAdmin = authdomain.Identity{PrincipalID: "00000000-0000-0000-0000-000000000301", PlatformRole: "admin:platform"}

func newPlatformPluginHandler(auth *fakeAuth, tenancy *fakeTenancy, plugins PluginHost, standalone, platformPlugins bool) http.Handler {
	return NewHandler(Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Readiness: fakeReadiness{}, Auth: auth, Tenancy: tenancy, Platform: fakePlatform{}, Plugins: plugins, PluginActivation: newFakeActivation(plugins), BaseURL: "http://app.localhost:8080", SourceCodeURL: "https://git.example.test/app", SessionTTL: time.Hour, AuthRequestTTL: 10 * time.Minute, AuthHandoffTTL: time.Minute, AuthRateLimitPerClient: 30, AuthRateLimitGlobal: 100, TenantConsoleWrites: true, Standalone: standalone, PlatformPlugins: platformPlugins, Development: true})
}

func platformRequest(method, target string, body io.Reader, fragment bool) *http.Request {
	request := httptest.NewRequest(method, "http://app.localhost:8080"+target, body)
	request.AddCookie(session())
	if fragment {
		request.Header.Set("HX-Request", "true")
	}
	return request
}

func pluginsFixture(port uint32) *fakePluginHost {
	return &fakePluginHost{target: PluginTarget{Port: port, Token: "s3cret"}, plugins: []PluginInfo{
		{Name: "example", Version: "0.1.0", DisplayName: "Example plugin", HasUI: true, Manifest: tenantManifest},
		{Name: "billing", Version: "3.0.0", DisplayName: "Billing", Description: "Invoices the tenants.", HasUI: true, Manifest: pluginsdk.Manifest{
			Scope: pluginsdk.ScopePlatform,
			Routes: []pluginsdk.Route{
				{Prefix: "/", Host: pluginsdk.RouteHostBase, Access: pluginsdk.RouteAccessAdmin, Permission: "invoices.read", FullDocument: true},
				{Prefix: "/pricing", Host: pluginsdk.RouteHostBase, Access: pluginsdk.RouteAccessAnonymous, FullDocument: true},
			},
			Permissions: []pluginsdk.Permission{{Key: "invoices.read", DefaultRoles: []string{pluginsdk.RolePlatformAdmin}}},
			EventTypes:  []string{"member.updated.v1"},
		}},
		{Name: "audit-export", Version: "1.0.0", HasUI: false, Manifest: platformManifest},
	}}
}

// A platform plugin is invisible to every tenant role: absent from the
// tenant console and not found under /plugins/.
func TestPlatformPluginIsInvisibleToTenants(t *testing.T) {
	upstream := newPluginUpstream(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "plugin page") })
	auth, tenancy := ownerFakes()
	handler := newPluginTestHandler(auth, tenancy, pluginsFixture(upstream.port(t)))
	for _, fragment := range []bool{false, true} {
		list := serve(handler, pluginRequest(http.MethodGet, "/admin/plugins", nil, fragment))
		assertDocumentShape(t, list, fragment)
		if body := list.Body.String(); !strings.Contains(body, "Example plugin") || strings.Contains(body, "Billing") || strings.Contains(body, "audit-export") {
			t.Fatalf("fragment=%v: tenant console lists a platform plugin: %s", fragment, body)
		}
		for _, target := range []string{"/plugins/billing/", "/plugins/billing/settings"} {
			if response := serve(handler, pluginRequest(http.MethodGet, target, nil, fragment)); response.Code != http.StatusNotFound {
				t.Fatalf("fragment=%v %s: status %d", fragment, target, response.Code)
			}
		}
	}
	if upstream.count() != 0 {
		t.Fatalf("a refused request reached the plugin %d times", upstream.count())
	}
}

func TestPlatformPluginsConsole(t *testing.T) {
	upstream := newPluginUpstream(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "plugin page") })
	// A signed-in principal without the platform role, such as a tenant
	// owner on the base host.
	auth, tenancy := ownerFakes()
	auth.identity = authdomain.Identity{PrincipalID: "00000000-0000-0000-0000-000000000302", TenantRole: "owner"}
	owner := newPlatformPluginHandler(auth, tenancy, pluginsFixture(upstream.port(t)), true, true)
	for _, fragment := range []bool{false, true} {
		for _, target := range []string{"/platform/plugins", "/platform/plugins/billing/"} {
			response := serve(owner, platformRequest(http.MethodGet, target, nil, fragment))
			if response.Code != http.StatusForbidden {
				t.Fatalf("tenant owner on %s: status %d", target, response.Code)
			}
			assertDocumentShape(t, response, fragment)
		}
	}

	auth.identity = platformAdmin
	admin := newPlatformPluginHandler(auth, tenancy, pluginsFixture(upstream.port(t)), true, true)
	for _, fragment := range []bool{false, true} {
		response := serve(admin, platformRequest(http.MethodGet, "/platform/plugins", nil, fragment))
		if response.Code != http.StatusOK {
			t.Fatalf("platform admin: status %d", response.Code)
		}
		assertDocumentShape(t, response, fragment)
		body := response.Body.String()
		for _, want := range []string{
			"Example plugin", "Tenant plugin", "Billing", "Invoices the tenants.", "Platform plugin", "audit-export", "No pages",
			`href="/platform/plugins/billing/"`, "/pricing &middot; base host &middot; anyone", "invoices.read admin:platform", "member.updated.v1",
		} {
			if !strings.Contains(body, want) {
				t.Errorf("fragment=%v: console lacks %q", fragment, want)
			}
		}
		if strings.Contains(body, `href="/platform/plugins/example/"`) || strings.Contains(body, `href="/plugins/`) {
			t.Fatalf("fragment=%v: a tenant plugin opens from the platform console", fragment)
		}
		if overview := serve(admin, platformRequest(http.MethodGet, "/platform", nil, fragment)); !strings.Contains(overview.Body.String(), `href="/platform/plugins"`) {
			t.Fatalf("fragment=%v: the platform overview does not link the plugins", fragment)
		}
	}
	// A tenant plugin, and a platform plugin without pages, are not found.
	for _, target := range []string{"/platform/plugins/example/", "/platform/plugins/audit-export/", "/platform/plugins/missing/"} {
		if response := serve(admin, platformRequest(http.MethodGet, target, nil, false)); response.Code != http.StatusNotFound {
			t.Fatalf("%s: status %d", target, response.Code)
		}
	}
	if upstream.count() != 0 {
		t.Fatalf("a refused request reached the plugin %d times", upstream.count())
	}
}

func TestPlatformPluginProxyStatesThePlatformAdministrator(t *testing.T) {
	upstream := newPluginUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Set-Cookie", "plugin=1")
		w.Header().Set("X-Plugin-Principal-Id", "echo")
		if r.Method == http.MethodPost {
			http.Redirect(w, r, "/done", http.StatusSeeOther)
			return
		}
		_, _ = io.WriteString(w, "plugin page")
	})
	auth, tenancy := ownerFakes()
	auth.identity = platformAdmin
	handler := newPlatformPluginHandler(auth, tenancy, pluginsFixture(upstream.port(t)), true, true)
	request := platformRequest(http.MethodPost, "/platform/plugins/billing/invoices/a%3Fb?x=1", strings.NewReader("amount=1"), false)
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("X-Plugin-Tenant-Id", "forged")
	request.Header.Set("X-Plugin-Platform-Role", "forged")
	request.Header.Set("Authorization", "Bearer client")
	response := serve(handler, request)
	if response.Code != http.StatusSeeOther || response.Header().Get("Location") != "/platform/plugins/billing/done" || response.Header().Get("Set-Cookie") != "" || response.Header().Get("X-Plugin-Principal-Id") != "" {
		t.Fatalf("response: %d %v", response.Code, response.Header())
	}
	received := upstream.requests[0]
	for header, want := range map[string]string{
		"X-Plugin-Principal-Id":  platformAdmin.PrincipalID,
		"X-Plugin-Platform-Role": "admin:platform",
		"X-Plugin-Base-Path":     "/platform/plugins/billing/",
		"X-Plugin-Theme":         "system",
		"X-Plugin-Origin":        "http://app.localhost:8080",
		"X-Plugin-Base-Origin":   "http://app.localhost:8080",
		"X-Plugin-Token":         "s3cret",
		"X-Plugin-Tenant-Id":     "",
		"X-Plugin-User-Id":       "",
		"Cookie":                 "",
		"Authorization":          "",
	} {
		if got := received.Header.Get(header); got != want {
			t.Errorf("%s = %q, want %q", header, got, want)
		}
	}
	if received.URL.EscapedPath() != "/invoices/a%3Fb" || received.URL.RawQuery != "x=1" || upstream.bodies[0] != "amount=1" {
		t.Fatalf("forwarded %s?%s %q", received.URL.EscapedPath(), received.URL.RawQuery, upstream.bodies[0])
	}
}

// In managed mode the control plane runs the platform: the plugin console is
// not mounted, even when administration is partly local.
func TestPlatformPluginsConsoleIsStandaloneOnly(t *testing.T) {
	auth, tenancy := defaultFakes()
	auth.identity = platformAdmin
	for name, handler := range map[string]http.Handler{
		"managed":                   newPlatformPluginHandler(auth, tenancy, pluginsFixture(1), false, false),
		"managed, local resources":  newPlatformPluginHandler(auth, tenancy, pluginsFixture(1), true, false),
		"standalone flag, no local": newPlatformPluginHandler(auth, tenancy, pluginsFixture(1), false, true),
	} {
		for _, target := range []string{"/platform/plugins", "/platform/plugins/billing/"} {
			if response := serve(handler, platformRequest(http.MethodGet, target, nil, false)); response.Code != http.StatusNotFound {
				t.Fatalf("%s %s: status %d", name, target, response.Code)
			}
		}
	}
	// Tenant hosts never mount it.
	standalone := newPlatformPluginHandler(auth, tenancy, pluginsFixture(1), true, true)
	if response := serve(standalone, pluginRequest(http.MethodGet, "/platform/plugins", nil, false)); response.Code != http.StatusNotFound {
		t.Fatalf("tenant host: status %d", response.Code)
	}
	if overview := serve(newPlatformPluginHandler(auth, tenancy, pluginsFixture(1), true, false), platformRequest(http.MethodGet, "/platform", nil, false)); overview.Code != http.StatusOK || strings.Contains(overview.Body.String(), `href="/platform/plugins"`) {
		t.Fatalf("overview without the console: %d", overview.Code)
	}
	// Without a plugin manager the console still lists nothing.
	if response := serve(newPlatformPluginHandler(auth, tenancy, nil, true, true), platformRequest(http.MethodGet, "/platform/plugins", nil, false)); response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "No plugin is installed") {
		t.Fatalf("console without plugins: %d", response.Code)
	}
}

func TestPluginRequestPathSkipsTheMount(t *testing.T) {
	for _, test := range []struct {
		raw              string
		segments         int
		decoded, escaped string
	}{
		{"/plugins/example", 2, "/", ""},
		{"/plugins/example/", 2, "/", "/"},
		{"/plugins/exa%6Dple/a%2Fb", 2, "/a/b", "/a%2Fb"},
		{"/platform/plugins/billing", 3, "/", ""},
		{"/platform/plugins/billing/x/y", 3, "/x/y", "/x/y"},
		{"/platform/plugins/bil%6Cing/a%2Fb", 3, "/a/b", "/a%2Fb"},
	} {
		request := httptest.NewRequest(http.MethodGet, "http://app.localhost"+test.raw, nil)
		decoded, escaped, err := pluginRequestPath(request.URL, test.segments)
		if err != nil || decoded != test.decoded || escaped != test.escaped {
			t.Errorf("%s: %q %q %v, want %q %q", test.raw, decoded, escaped, err, test.decoded, test.escaped)
		}
	}
}

func TestPlatformPluginProxyKeepsTheGlobalProtections(t *testing.T) {
	upstream := newPluginUpstream(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "plugin page") })
	auth, tenancy := defaultFakes()
	auth.identity = platformAdmin
	plugins := pluginsFixture(upstream.port(t))
	handler := newPlatformPluginHandler(auth, tenancy, plugins, true, true)
	crossSite := platformRequest(http.MethodPost, "/platform/plugins/billing/", strings.NewReader("a=1"), false)
	crossSite.Header.Set("Sec-Fetch-Site", "cross-site")
	if response := serve(handler, crossSite); response.Code != http.StatusForbidden {
		t.Fatalf("cross-site POST: status %d", response.Code)
	}
	resolved := plugins.resolved
	oversized := platformRequest(http.MethodPost, "/platform/plugins/billing/", strings.NewReader(strings.Repeat("a", maxRequestBody+1)), false)
	if response := serve(handler, oversized); response.Code != http.StatusRequestEntityTooLarge || plugins.resolved != resolved {
		t.Fatalf("oversized body: status %d, resolved %d times", response.Code, plugins.resolved-resolved)
	}
	page := serve(handler, platformRequest(http.MethodGet, "/platform/plugins/billing/", nil, false))
	if page.Code != http.StatusOK || page.Header().Get("Content-Security-Policy") == "" || page.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("page: %d %v", page.Code, page.Header())
	}
	if upstream.count() != 1 {
		t.Fatalf("upstream requests = %d, want the page only", upstream.count())
	}
}
