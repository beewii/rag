package httpadapter

import (
	"compress/gzip"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"

	"golang.org/x/text/language"

	authdomain "github.com/beewii/rag/internal/core/auth/domain"
	tenantdomain "github.com/beewii/rag/internal/core/tenancy/domain"
	"github.com/beewii/rag/pkg/pluginsdk"
)

const (
	tenantHostRoute = pluginsdk.RouteHostTenant
	baseHostRoute   = pluginsdk.RouteHostBase
)

// reportsPlugin is a tenant plugin with a console, framed member pages and a
// whole-document member page.
func reportsPlugin() PluginInfo {
	return PluginInfo{Name: "reports", DisplayName: "Reports", HasUI: true, Manifest: pluginsdk.Manifest{
		Scope: pluginsdk.ScopeTenant,
		Routes: []pluginsdk.Route{
			{Prefix: "/", Host: tenantHostRoute, Access: pluginsdk.RouteAccessAdmin, Permission: "manage"},
			{Prefix: "/view", Host: tenantHostRoute, Access: pluginsdk.RouteAccessMember, Permission: "view"},
			{Prefix: "/view/export", Host: tenantHostRoute, Access: pluginsdk.RouteAccessMember, Permission: "export", FullDocument: true},
			{Prefix: "/view/settings", Host: tenantHostRoute, Access: pluginsdk.RouteAccessAdmin, Permission: "manage"},
		},
		Permissions: []pluginsdk.Permission{{Key: "manage"}, {Key: "view"}, {Key: "export"}},
		Navigation: []pluginsdk.NavigationEntry{
			{Label: map[string]string{"en": "Reports", "fr": "Rapports"}, Path: "/view"},
			{Label: map[string]string{"en": "Exports"}, Path: "/view/export", Permission: "export"},
			{Label: map[string]string{"en": "Report settings", "pt": "Ajustes"}, Path: "/"},
		},
	}}
}

// portalPlugin is a platform plugin with a console and principal pages.
func portalPlugin() PluginInfo {
	return PluginInfo{Name: "portal", DisplayName: "Portal", HasUI: true, Manifest: pluginsdk.Manifest{
		Scope: pluginsdk.ScopePlatform,
		Routes: []pluginsdk.Route{
			{Prefix: "/", Host: baseHostRoute, Access: pluginsdk.RouteAccessAdmin, Permission: "operate"},
			{Prefix: "/account", Host: baseHostRoute, Access: pluginsdk.RouteAccessPrincipal},
		},
		Permissions: []pluginsdk.Permission{{Key: "operate"}},
		Navigation: []pluginsdk.NavigationEntry{
			{Label: map[string]string{"en": "Operations"}, Path: "/"},
			{Label: map[string]string{"en": "My account"}, Path: "/account"},
		},
	}}
}

func frameUpstream(t *testing.T) *pluginUpstream {
	return newPluginUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, `<section id="plugin-content">content of `+r.URL.Path+`</section>`)
	})
}

func boosted(request *http.Request) *http.Request {
	request.Header.Set("HX-Request", "true")
	request.Header.Set("HX-Boosted", "true")
	return request
}

func TestPluginGrantsDecideEverySignedInRoute(t *testing.T) {
	upstream := frameUpstream(t)
	auth, tenancy := ownerFakes()
	host := &fakePluginHost{target: PluginTarget{Port: upstream.port(t), Token: "s3cret"}, plugins: []PluginInfo{reportsPlugin()}, grants: map[string]map[string][]string{
		"tenant:owner":        {"reports": {"manage", "retired"}, "other": {"view"}},
		"organization:member": {"reports": {"view"}},
	}}
	handler := newPluginTestHandler(auth, tenancy, host)

	// A console route granted to the tenant owner, with the tenant role only.
	// The proxy reads the grants first, the shell after it.
	request := pluginRequest(http.MethodGet, "/plugins/reports/", nil, false)
	request.Header.Set(pluginsdk.HeaderPermissions, "export")
	if response := serve(handler, request); response.Code != http.StatusOK {
		t.Fatalf("console: %d %s", response.Code, response.Body)
	}
	got := upstream.requests[0]
	// The stored key the live plugin no longer declares, and the grant of
	// another plugin, never reach the header; a forged one is replaced.
	if got.Header.Get(pluginsdk.HeaderPermissions) != "manage" || !slices.Equal(host.grantRoles[0], []string{"tenant:owner"}) {
		t.Fatalf("console permissions = %q, roles %v", got.Header.Get(pluginsdk.HeaderPermissions), host.grantRoles)
	}

	// A member route under the organization, with both roles.
	host.grantRoles = nil
	if response := serve(handler, pluginRequest(http.MethodGet, "/o/main/plugins/reports/view/q3", nil, false)); response.Code != http.StatusOK {
		t.Fatalf("member page: %d %s", response.Code, response.Body)
	}
	got = upstream.requests[1]
	if got.URL.Path != "/view/q3" || got.Header.Get(pluginsdk.HeaderPermissions) != "manage,view" || !slices.Equal(host.grantRoles[0], []string{"tenant:owner", "organization:member"}) {
		t.Fatalf("member page: %s permissions=%q roles=%v", got.URL.Path, got.Header.Get(pluginsdk.HeaderPermissions), host.grantRoles)
	}
	for header, want := range map[string]string{pluginsdk.HeaderTenantID: httpTenantID, pluginsdk.HeaderUserID: httpUserID, pluginsdk.HeaderOrganizationID: tenancy.resolveOrganization.ID, pluginsdk.HeaderBasePath: "/o/main/plugins/reports/"} {
		if got.Header.Get(header) != want {
			t.Errorf("member page %s = %q, want %q", header, got.Header.Get(header), want)
		}
	}

	before := upstream.count()
	for name, test := range map[string]struct {
		path string
		code int
	}{
		// The most specific route decides: a deeper route of another access
		// or permission is never reached through a looser parent.
		"ungranted deeper route":     {"/o/main/plugins/reports/view/export/csv", http.StatusForbidden},
		"admin route under member":   {"/o/main/plugins/reports/view/settings", http.StatusNotFound},
		"member route under console": {"/plugins/reports/view", http.StatusNotFound},
		"console under organization": {"/o/main/plugins/reports/", http.StatusNotFound},
		"escaped slash":              {"/o/main/plugins/reports/view%2Fexport", http.StatusNotFound},
		"another organization":       {"/o/other/plugins/reports/view", http.StatusNotFound},
		"unknown plugin":             {"/o/main/plugins/missing/view", http.StatusNotFound},
	} {
		for _, fragment := range []bool{false, true} {
			response := serve(handler, pluginRequest(http.MethodGet, test.path, nil, fragment))
			if response.Code != test.code {
				t.Errorf("%s fragment=%v: status %d, want %d", name, fragment, response.Code, test.code)
			}
			assertDocumentShape(t, response, fragment)
		}
	}
	if upstream.count() != before {
		t.Fatalf("a refused request reached the plugin %d times", upstream.count()-before)
	}

	// A grant the live process no longer declares opens nothing, and a
	// grant change counts on the next request.
	host.grants["organization:member"]["reports"] = []string{"retired"}
	delete(host.grants, "tenant:owner")
	for _, path := range []string{"/plugins/reports/", "/o/main/plugins/reports/view"} {
		if response := serve(handler, pluginRequest(http.MethodGet, path, nil, false)); response.Code != http.StatusForbidden {
			t.Fatalf("%s without a grant: %d", path, response.Code)
		}
	}
	// A failed read of the grants refuses.
	host.grantsErr = errors.New("database down")
	if response := serve(handler, pluginRequest(http.MethodGet, "/plugins/reports/", nil, false)); response.Code != http.StatusServiceUnavailable {
		t.Fatalf("grants unavailable: %d", response.Code)
	}
	if upstream.count() != before {
		t.Fatal("a refused request reached the plugin")
	}

	// A member without a membership is refused by the organization lookup.
	auth, tenancy = defaultFakes()
	tenancy.resolveOrganization.Slug = "elsewhere"
	if response := serve(newPluginTestHandler(auth, tenancy, host), pluginRequest(http.MethodGet, "/o/main/plugins/reports/view", nil, false)); response.Code != http.StatusNotFound {
		t.Fatalf("non-member: %d", response.Code)
	}
}

func TestFramedPluginPagesRenderInTheirShell(t *testing.T) {
	upstream := frameUpstream(t)
	auth, tenancy := ownerFakes()
	// The console keeps the navigation of the organization the owner works in.
	tenancy.organizations = []tenantdomain.Organization{tenancy.resolveOrganization}
	host := &fakePluginHost{target: PluginTarget{Port: upstream.port(t), Token: "s3cret"}, plugins: []PluginInfo{reportsPlugin(), portalPlugin()}}
	handler := newPluginTestHandler(auth, tenancy, host)
	for _, test := range []struct{ path, content, crumb string }{
		{"/plugins/reports/", "content of /", `href="/admin/plugins"`},
		{"/o/main/plugins/reports/view", "content of /view", `href="/o/main/"`},
	} {
		for _, fragment := range []bool{false, true} {
			request := pluginRequest(http.MethodGet, test.path, nil, false)
			if fragment {
				boosted(request)
			}
			response := serve(handler, request)
			assertDocumentShape(t, response, fragment)
			body := response.Body.String()
			for _, want := range []string{`<section id="plugin-content">` + test.content + `</section>`, "<title>Reports</title>", `id="main-content"`, test.crumb, `href="/o/main/plugins/reports/view"`, `href="/plugins/reports/"`, `href="/o/main/plugins/reports/view/export"`} {
				if !strings.Contains(body, want) {
					t.Errorf("%s fragment=%v lacks %q", test.path, fragment, want)
				}
			}
			if response.Code != http.StatusOK || response.Header().Get("Cache-Control") != "no-store" || !slices.Contains(response.Header().Values("Vary"), "HX-Request") || len(response.Header().Values("Content-Security-Policy")) != 1 {
				t.Fatalf("%s fragment=%v: %d %v", test.path, fragment, response.Code, response.Header())
			}
			if !fragment && !strings.Contains(body, `hx-boost="true"`) {
				t.Errorf("%s: a page without redirect origins stays boosted", test.path)
			}
			// A link to a whole document of its own is never boosted; a link
			// to a framed page is.
			if link := regexp.MustCompile(`<a [^>]*href="/o/main/plugins/reports/view/export"[^>]*>`).FindString(body); !strings.Contains(link, `hx-boost="false"`) {
				t.Errorf("%s fragment=%v: link to a FullDocument page = %s", test.path, fragment, link)
			}
			if link := regexp.MustCompile(`<a [^>]*href="/o/main/plugins/reports/view"[^>]*>`).FindString(body); strings.Contains(link, `hx-boost="false"`) {
				t.Errorf("%s fragment=%v: link to a framed page = %s", test.path, fragment, link)
			}
		}
	}
	// The plugin's own HTMX request gets its content as is, and the HTMX
	// headers reach the plugin.
	request := pluginRequest(http.MethodGet, "/o/main/plugins/reports/view/table", nil, true)
	request.Header.Set("HX-Target", "#table")
	if response := serve(handler, request); response.Body.String() != `<section id="plugin-content">content of /view/table</section>` {
		t.Fatalf("plugin HTMX request = %q", response.Body)
	}
	if got := upstream.requests[len(upstream.requests)-1]; got.Header.Get("HX-Target") != "#table" {
		t.Fatalf("HX-Target = %q", got.Header.Get("HX-Target"))
	}
}

func TestPluginNavigationFollowsTheGrants(t *testing.T) {
	upstream := frameUpstream(t)
	auth, tenancy := defaultFakes()
	host := &fakePluginHost{target: PluginTarget{Port: upstream.port(t), Token: "s3cret"}, plugins: []PluginInfo{reportsPlugin()}, grants: map[string]map[string][]string{
		"organization:member": {"reports": {"view"}},
	}}
	handler := newPluginTestHandler(auth, tenancy, host)
	request := pluginRequest(http.MethodGet, "/o/main/plugins/reports/view", nil, false)
	request.AddCookie(&http.Cookie{Name: developmentLocaleCookieName, Value: "fr"})
	body := serve(handler, request).Body.String()
	// The entry of a granted route, in the page language, is current; an
	// entry whose own permission is not granted, and the console of a member,
	// are hidden.
	if !strings.Contains(body, "Rapports") || strings.Contains(body, "Exports") || strings.Contains(body, "/plugins/reports/\"") {
		t.Fatalf("member navigation: %s", body)
	}
	if link := regexp.MustCompile(`<a [^>]*href="/o/main/plugins/reports/view"[^>]*>`).FindString(body); !strings.Contains(link, `aria-current="page"`) {
		t.Fatalf("the open entry is not current: %s", link)
	}
	// A hidden link opens nothing: the route is checked again.
	if response := serve(handler, pluginRequest(http.MethodGet, "/o/main/plugins/reports/view/export", nil, false)); response.Code != http.StatusForbidden {
		t.Fatalf("hidden export: %d", response.Code)
	}
	if got := pluginLabel(localeContext(t, language.MustParse("pt-BR")), map[string]string{"en": "Settings", "pt": "Ajustes"}); got != "Ajustes" {
		t.Fatalf("base language label = %q", got)
	}
	if got := pluginLabel(localeContext(t, language.Spanish), map[string]string{"en": "Settings", "pt": "Ajustes"}); got != "Settings" {
		t.Fatalf("English fallback = %q", got)
	}
}

func TestPrincipalAndPlatformPluginPages(t *testing.T) {
	upstream := frameUpstream(t)
	auth, tenancy := ownerFakes()
	// A platform administrator whose session also selected a tenant.
	auth.identity = authdomain.Identity{ID: httpUserID, TenantID: httpTenantID, TenantRole: "owner", PrincipalID: platformAdmin.PrincipalID, PlatformRole: "admin:platform"}
	host := &fakePluginHost{target: PluginTarget{Port: upstream.port(t), Token: "s3cret"}, plugins: []PluginInfo{reportsPlugin(), portalPlugin()}}
	handler := newPlatformPluginHandler(auth, tenancy, host, true, true)

	for _, fragment := range []bool{false, true} {
		request := platformRequest(http.MethodGet, "/me/plugins/portal/account/keys", nil, false)
		if fragment {
			boosted(request)
		}
		response := serve(handler, request)
		assertDocumentShape(t, response, fragment)
		body := response.Body.String()
		if response.Code != http.StatusOK || !strings.Contains(body, "content of /account/keys") || !strings.Contains(body, `href="/tenants"`) || !strings.Contains(body, `href="/me/plugins/portal/account"`) || strings.Contains(body, `href="/platform/plugins/portal/"`) {
			t.Fatalf("principal page fragment=%v: %d %s", fragment, response.Code, body)
		}
		got := upstream.requests[len(upstream.requests)-1]
		// Only the principal is stated, whatever the session selected.
		for _, header := range []string{pluginsdk.HeaderTenantID, pluginsdk.HeaderUserID, pluginsdk.HeaderOrganizationID, pluginsdk.HeaderPlatformRole} {
			if got.Header.Get(header) != "" {
				t.Fatalf("principal page leaks %s = %q", header, got.Header.Get(header))
			}
		}
		if got.Header.Get(pluginsdk.HeaderPrincipalID) != platformAdmin.PrincipalID || got.Header.Get(pluginsdk.HeaderPermissions) != "operate" || got.Header.Get(pluginsdk.HeaderBasePath) != "/me/plugins/portal/" {
			t.Fatalf("principal headers = %v", got.Header)
		}

		request = platformRequest(http.MethodGet, "/platform/plugins/portal/", nil, false)
		if fragment {
			boosted(request)
		}
		response = serve(handler, request)
		assertDocumentShape(t, response, fragment)
		if body := response.Body.String(); response.Code != http.StatusOK || !strings.Contains(body, "content of /") || !strings.Contains(body, `href="/platform"`) || !strings.Contains(body, `href="/platform/plugins/portal/"`) {
			t.Fatalf("platform page fragment=%v: %d %s", fragment, response.Code, body)
		}
	}
	before := upstream.count()
	for _, test := range []struct {
		host, path string
	}{
		{"app.localhost:8080", "/me/plugins/portal/"},      // an administration route
		{"app.localhost:8080", "/me/plugins/reports/view"}, // a tenant plugin
		{"app.localhost:8080", "/platform/plugins/portal/account"},
		{"demo.localhost", "/me/plugins/portal/account"}, // not on a tenant host
	} {
		request := httptest.NewRequest(http.MethodGet, "http://"+test.host+test.path, nil)
		request.AddCookie(session())
		if response := serve(handler, request); response.Code != http.StatusNotFound {
			t.Errorf("%s%s: %d", test.host, test.path, response.Code)
		}
	}
	if upstream.count() != before {
		t.Fatal("a refused request reached the plugin")
	}

	// The pages of the base host list the granted entries of platform
	// plugins: /platform the administration ones, /tenants the principal
	// ones, so a plugin without a console is reached too.
	for _, test := range []struct{ path, want, absent string }{
		{"/platform", `href="/platform/plugins/portal/"`, `href="/me/plugins/portal/account"`},
		{"/tenants", `href="/me/plugins/portal/account"`, `href="/platform/plugins/portal/"`},
	} {
		for _, fragment := range []bool{false, true} {
			request := platformRequest(http.MethodGet, test.path, nil, false)
			if fragment {
				boosted(request)
			}
			response := serve(handler, request)
			assertDocumentShape(t, response, fragment)
			if body := response.Body.String(); response.Code != http.StatusOK || !strings.Contains(body, test.want) || strings.Contains(body, test.absent) {
				t.Fatalf("%s fragment=%v: %d %s", test.path, fragment, response.Code, body)
			}
		}
	}

	// A principal without the platform role reaches a principal route that
	// names no permission, with no permission stated.
	auth.identity = authdomain.Identity{PrincipalID: "00000000-0000-0000-0000-000000000399"}
	host.grantRoles = nil
	response := serve(handler, platformRequest(http.MethodGet, "/me/plugins/portal/account", nil, false))
	if got := upstream.requests[len(upstream.requests)-1]; response.Code != http.StatusOK || got.Header.Get(pluginsdk.HeaderPermissions) != "" || len(host.grantRoles[0]) != 0 {
		t.Fatalf("principal without a role: %d %q", response.Code, got.Header.Get(pluginsdk.HeaderPermissions))
	}
	if strings.Contains(response.Body.String(), "Operations") {
		t.Fatal("the console entry is listed for a principal without the grant")
	}
	if body := serve(handler, platformRequest(http.MethodGet, "/tenants", nil, false)).Body.String(); !strings.Contains(body, `href="/me/plugins/portal/account"`) || strings.Contains(body, "Operations") {
		t.Fatalf("tenant picker of a principal without the grant: %s", body)
	}
	// Signed out, the principal mount follows sign-in.
	anonymous := httptest.NewRequest(http.MethodGet, "http://app.localhost:8080/me/plugins/portal/account", nil)
	if response := serve(handler, anonymous); response.Code != http.StatusSeeOther {
		t.Fatalf("signed out: %d", response.Code)
	}
}

func TestFramedPluginContentLimitsAndPassThrough(t *testing.T) {
	var respond func(http.ResponseWriter)
	upstream := newPluginUpstream(t, func(w http.ResponseWriter, _ *http.Request) { respond(w) })
	auth, tenancy := ownerFakes()
	handler := newPluginTestHandler(auth, tenancy, &fakePluginHost{target: PluginTarget{Port: upstream.port(t), Token: "s3cret"}, plugins: []PluginInfo{reportsPlugin()}})
	get := func(path string) *httptest.ResponseRecorder {
		return serve(handler, pluginRequest(http.MethodGet, path, nil, false))
	}
	html := func(body string) func(http.ResponseWriter) {
		return func(w http.ResponseWriter) {
			w.Header().Set("Content-Type", "text/html")
			_, _ = io.WriteString(w, body)
		}
	}

	respond = html(strings.Repeat("a", maxPluginFrame))
	if response := get("/o/main/plugins/reports/view"); response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "<!doctype html>") || response.Body.Len() <= maxPluginFrame {
		t.Fatalf("4 MiB: %d, %d bytes", response.Code, response.Body.Len())
	}
	respond = html(strings.Repeat("a", maxPluginFrame+1))
	if response := get("/o/main/plugins/reports/view"); response.Code != http.StatusBadGateway {
		t.Fatalf("above 4 MiB: %d", response.Code)
	}
	respond = func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "text/html; charset=iso-8859-1")
		_, _ = io.WriteString(w, "caf\xe9")
	}
	if response := get("/o/main/plugins/reports/view"); response.Code != http.StatusBadGateway {
		t.Fatalf("another charset: %d", response.Code)
	}
	// A whole-document route, a download and a redirect pass as the plugin
	// answers them.
	respond = html("<!doctype html><p>own document</p>")
	if response := get("/o/main/plugins/reports/view/export"); response.Body.String() != "<!doctype html><p>own document</p>" {
		t.Fatalf("FullDocument = %q", response.Body)
	}
	respond = func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "text/csv")
		_, _ = io.WriteString(w, "a,b\n")
	}
	if response := get("/o/main/plugins/reports/view"); response.Body.String() != "a,b\n" || response.Header().Get("Content-Type") != "text/csv" {
		t.Fatalf("download = %q %v", response.Body, response.Header())
	}
	respond = func(w http.ResponseWriter) {
		w.Header().Set("Location", "/view/done")
		w.WriteHeader(http.StatusSeeOther)
	}
	if response := get("/o/main/plugins/reports/view"); response.Code != http.StatusSeeOther || response.Header().Get("Location") != "/o/main/plugins/reports/view/done" || response.Body.Len() != 0 {
		t.Fatalf("redirect = %d %v %q", response.Code, response.Header(), response.Body)
	}
	// A partial answer, an HTML attachment, an empty page and a 205 pass as
	// the plugin answers them; content that is not UTF-8 is refused.
	respond = func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "text/html")
		w.Header().Set("Content-Range", "bytes 0-3/10")
		w.WriteHeader(http.StatusPartialContent)
		_, _ = io.WriteString(w, "<p>p")
	}
	ranged := pluginRequest(http.MethodGet, "/o/main/plugins/reports/view", nil, false)
	ranged.Header.Set("Range", "bytes=0-3")
	ranged.Header.Set("If-Range", `"v1"`)
	if response := serve(handler, ranged); response.Code != http.StatusPartialContent || response.Body.String() != "<p>p" || response.Header().Get("Content-Range") != "bytes 0-3/10" {
		t.Fatalf("partial answer = %d %v %q", response.Code, response.Header(), response.Body)
	}
	if got := upstream.requests[len(upstream.requests)-1]; got.Header.Get("Range") != "" || got.Header.Get("If-Range") != "" {
		t.Fatalf("a framed request forwards Range %q If-Range %q", got.Header.Get("Range"), got.Header.Get("If-Range"))
	}
	report := "<html><body>" + strings.Repeat("r", maxPluginFrame) + "</body></html>"
	respond = func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="report.html"`)
		_, _ = io.WriteString(w, report)
	}
	if response := get("/o/main/plugins/reports/view"); response.Code != http.StatusOK || response.Body.String() != report {
		t.Fatalf("HTML attachment = %d, %d bytes", response.Code, response.Body.Len())
	}
	respond = html("")
	if response := get("/o/main/plugins/reports/view"); response.Code != http.StatusOK || response.Body.Len() != 0 {
		t.Fatalf("empty page = %d %q", response.Code, response.Body)
	}
	respond = func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusResetContent)
	}
	if response := get("/o/main/plugins/reports/view"); response.Code != http.StatusResetContent || response.Body.Len() != 0 {
		t.Fatalf("205 = %d %q", response.Code, response.Body)
	}
	respond = html("caf\xe9")
	if response := get("/o/main/plugins/reports/view"); response.Code != http.StatusBadGateway {
		t.Fatalf("invalid UTF-8: %d", response.Code)
	}
	// An error page of the plugin keeps its status in the shell.
	respond = func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = io.WriteString(w, "<p>invalid</p>")
	}
	if response := get("/o/main/plugins/reports/view"); response.Code != http.StatusUnprocessableEntity || !strings.Contains(response.Body.String(), `id="main-content"`) {
		t.Fatalf("error page = %d", response.Code)
	}
	// A framed page is read decoded: the client's encodings never reach the
	// plugin, and a page the plugin compresses for the host is framed whole.
	respond = func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "text/html")
		w.Header().Set("Content-Encoding", "gzip")
		writer := gzip.NewWriter(w)
		_, _ = io.WriteString(writer, "<p>compressed</p>")
		_ = writer.Close()
	}
	request := pluginRequest(http.MethodGet, "/o/main/plugins/reports/view", nil, false)
	request.Header.Set("Accept-Encoding", "br")
	if response := serve(handler, request); !strings.Contains(response.Body.String(), "<p>compressed</p>") || response.Header().Get("Content-Encoding") != "" {
		t.Fatalf("compressed page = %v %q", response.Header(), response.Body)
	}
	if got := upstream.requests[len(upstream.requests)-1]; strings.Contains(got.Header.Get("Accept-Encoding"), "br") {
		t.Fatalf("Accept-Encoding = %q", got.Header.Get("Accept-Encoding"))
	}
}

func TestPluginRedirectOrigins(t *testing.T) {
	var respond func(http.ResponseWriter)
	upstream := newPluginUpstream(t, func(w http.ResponseWriter, _ *http.Request) { respond(w) })
	auth, tenancy := ownerFakes()
	paying := reportsPlugin()
	paying.Manifest.RedirectOrigins = []string{"https://pay.example.com", "https://checkout.example.com:8443"}
	handler := newPluginTestHandler(auth, tenancy, &fakePluginHost{target: PluginTarget{Port: upstream.port(t), Token: "s3cret"}, plugins: []PluginInfo{paying}})
	redirect := func(header, target string) func(http.ResponseWriter) {
		return func(w http.ResponseWriter) {
			w.Header().Set(header, target)
			if header == "Location" {
				w.WriteHeader(http.StatusSeeOther)
			}
		}
	}
	get := func() *httptest.ResponseRecorder {
		return serve(handler, pluginRequest(http.MethodPost, "/o/main/plugins/reports/view", nil, false))
	}
	for _, target := range []string{"https://pay.example.com/session/42?code=x", "https://pay.example.com:443/", "https://pay.example.com:0443/", "https://checkout.example.com:8443/c"} {
		respond = redirect("Location", target)
		if response := get(); response.Code != http.StatusSeeOther || response.Header().Get("Location") != target {
			t.Errorf("declared %s: %d %q", target, response.Code, response.Header().Get("Location"))
		}
		respond = redirect("HX-Redirect", target)
		if response := get(); response.Header().Get("HX-Redirect") != target {
			t.Errorf("declared HX-Redirect %s: %q", target, response.Header().Get("HX-Redirect"))
		}
	}
	for _, target := range []string{"http://pay.example.com/", "https://evil.example.com/", "https://pay.example.com.evil.test/", "https://checkout.example.com/", "https://pay.example.com:8443/", "https://u@pay.example.com/", "//pay.example.com/", "https://1.2.3.4/"} {
		respond = redirect("Location", target)
		if response := get(); response.Code != http.StatusBadGateway {
			t.Errorf("undeclared Location %s: %d", target, response.Code)
		}
		respond = redirect("HX-Redirect", target)
		if response := get(); response.Header().Get("HX-Redirect") != "" && !strings.HasPrefix(response.Header().Get("HX-Redirect"), "/o/main/plugins/reports/") {
			t.Errorf("undeclared HX-Redirect %s: %q", target, response.Header().Get("HX-Redirect"))
		}
	}
	// Other HTMX navigation stays under the mount, declared origin or not.
	for _, header := range []string{"HX-Location", "HX-Push-Url", "HX-Replace-Url"} {
		respond = redirect(header, "https://pay.example.com/x")
		if response := get(); response.Header().Get(header) != "" {
			t.Errorf("%s to a declared origin = %q", header, response.Header().Get(header))
		}
	}
}

func TestRedirectOriginsExtendFormActionOnTheirFramedPagesOnly(t *testing.T) {
	upstream := frameUpstream(t)
	auth, tenancy := ownerFakes()
	paying := reportsPlugin()
	paying.Manifest.RedirectOrigins = []string{"https://pay.example.com"}
	other := reportsPlugin()
	other.Name = "other"
	handler := newPluginTestHandler(auth, tenancy, &fakePluginHost{target: PluginTarget{Port: upstream.port(t), Token: "s3cret"}, plugins: []PluginInfo{paying, other}})

	response := serve(handler, pluginRequest(http.MethodGet, "/o/main/plugins/reports/view", nil, false))
	policies := response.Header().Values("Content-Security-Policy")
	if len(policies) != 1 || !strings.Contains(policies[0], "form-action 'self' http://app.localhost:8080 https://pay.example.com;") || !strings.Contains(policies[0], "frame-ancestors 'none'") {
		t.Fatalf("framed page policy = %v", policies)
	}
	if !strings.Contains(response.Body.String(), `hx-boost="false"`) || strings.Contains(response.Body.String(), `<body class="min-h-screen style-nova" hx-boost="true"`) {
		t.Fatal("a page with redirect origins is boosted")
	}
	// A boosted navigation loads it whole, so its policy applies.
	before := upstream.count()
	navigation := serve(handler, boosted(pluginRequest(http.MethodGet, "/o/main/plugins/reports/view", nil, false)))
	if navigation.Header().Get("HX-Redirect") != "/o/main/plugins/reports/view" || navigation.Body.Len() != 0 || upstream.count() != before {
		t.Fatalf("boosted navigation = %d %v", navigation.Code, navigation.Header())
	}
	restore := pluginRequest(http.MethodGet, "/o/main/plugins/reports/view", nil, true)
	restore.Header.Set("HX-History-Restore-Request", "true")
	// A history restore happens in the document that pushed the entry,
	// which carries the policy, and htmx swaps its body: it gets the shell
	// fragment.
	if response := serve(handler, restore); response.Code != http.StatusOK || response.Header().Get("HX-Redirect") != "" || !strings.Contains(response.Body.String(), "content of /view") || strings.Contains(response.Body.String(), "<html") || upstream.count() != before+1 {
		t.Fatalf("history restore = %d %v %q", response.Code, response.Header(), response.Body)
	}
	for _, path := range []string{"/o/main/plugins/reports/view/export", "/o/main/plugins/other/view", "/o/main/plugins/reports/missing-org", "/admin/plugins"} {
		response := serve(handler, pluginRequest(http.MethodGet, path, nil, false))
		if policies := response.Header().Values("Content-Security-Policy"); len(policies) != 1 || strings.Contains(policies[0], "pay.example.com") || !strings.Contains(policies[0], "frame-ancestors 'none'") {
			t.Errorf("%s policy = %v", path, policies)
		}
	}
}
