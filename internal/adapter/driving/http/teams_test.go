package httpadapter

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	tenantdomain "github.com/kvitrvn/go-saas/internal/core/tenancy/domain"
)

const httpTeamID = "00000000-0000-0000-0000-000000000104"

// fakeTeams stands in for the Teams service. The handler owns the route, the
// ownership mode and the permission it asks for; the service checks it again.
type fakeTeams struct {
	teams      []tenantdomain.Team
	members    []tenantdomain.TeamMember
	candidates []tenantdomain.OrganizationMember
	calls      []string
	err        error
}

func (f *fakeTeams) record(call string) error {
	f.calls = append(f.calls, call)
	return f.err
}
func (f *fakeTeams) team(slug string) tenantdomain.Team {
	return tenantdomain.Team{TenantID: httpTenantID, OrganizationID: "00000000-0000-0000-0000-000000000102", ID: httpTeamID, Slug: slug, Name: "Platform team", Status: tenantdomain.StatusActive}
}
func (f *fakeTeams) ListTeams(context.Context, tenantdomain.Actor, tenantdomain.OrganizationAccess) ([]tenantdomain.Team, error) {
	return f.teams, f.record("list")
}
func (f *fakeTeams) CreateTeam(_ context.Context, _ tenantdomain.Actor, _ tenantdomain.OrganizationAccess, slug, name string) (tenantdomain.Team, error) {
	return f.team(slug), f.record("create:" + slug + ":" + name)
}
func (f *fakeTeams) Team(_ context.Context, _ tenantdomain.Actor, _ tenantdomain.OrganizationAccess, slug string) (tenantdomain.Team, []tenantdomain.TeamMember, error) {
	return f.team(slug), f.members, f.record("read:" + slug)
}
func (f *fakeTeams) TeamCandidates(_ context.Context, _ tenantdomain.Actor, _ tenantdomain.OrganizationAccess, slug string) ([]tenantdomain.OrganizationMember, error) {
	return f.candidates, f.record("candidates:" + slug)
}
func (f *fakeTeams) RenameTeam(_ context.Context, _ tenantdomain.Actor, _ tenantdomain.OrganizationAccess, teamSlug, slug, name string) (tenantdomain.Team, error) {
	return f.team(slug), f.record("rename:" + teamSlug + ":" + slug + ":" + name)
}
func (f *fakeTeams) SetTeamStatus(_ context.Context, _ tenantdomain.Actor, _ tenantdomain.OrganizationAccess, slug string, status tenantdomain.Status) (tenantdomain.Team, error) {
	return f.team(slug), f.record("status:" + slug + ":" + string(status))
}
func (f *fakeTeams) RemoveTeam(_ context.Context, _ tenantdomain.Actor, _ tenantdomain.OrganizationAccess, slug string) error {
	return f.record("remove:" + slug)
}
func (f *fakeTeams) SetTeamMembership(_ context.Context, _ tenantdomain.Actor, _ tenantdomain.OrganizationAccess, slug, userID string, status tenantdomain.Status) (tenantdomain.TeamMembership, error) {
	return tenantdomain.TeamMembership{}, f.record("member:" + slug + ":" + userID + ":" + string(status))
}
func (f *fakeTeams) RemoveTeamMembership(_ context.Context, _ tenantdomain.Actor, _ tenantdomain.OrganizationAccess, slug, userID string) error {
	return f.record("remove-member:" + slug + ":" + userID)
}

func newTeamTestHandler(auth *fakeAuth, tenancy *fakeTenancy, teams *fakeTeams, ownership map[string]string) http.Handler {
	return NewHandler(Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Readiness: fakeReadiness{}, Auth: auth, Tenancy: tenancy, Teams: teams, Ownership: ownership, BaseURL: "http://app.localhost:8080", SessionTTL: time.Hour, AuthRequestTTL: 10 * time.Minute, AuthHandoffTTL: time.Minute, AuthRateLimitPerClient: 30, AuthRateLimitGlobal: 100, TenantConsoleWrites: true, Development: true})
}

func formRequest(t *testing.T, handler http.Handler, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "http://demo.localhost"+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(session())
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func teamFixtures(role tenantdomain.OrganizationRole) (*fakeAuth, *fakeTenancy, *fakeTeams) {
	auth, tenancy := defaultFakes()
	tenancy.membershipRole = role
	teams := &fakeTeams{
		teams:   []tenantdomain.Team{{TenantID: httpTenantID, ID: httpTeamID, Slug: "platform", Name: "Platform team", Status: tenantdomain.StatusActive}},
		members: []tenantdomain.TeamMember{{TeamMembership: tenantdomain.TeamMembership{UserID: httpUserID, Status: tenantdomain.StatusActive}, Email: "ada@example.com"}},
		candidates: []tenantdomain.OrganizationMember{
			{UserID: "00000000-0000-0000-0000-000000000105", Email: "grace@example.com", DisplayName: "Grace Hopper", Status: tenantdomain.StatusActive},
			{UserID: "00000000-0000-0000-0000-000000000106", Email: "linus@example.com", Status: tenantdomain.StatusSuspended},
		},
	}
	return auth, tenancy, teams
}

func TestTeamPagesRenderBothDocumentAndFragment(t *testing.T) {
	auth, tenancy, teams := teamFixtures(tenantdomain.OrganizationRoleAdmin)
	handler := newTeamTestHandler(auth, tenancy, teams, nil)
	for path, want := range map[string][]string{
		"/o/main/teams": {"Platform team", `action="/o/main/teams"`, "Create team"},
		"/o/main/teams/platform": {"ada@example.com", `action="/o/main/teams/platform/members"`, `action="/o/main/teams/platform/members/` + httpUserID + `/delete"`, "Rename team", "Suspend team",
			`<select class="mt-1 block w-full rounded-md border border-zinc-300 px-3 py-2 text-sm" name="user_id" required>`,
			`<option value="00000000-0000-0000-0000-000000000105">Grace Hopper (grace@example.com)</option>`,
			`<option value="00000000-0000-0000-0000-000000000106">linus@example.com - suspended</option>`},
	} {
		document := request(t, handler, http.MethodGet, "http://demo.localhost"+path, nil, session())
		if document.Code != http.StatusOK || !strings.HasPrefix(document.Body.String(), "<!doctype html>") {
			t.Fatalf("GET %s document status=%d", path, document.Code)
		}
		for _, fragment := range want {
			if !strings.Contains(document.Body.String(), fragment) {
				t.Errorf("GET %s lacks %q", path, fragment)
			}
		}
		req := httptest.NewRequest(http.MethodGet, "http://demo.localhost"+path, nil)
		req.Header.Set("HX-Request", "true")
		req.AddCookie(session())
		fragment := httptest.NewRecorder()
		handler.ServeHTTP(fragment, req)
		if fragment.Code != http.StatusOK || strings.Contains(fragment.Body.String(), "<!doctype html>") || !strings.Contains(fragment.Body.String(), "main-content") {
			t.Errorf("GET %s fragment status=%d", path, fragment.Code)
		}
	}
	teams.candidates = nil
	if body := request(t, handler, http.MethodGet, "http://demo.localhost/o/main/teams/platform", nil, session()).Body.String(); strings.Contains(body, `name="user_id" required`) || !strings.Contains(body, "already in this team") {
		t.Fatal("empty candidate list still offered the add form")
	}
	// A team with members cannot be deleted, so the page offers no delete form.
	if body := request(t, handler, http.MethodGet, "http://demo.localhost/o/main/teams/platform", nil, session()).Body.String(); strings.Contains(body, "Delete team") {
		t.Fatal("non-empty team offered deletion")
	}
}

func TestTeamWritesApplyAndRedirect(t *testing.T) {
	auth, tenancy, teams := teamFixtures(tenantdomain.OrganizationRoleOwner)
	handler := newTeamTestHandler(auth, tenancy, teams, nil)
	for _, tc := range []struct{ path, body, location, call string }{
		{"/o/main/teams", "slug=core&name=Core", "/o/main/teams/core", "create:core:Core"},
		{"/o/main/teams/platform", "slug=infra&name=Infra", "/o/main/teams/infra", "rename:platform:infra:Infra"},
		{"/o/main/teams/platform/status", "status=suspended", "/o/main/teams/platform", "status:platform:suspended"},
		{"/o/main/teams/platform/delete", "", "/o/main/teams", "remove:platform"},
		{"/o/main/teams/platform/members", "user_id=" + httpUserID + "&status=active", "/o/main/teams/platform", "member:platform:" + httpUserID + ":active"},
		{"/o/main/teams/platform/members/" + httpUserID + "/delete", "", "/o/main/teams/platform", "remove-member:platform:" + httpUserID},
	} {
		teams.calls = nil
		rec := formRequest(t, handler, tc.path, tc.body)
		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != tc.location || len(teams.calls) != 1 || teams.calls[0] != tc.call {
			t.Errorf("POST %s status=%d location=%q calls=%v", tc.path, rec.Code, rec.Header().Get("Location"), teams.calls)
		}
	}
}

func TestTeamRoutesRequireManageTeams(t *testing.T) {
	auth, tenancy, teams := teamFixtures(tenantdomain.OrganizationRoleMember)
	handler := newTeamTestHandler(auth, tenancy, teams, nil)
	for _, path := range []string{"/o/main/teams", "/o/main/teams/platform"} {
		if rec := request(t, handler, http.MethodGet, "http://demo.localhost"+path, nil, session()); rec.Code != http.StatusForbidden {
			t.Errorf("member GET %s status=%d", path, rec.Code)
		}
	}
	for _, path := range []string{"/o/main/teams", "/o/main/teams/platform/members"} {
		if rec := formRequest(t, handler, path, "slug=a&name=A"); rec.Code != http.StatusForbidden {
			t.Errorf("member POST %s status=%d", path, rec.Code)
		}
	}
	if len(teams.calls) != 0 {
		t.Fatalf("member reached the team service: %v", teams.calls)
	}
	if body := request(t, handler, http.MethodGet, "http://demo.localhost/o/main/", nil, session()).Body.String(); strings.Contains(body, "Manage teams") {
		t.Fatal("member offered team management")
	}
	tenancy.membershipRole = tenantdomain.OrganizationRoleAdmin
	if body := request(t, handler, http.MethodGet, "http://demo.localhost/o/main/", nil, session()).Body.String(); !strings.Contains(body, `href="/o/main/teams"`) {
		t.Fatal("admin not offered team management")
	}
	// Without a team service the routes do not exist at all.
	plain := newTestHandler(auth, tenancy, true)
	if rec := request(t, plain, http.MethodGet, "http://demo.localhost/o/main/teams", nil, session()); rec.Code != http.StatusNotFound {
		t.Fatalf("unconfigured teams status=%d", rec.Code)
	}
}

func TestControlPlaneOwnedTeamsAreReadOnly(t *testing.T) {
	auth, tenancy, teams := teamFixtures(tenantdomain.OrganizationRoleOwner)
	handler := newTeamTestHandler(auth, tenancy, teams, map[string]string{"team": "control_plane", "team_membership": "control_plane"})
	for _, path := range []string{"/o/main/teams", "/o/main/teams/platform"} {
		rec := request(t, handler, http.MethodGet, "http://demo.localhost"+path, nil, session())
		if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), `action="/o/main/teams`) || !strings.Contains(rec.Body.String(), "read-only") {
			t.Errorf("GET %s status=%d exposes writes", path, rec.Code)
		}
	}
	for _, call := range teams.calls {
		if strings.HasPrefix(call, "candidates:") {
			t.Fatal("read-only team page listed candidates")
		}
	}
	teams.calls = nil
	for _, path := range []string{"/o/main/teams", "/o/main/teams/platform", "/o/main/teams/platform/status", "/o/main/teams/platform/delete", "/o/main/teams/platform/members", "/o/main/teams/platform/members/" + httpUserID + "/delete"} {
		if rec := formRequest(t, handler, path, "status=active"); rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "Managed by the control plane") {
			t.Errorf("POST %s status=%d", path, rec.Code)
		}
	}
	if len(teams.calls) != 0 {
		t.Fatalf("control-plane team write reached the service: %v", teams.calls)
	}
	// Ownership is per family: local memberships stay writable on a managed team.
	mixed := newTeamTestHandler(auth, tenancy, teams, map[string]string{"team": "control_plane", "team_membership": "local"})
	body := request(t, mixed, http.MethodGet, "http://demo.localhost/o/main/teams/platform", nil, session()).Body.String()
	if strings.Contains(body, "Rename team") || !strings.Contains(body, "Add member") || !strings.Contains(body, "grace@example.com") {
		t.Fatal("mixed ownership rendered the wrong forms")
	}
}

func TestTeamFailuresMapToConsolePages(t *testing.T) {
	for _, tc := range []struct {
		err    error
		status int
	}{
		{tenantdomain.ErrNotFound, http.StatusNotFound},
		{tenantdomain.ErrConflict, http.StatusConflict},
		{tenantdomain.ErrForbidden, http.StatusForbidden},
		{&tenantdomain.ValidationError{Field: "slug", Message: "invalid"}, http.StatusBadRequest},
	} {
		auth, tenancy, teams := teamFixtures(tenantdomain.OrganizationRoleOwner)
		teams.err = tc.err
		handler := newTeamTestHandler(auth, tenancy, teams, nil)
		if rec := request(t, handler, http.MethodGet, "http://demo.localhost/o/main/teams/platform", nil, session()); rec.Code != tc.status {
			t.Errorf("GET %v status=%d, want %d", tc.err, rec.Code, tc.status)
		}
		if rec := formRequest(t, handler, "/o/main/teams", "slug=core&name=Core"); rec.Code != tc.status {
			t.Errorf("POST %v status=%d, want %d", tc.err, rec.Code, tc.status)
		}
	}
}
