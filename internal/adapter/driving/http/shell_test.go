package httpadapter

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	tenantdomain "github.com/beewii/rag/internal/core/tenancy/domain"
)

var navigationLink = regexp.MustCompile(`data-sidebar="menu-button"[^>]*href="([^"]+)"|href="([^"]+)"[^>]*data-sidebar="menu-button"`)

// navigationHrefs lists the destinations of the side navigation, in order.
func navigationHrefs(body string) []string {
	var hrefs []string
	for _, match := range navigationLink.FindAllStringSubmatch(body, -1) {
		hrefs = append(hrefs, match[1]+match[2])
	}
	return hrefs
}

func shellRequest(t *testing.T, handler http.Handler, path string, htmx bool, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "http://demo.localhost"+path, nil)
	if htmx {
		req.Header.Set("HX-Request", "true")
	}
	req.AddCookie(session())
	for _, cookie := range cookies {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestOrganizationPagesRenderTheShellInDocumentAndFragment(t *testing.T) {
	auth, tenancy, teams := teamFixtures(tenantdomain.OrganizationRoleAdmin)
	tenancy.organizations = []tenantdomain.Organization{
		{Slug: "main", Name: "Main"},
		{Slug: "legal", Name: "Halden Legal"},
	}
	handler := newTeamTestHandler(auth, tenancy, teams, nil)
	for path, want := range map[string]struct {
		current string
		crumbs  []string
	}{
		"/o/main/":               {crumbs: []string{"Main"}},
		"/o/main/members":        {current: "/o/main/members", crumbs: []string{`href="/o/main/"`, "Members"}},
		"/o/main/teams":          {current: "/o/main/teams", crumbs: []string{`href="/o/main/"`, "Teams"}},
		"/o/main/teams/platform": {current: "/o/main/teams", crumbs: []string{`href="/o/main/teams"`, "Platform team"}},
	} {
		for _, htmx := range []bool{false, true} {
			rec := shellRequest(t, handler, path, htmx)
			body := rec.Body.String()
			if rec.Code != http.StatusOK || strings.HasPrefix(body, "<!doctype html>") == htmx {
				t.Fatalf("GET %s htmx=%t status=%d", path, htmx, rec.Code)
			}
			if strings.Count(body, "<main") != 1 || strings.Count(body, `id="main-content"`) != 1 {
				t.Errorf("GET %s htmx=%t renders %d main elements", path, htmx, strings.Count(body, "<main"))
			}
			for _, fragment := range append([]string{
				`data-slot="sidebar-wrapper"`,
				`aria-label="Main navigation"`,
				`aria-label="Breadcrumb"`,
				`href="/o/legal/"`,
				`href="/organizations"`,
				"current organization",
				`action="/sign-out"`,
			}, want.crumbs...) {
				if !strings.Contains(body, fragment) {
					t.Errorf("GET %s htmx=%t lacks %q", path, htmx, fragment)
				}
			}
			if want.current != "" && !regexp.MustCompile(`href="`+regexp.QuoteMeta(want.current)+`"[^>]*aria-current="page"`).MatchString(body) {
				t.Errorf("GET %s htmx=%t does not mark %s as the current page", path, htmx, want.current)
			}
		}
	}
}

func TestShellNavigationFollowsThePermissionsOfItsRoutes(t *testing.T) {
	home, members, teams := "/o/main/", "/o/main/members", "/o/main/teams"
	console := []string{home, "/admin", "/admin/accounts", "/admin/audit"}
	for _, test := range []struct {
		name       string
		role       tenantdomain.OrganizationRole
		tenantRole string
		teams      bool
		want       []string
	}{
		{name: "organization member", role: tenantdomain.OrganizationRoleMember, teams: true, want: []string{home}},
		{name: "organization admin", role: tenantdomain.OrganizationRoleAdmin, teams: true, want: []string{home, members, teams}},
		{name: "organization owner", role: tenantdomain.OrganizationRoleOwner, teams: true, want: []string{home, members, teams}},
		{name: "without the team console", role: tenantdomain.OrganizationRoleAdmin, want: []string{home, members}},
		{name: "tenant owner", role: tenantdomain.OrganizationRoleMember, tenantRole: "owner", teams: true, want: console},
	} {
		t.Run(test.name, func(t *testing.T) {
			auth, tenancy, fake := teamFixtures(test.role)
			auth.identity.TenantRole = test.tenantRole
			handler := newTestHandler(auth, tenancy, true)
			if test.teams {
				handler = newTeamTestHandler(auth, tenancy, fake, nil)
			}
			rec := shellRequest(t, handler, "/o/main/", false)
			if rec.Code != http.StatusOK {
				t.Fatalf("status=%d", rec.Code)
			}
			got := navigationHrefs(rec.Body.String())
			if strings.Join(got, " ") != strings.Join(test.want, " ") {
				t.Fatalf("navigation=%v, want %v", got, test.want)
			}
		})
	}
}

func TestShellKeepsEveryDestinationWithoutJavaScript(t *testing.T) {
	auth, tenancy, teams := teamFixtures(tenantdomain.OrganizationRoleAdmin)
	body := shellRequest(t, newTeamTestHandler(auth, tenancy, teams, nil), "/o/main/teams", false).Body.String()
	start, end := strings.Index(body, "<noscript>"), strings.Index(body, "</noscript>")
	if start < 0 || end < start {
		t.Fatal("the shell renders no fallback navigation")
	}
	fallback := body[start:end]
	for _, want := range []string{`aria-label="Navigation"`, `href="/o/main/members"`, `href="/o/main/teams" aria-current="page"`, `href="/organizations"`, `action="/sign-out" hx-boost="false"`} {
		if !strings.Contains(fallback, want) {
			t.Errorf("fallback lacks %q", want)
		}
	}
}

func TestShellKeepsTheSidebarStateOfTheViewer(t *testing.T) {
	auth, tenancy := defaultFakes()
	handler := newTestHandler(auth, tenancy, true)
	expanded := shellRequest(t, handler, "/o/main/", false).Body.String()
	collapsed := shellRequest(t, handler, "/o/main/", false, &http.Cookie{Name: sidebarCookieName, Value: "false"}).Body.String()
	if !strings.Contains(expanded, `data-state="expanded"`) || !strings.Contains(collapsed, `data-state="collapsed"`) {
		t.Fatal("the sidebar ignores the sidebar_state cookie")
	}
}

func TestShellSurvivesAnOrganizationListFailure(t *testing.T) {
	auth, tenancy := defaultFakes()
	tenancy.listErr = tenantdomain.ErrNotFound
	rec := shellRequest(t, newTestHandler(auth, tenancy, true), "/o/main/", false)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `href="/o/main/"`) {
		t.Fatalf("status=%d", rec.Code)
	}
}

func TestTheOrganizationChooserKeepsTheCenteredLayout(t *testing.T) {
	auth, tenancy := defaultFakes()
	tenancy.organizations = []tenantdomain.Organization{{Slug: "main", Name: "Main"}, {Slug: "legal", Name: "Halden Legal"}}
	rec := shellRequest(t, newTestHandler(auth, tenancy, true), "/organizations", false)
	if body := rec.Body.String(); rec.Code != http.StatusOK || strings.Contains(body, `data-slot="sidebar-wrapper"`) || strings.Count(body, "<main") != 1 || !strings.Contains(body, `href="/o/legal/"`) {
		t.Fatalf("status=%d renders a shell or misses an organization", rec.Code)
	}
}

// The tenant console supervises the tenant without opening an organization:
// it renders the shell with the tenant navigation alone.
func TestTenantConsolePagesRenderTheTenantShell(t *testing.T) {
	auth, tenancy := defaultFakes()
	auth.identity.TenantRole = "owner"
	tenancy.organizations = []tenantdomain.Organization{{Slug: "main", Name: "Main"}, {Slug: "legal", Name: "Halden Legal"}}
	handler := newTestHandler(auth, tenancy, true)
	for path, current := range map[string]string{"/admin": "/admin", "/admin/accounts": "/admin/accounts", "/admin/audit": "/admin/audit", "/admin/organizations/main/members": "/admin"} {
		for _, htmx := range []bool{false, true} {
			rec := shellRequest(t, handler, path, htmx)
			body := rec.Body.String()
			if rec.Code != http.StatusOK || !strings.Contains(body, `data-slot="sidebar-wrapper"`) || strings.Count(body, "<main") != 1 {
				t.Fatalf("GET %s htmx=%t status=%d renders no tenant shell", path, htmx, rec.Code)
			}
			if got := navigationHrefs(body); strings.Join(got, " ") != "/ /admin /admin/accounts /admin/audit" {
				t.Errorf("GET %s navigation=%v", path, got)
			}
			if !regexp.MustCompile(`href="` + regexp.QuoteMeta(current) + `"[^>]*aria-current="page"`).MatchString(body) {
				t.Errorf("GET %s does not mark %s as the current page", path, current)
			}
		}
	}
}

func TestShellTranslatesTheMobileSheetOfTheSidebar(t *testing.T) {
	for locale, want := range map[string][]string{
		"fr": {">Navigation principale</h2>", ">Affiche la navigation de l&#39;organisation.</p>"},
		"es": {">Navegación principal</h2>", ">Muestra la navegación de la organización.</p>"},
	} {
		auth, tenancy := defaultFakes()
		auth.identity.Locale = locale
		body := shellRequest(t, newTestHandler(auth, tenancy, true), "/o/main/", false).Body.String()
		for _, english := range []string{">Sidebar</h2>", "Displays the mobile sidebar."} {
			if strings.Contains(body, english) {
				t.Errorf("%s: the page still names the sheet %q", locale, english)
			}
		}
		for _, translated := range append([]string{`data-slot="sheet-title"`}, want...) {
			if !strings.Contains(body, translated) {
				t.Errorf("%s: the page lacks %q", locale, translated)
			}
		}
	}
}
