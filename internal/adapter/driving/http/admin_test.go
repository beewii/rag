package httpadapter

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	tenantdomain "github.com/beewii/rag/internal/core/tenancy/domain"
)

func ownerFakes() (*fakeAuth, *fakeTenancy) {
	auth, tenancy := defaultFakes()
	auth.identity.TenantRole = string(tenantdomain.TenantRoleOwner)
	return auth, tenancy
}

func session() *http.Cookie {
	return &http.Cookie{Name: developmentSessionCookieName, Value: "valid"}
}

var consoleReads = []string{"/admin", "/admin/accounts", "/admin/audit", "/admin/organizations/main/members"}

var consoleWriteRequests = []struct {
	path, body string
}{
	{path: "/admin/organizations", body: "slug=second&name=Second"},
	{path: "/admin/organizations/main/status", body: "status=suspended"},
	{path: "/admin/organizations/main/members", body: "user_id=" + httpUserID + "&role=owner&status=active"},
	{path: "/admin/accounts/" + httpUserID + "/status", body: "status=suspended"},
	{path: "/admin/accounts/" + httpUserID + "/role", body: "tenant_role=member"},
}

// This is the invariant the whole tenant role rests on. Supervising the tenant
// is metadata and lifecycle only, so an owner with no membership must be
// indistinguishable from anybody else at an organization URL.
func TestTenantOwnerWithoutMembershipCannotOpenAnOrganization(t *testing.T) {
	auth, tenancy := ownerFakes()
	handler := newTestHandler(auth, tenancy, true)
	tenancy.resolveErr = tenantdomain.ErrNotFound

	owner := request(t, handler, http.MethodGet, "http://demo.localhost/o/main/", nil, session())
	if owner.Code != http.StatusNotFound {
		t.Fatalf("organization page status=%d, want 404", owner.Code)
	}
	members := request(t, handler, http.MethodGet, "http://demo.localhost/o/main/members", nil, session())
	if members.Code != http.StatusNotFound {
		t.Fatalf("member page status=%d, want 404", members.Code)
	}
	write := request(t, handler, http.MethodPost, "http://demo.localhost/o/main/members", strings.NewReader("user_id="+httpUserID+"&role=member&status=active"), session())
	if write.Code != http.StatusNotFound {
		t.Fatalf("member write status=%d, want 404", write.Code)
	}
	if tenancy.writes != 0 {
		t.Fatalf("tenancy was written %d times", tenancy.writes)
	}

	// The same account reaches the tenant console, which is the point: the two
	// scopes are separate, not ranked.
	if rec := request(t, handler, http.MethodGet, "http://demo.localhost/admin", nil, session()); rec.Code != http.StatusOK {
		t.Fatalf("console status=%d", rec.Code)
	}
}

// An account with no organization access at all is sent to the console when it
// supervises the tenant, rather than to the dead end a plain member gets.
func TestTenantOwnerWithoutMembershipLandsOnTheConsole(t *testing.T) {
	auth, tenancy := ownerFakes()
	handler := newTestHandler(auth, tenancy, true)
	rec := request(t, handler, http.MethodGet, "http://demo.localhost/", nil, session())
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/admin" {
		t.Fatalf("status=%d location=%q", rec.Code, rec.Header().Get("Location"))
	}
}

func TestConsoleRoutesRefuseAnAccountWithoutTheTenantRole(t *testing.T) {
	auth, tenancy := defaultFakes()
	handler := newTestHandler(auth, tenancy, true)
	for _, path := range consoleReads {
		if rec := request(t, handler, http.MethodGet, "http://demo.localhost"+path, nil, session()); rec.Code != http.StatusForbidden {
			t.Errorf("GET %s status=%d, want 403", path, rec.Code)
		}
	}
	for _, tt := range consoleWriteRequests {
		rec := request(t, handler, http.MethodPost, "http://demo.localhost"+tt.path, strings.NewReader(tt.body), session())
		if rec.Code != http.StatusForbidden {
			t.Errorf("POST %s status=%d, want 403", tt.path, rec.Code)
		}
	}
	if tenancy.writes != 0 {
		t.Fatalf("tenancy was written %d times", tenancy.writes)
	}
}

func TestConsoleRoutesRedirectAnAnonymousRequestToSignIn(t *testing.T) {
	auth, tenancy := ownerFakes()
	handler := newTestHandlerWithConsole(auth, tenancy, true, false)
	for _, path := range append(append([]string{}, consoleReads...), "/o/main/members") {
		rec := request(t, handler, http.MethodGet, "http://demo.localhost"+path, nil)
		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/sign-in" {
			t.Errorf("GET %s status=%d location=%q", path, rec.Code, rec.Header().Get("Location"))
		}
	}
	// A read-only console must not answer an anonymous write with its mode
	// either: authentication is decided first.
	rec := request(t, handler, http.MethodPost, "http://demo.localhost/admin/organizations", strings.NewReader("slug=second&name=Second"))
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/sign-in" {
		t.Fatalf("anonymous write status=%d location=%q", rec.Code, rec.Header().Get("Location"))
	}
}

const consoleWriteForm = `<form method="post" action="/admin`

// Read-only is about who owns the rows, not about who the viewer is, so every
// read stays available and only the writes are refused.
func TestReadOnlyConsoleServesEveryReadAndRefusesEveryWrite(t *testing.T) {
	auth, tenancy := ownerFakes()
	// The overview is the page that carries the write forms, so it is the one
	// that proves the read-only assertion below is not vacuous.
	writableAuth, writableTenancy := ownerFakes()
	writable := newTestHandler(writableAuth, writableTenancy, true)
	if body := request(t, writable, http.MethodGet, "http://demo.localhost/admin", nil, session()).Body.String(); !strings.Contains(body, consoleWriteForm) {
		t.Fatalf("a writable console rendered no write form: %s", body)
	}
	handler := newTestHandlerWithConsole(auth, tenancy, true, false)
	for _, path := range consoleReads {
		rec := request(t, handler, http.MethodGet, "http://demo.localhost"+path, nil, session())
		if rec.Code != http.StatusOK {
			t.Errorf("GET %s status=%d, want 200", path, rec.Code)
		}
		if strings.Contains(rec.Body.String(), consoleWriteForm) {
			t.Errorf("GET %s rendered a write form in read-only mode", path)
		}
	}
	for _, tt := range consoleWriteRequests {
		rec := request(t, handler, http.MethodPost, "http://demo.localhost"+tt.path, strings.NewReader(tt.body), session())
		if rec.Code != http.StatusForbidden {
			t.Errorf("POST %s status=%d, want 403", tt.path, rec.Code)
		}
		if !strings.Contains(rec.Body.String(), "control plane") {
			t.Errorf("POST %s did not name the control plane: %s", tt.path, rec.Body)
		}
	}
	if tenancy.writes != 0 {
		t.Fatalf("tenancy was written %d times", tenancy.writes)
	}
}

func TestConsoleWritesApplyAndRedirect(t *testing.T) {
	auth, tenancy := ownerFakes()
	handler := newTestHandler(auth, tenancy, true)
	locations := map[string]string{
		"/admin/organizations":                      "/admin",
		"/admin/organizations/main/status":          "/admin",
		"/admin/organizations/main/members":         "/admin/organizations/main/members",
		"/admin/accounts/" + httpUserID + "/status": "/admin/accounts",
		"/admin/accounts/" + httpUserID + "/role":   "/admin/accounts",
	}
	for _, tt := range consoleWriteRequests {
		rec := request(t, handler, http.MethodPost, "http://demo.localhost"+tt.path, strings.NewReader(tt.body), session())
		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != locations[tt.path] {
			t.Errorf("POST %s status=%d location=%q", tt.path, rec.Code, rec.Header().Get("Location"))
		}
	}
	if tenancy.writes != len(consoleWriteRequests) {
		t.Fatalf("tenancy writes=%d, want %d", tenancy.writes, len(consoleWriteRequests))
	}
	if tenancy.gotActor.TenantID != httpTenantID || tenancy.gotActor.UserID != httpUserID || tenancy.gotActor.TenantRole != tenantdomain.TenantRoleOwner {
		t.Fatalf("actor=%+v", tenancy.gotActor)
	}
}

// Every console page has to work as a full document without JavaScript and as
// an HTMX fragment, like the rest of the application.
func TestConsolePagesRenderBothDocumentAndFragment(t *testing.T) {
	auth, tenancy := ownerFakes()
	tenancy.accounts = []tenantdomain.Account{{TenantID: httpTenantID, UserID: httpUserID, Email: "ada@example.com", TenantRole: tenantdomain.TenantRoleOwner, Status: tenantdomain.StatusActive}}
	tenancy.organizations = []tenantdomain.Organization{tenancy.resolveOrganization}
	tenancy.members = []tenantdomain.OrganizationMember{{TenantID: httpTenantID, UserID: httpUserID, Email: "ada@example.com", Role: tenantdomain.OrganizationRoleOwner, Status: tenantdomain.StatusActive}}
	handler := newTestHandler(auth, tenancy, true)
	for _, path := range consoleReads {
		document := request(t, handler, http.MethodGet, "http://demo.localhost"+path, nil, session())
		if !strings.HasPrefix(document.Body.String(), "<!doctype html>") {
			t.Errorf("GET %s did not render a full document", path)
		}
		req := httptest.NewRequest(http.MethodGet, "http://demo.localhost"+path, nil)
		req.Header.Set("HX-Request", "true")
		req.AddCookie(session())
		fragment := httptest.NewRecorder()
		handler.ServeHTTP(fragment, req)
		if fragment.Code != http.StatusOK || strings.Contains(fragment.Body.String(), "<!doctype html>") {
			t.Errorf("GET %s fragment status=%d rendered a document", path, fragment.Code)
		}
		if !strings.Contains(fragment.Body.String(), "main-content") {
			t.Errorf("GET %s fragment has no main content", path)
		}
	}
}

// The organization member page is organization-scoped: an organization member
// may open the workspace but not its member list.
func TestOrganizationMemberListFollowsTheOrganizationRole(t *testing.T) {
	auth, tenancy := defaultFakes()
	handler := newTestHandler(auth, tenancy, true)
	if rec := request(t, handler, http.MethodGet, "http://demo.localhost/o/main/members", nil, session()); rec.Code != http.StatusForbidden {
		t.Fatalf("member status=%d, want 403", rec.Code)
	}
	tenancy.membershipRole = tenantdomain.OrganizationRoleAdmin
	if rec := request(t, handler, http.MethodGet, "http://demo.localhost/o/main/members", nil, session()); rec.Code != http.StatusOK {
		t.Fatalf("admin status=%d, want 200", rec.Code)
	}
	rec := request(t, handler, http.MethodPost, "http://demo.localhost/o/main/members", strings.NewReader("user_id="+httpUserID+"&role=member&status=active"), session())
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/o/main/members" {
		t.Fatalf("admin write status=%d location=%q", rec.Code, rec.Header().Get("Location"))
	}
}

func TestConsoleReportsTenancyFailuresByKind(t *testing.T) {
	for _, tt := range []struct {
		name   string
		err    error
		status int
	}{
		{name: "not found", err: tenantdomain.ErrNotFound, status: http.StatusNotFound},
		{name: "forbidden", err: tenantdomain.ErrForbidden, status: http.StatusForbidden},
		{name: "last owner", err: tenantdomain.ErrLastOwner, status: http.StatusConflict},
		{name: "member limit", err: tenantdomain.ErrMemberLimit, status: http.StatusConflict},
		{name: "conflict", err: tenantdomain.ErrConflict, status: http.StatusConflict},
		{name: "validation", err: &tenantdomain.ValidationError{Field: "slug", Message: "bad"}, status: http.StatusBadRequest},
	} {
		t.Run(tt.name, func(t *testing.T) {
			auth, tenancy := ownerFakes()
			tenancy.resolveErr = tt.err
			handler := newTestHandler(auth, tenancy, true)
			rec := request(t, handler, http.MethodPost, "http://demo.localhost/admin/organizations", strings.NewReader("slug=second&name=Second"), session())
			if rec.Code != tt.status {
				t.Fatalf("status=%d, want %d", rec.Code, tt.status)
			}
		})
	}
}

// An activation beyond the member limit renders its notice, translated, as
// a full document and as an HTMX fragment.
func TestConsoleRendersTheMemberLimitNotice(t *testing.T) {
	for _, test := range []struct{ language, message string }{
		{"en", "This tenant has as many active members as its limit allows."},
		{"fr", "Ce locataire compte déjà autant de membres actifs que sa limite le permet."},
	} {
		for _, fragment := range []bool{false, true} {
			auth, tenancy := ownerFakes()
			tenancy.resolveErr = fmt.Errorf("update account status: %w", tenantdomain.ErrMemberLimit)
			handler := newTestHandler(auth, tenancy, true)
			req := httptest.NewRequest(http.MethodPost, "http://demo.localhost/admin/accounts/"+httpUserID+"/status", strings.NewReader("status=active"))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("Accept-Language", test.language)
			if fragment {
				req.Header.Set("HX-Request", "true")
			}
			req.AddCookie(session())
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, req)
			body := response.Body.String()
			if response.Code != http.StatusConflict || !strings.Contains(body, test.message) {
				t.Fatalf("%s fragment=%t: status=%d body lacks the notice", test.language, fragment, response.Code)
			}
			if document := strings.HasPrefix(body, "<!doctype html>"); document == fragment {
				t.Fatalf("%s fragment=%t rendered a document=%t", test.language, fragment, document)
			}
		}
	}
}

func TestAuditRendersUserAndProvisioningActors(t *testing.T) {
	for _, fragment := range []bool{false, true} {
		auth, tenancy := ownerFakes()
		tenancy.events = []tenantdomain.Event{{ActorUserID: httpUserID, Action: tenantdomain.EventOrganizationCreated}, {ActorURI: "spiffe://control.example/provisioner"}, {ActorURI: tenantdomain.ProvisioningCLIActor}}
		h := newTestHandlerWithConsole(auth, tenancy, true, false)
		req := httptest.NewRequest(http.MethodGet, "http://demo.localhost/admin/audit", nil)
		req.AddCookie(session())
		if fragment {
			req.Header.Set("HX-Request", "true")
		}
		response := httptest.NewRecorder()
		h.ServeHTTP(response, req)
		if response.Code != http.StatusOK {
			t.Fatalf("audit status=%d", response.Code)
		}
		for _, actor := range []string{httpUserID, "spiffe://control.example/provisioner", tenantdomain.ProvisioningCLIActor} {
			if !strings.Contains(response.Body.String(), actor) {
				t.Fatalf("actor %q missing (fragment=%v)", actor, fragment)
			}
		}
	}
}
