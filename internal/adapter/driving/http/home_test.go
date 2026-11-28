package httpadapter

import (
	"bytes"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/beewii/rag/internal/core/indexing/reindex"
	tenantdomain "github.com/beewii/rag/internal/core/tenancy/domain"
)

// homeFixtures serves the home with every screen behind it.
type homeFixtures struct {
	sources     *fakeSources
	indexing    *fakeIndexing
	collections *fakeCollections
	search      *fakeSearch
	logs        *bytes.Buffer
	displayName string
}

func newHomeFixtures() homeFixtures {
	return homeFixtures{sources: newFakeSources(), indexing: newFakeIndexing(), collections: newFakeCollections(), search: newFakeSearch(), logs: &bytes.Buffer{}}
}

func (f homeFixtures) handler(role tenantdomain.OrganizationRole, ownership map[string]string) http.Handler {
	auth, tenancy := defaultFakes()
	auth.identity.DisplayName = f.displayName
	tenancy.membershipRole = role
	return NewHandler(Options{Logger: slog.New(slog.NewTextHandler(f.logs, nil)), Readiness: fakeReadiness{}, Auth: auth, Tenancy: tenancy, Teams: &fakeTeams{}, Ownership: ownership,
		Sources: f.sources, Sync: newFakeSync(), Indexing: f.indexing, Collections: f.collections, Search: f.search,
		BaseURL: "http://app.localhost:8080", SessionTTL: time.Hour, AuthRequestTTL: 10 * time.Minute, AuthHandoffTTL: time.Minute, AuthRateLimitPerClient: 30, AuthRateLimitGlobal: 100,
		TenantConsoleWrites: true, Development: true, ConsoleURL: "https://console.example.com", ChatURL: "https://chat.example.com"})
}

func TestHomeOverviewShowsTheFiguresAndWhatNeedsAnAction(t *testing.T) {
	fixtures := newHomeFixtures()
	handler := fixtures.handler(tenantdomain.OrganizationRoleAdmin, nil)
	for _, htmx := range []bool{false, true} {
		body := shellRequest(t, handler, "/o/main/", htmx).Body.String()
		assertContains(t, "home", body,
			`href="/o/main/sources/new"`, `href="/o/main/collections/new"`,
			// Two sources, one active; 1204 of 1210 documents indexed; two collections; two failed.
			`href="/o/main/sources" class="grid`, ">2</span>", "1 active", ">1,204</span>", "99% of 1,210 documents", `<progress class="bw-progress" max="1210" value="1204"`,
			// The credential refused by the last test, the SMB source without a credential, and the failed documents.
			"The connection test of Contracts failed", "Credential refused", "Shared drive has no credential", "2 documents failed to index", `href="/o/main/indexing"`)
		if strings.Contains(body, "Your collections") {
			t.Fatal("the overview shows the reader home")
		}
	}
	if fixtures.search.choiced != 0 {
		t.Fatal("the overview read the readable collections it does not show")
	}
}

func TestHomeOfAReaderShowsTheSearchAndTheReadableCollections(t *testing.T) {
	fixtures := newHomeFixtures()
	body := shellRequest(t, fixtures.handler(tenantdomain.OrganizationRoleMember, nil), "/o/main/", false).Body.String()
	// The search page answers a refused query with 4xx, which a boosted
	// submit would not show: the form loads the page in full.
	assertContains(t, "home", body, `action="/o/main/search" hx-boost="false"`, `name="q"`, "Your collections", `href="/o/main/search?collection=`+httpSearchCollection+`"`, "Contracts")
	for _, absent := range []string{"Needs attention", `href="/o/main/sources/new"`} {
		if strings.Contains(body, absent) {
			t.Errorf("reader home shows %q", absent)
		}
	}
	if len(fixtures.sources.scopes) != 0 || len(fixtures.indexing.scopes) != 0 || len(fixtures.collections.calls) != 0 {
		t.Fatal("the reader home read a screen the member may not open")
	}
	fixtures.search.choices.Collections = nil
	body = shellRequest(t, fixtures.handler(tenantdomain.OrganizationRoleMember, nil), "/o/main/", false).Body.String()
	assertContains(t, "empty home", body, "No collection is open to you yet")
}

func TestHomeLeavesOutThePartsThatFailToRead(t *testing.T) {
	fixtures := newHomeFixtures()
	fixtures.sources.errs["list"] = errors.New("store unavailable")
	fixtures.indexing.err = errors.New("store unavailable")
	rec := shellRequest(t, fixtures.handler(tenantdomain.OrganizationRoleAdmin, nil), "/o/main/", false)
	body := rec.Body.String()
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d", rec.Code)
	}
	for _, absent := range []string{"Shared drive", "documents failed to index", "<progress"} {
		if strings.Contains(body, absent) {
			t.Errorf("home shows %q from a failed read", absent)
		}
	}
	assertContains(t, "home", body, `href="/o/main/collections" class="grid`, "Nothing needs your attention.")
	if !strings.Contains(fixtures.logs.String(), "home list sources") || !strings.Contains(fixtures.logs.String(), "home indexing snapshot") {
		t.Fatalf("failed reads not logged: %s", fixtures.logs.String())
	}
}

func TestShellOffersTheOtherApplicationsAndTheAccountMenu(t *testing.T) {
	fixtures := newHomeFixtures()
	body := shellRequest(t, fixtures.handler(tenantdomain.OrganizationRoleAdmin, nil), "/o/main/", false).Body.String()
	assertContains(t, "shell", body,
		"Applications", `href="https://chat.example.com" target="_blank"`, `href="https://console.example.com" target="_blank"`, `rel="noopener"`, "(opens in a new tab)",
		// The account menu: appearance, language, organizations, tenant console, sign-out.
		`action="/theme"`, `name="theme" value="dark"`, `action="/locale"`, `name="locale" value="fr"`, "Tenant console", `action="/sign-out"`,
		`<div class="ml-auto flex flex-none items-center gap-3"><a href="/o/main/search" class="inline-flex`)
	// Without the other applications the switcher lists the organizations only.
	auth, tenancy := defaultFakes()
	plain := shellRequest(t, newTestHandler(auth, tenancy, true), "/o/main/", false).Body.String()
	if strings.Contains(plain, "Applications") || strings.Contains(plain, `target="_blank"`) || strings.Contains(plain, "Tenant console") {
		t.Fatal("switcher lists applications the deployment does not name")
	}
}

func TestShellMarksWhatTheControlPlaneOwns(t *testing.T) {
	fixtures := newHomeFixtures()
	managed := map[string]string{"organization_membership": "control_plane", "team": "control_plane"}
	body := shellRequest(t, fixtures.handler(tenantdomain.OrganizationRoleAdmin, managed), "/o/main/members", false).Body.String()
	if strings.Count(body, "(managed in Console)") != 2 {
		t.Fatalf("managed markers=%d, want members and teams", strings.Count(body, "(managed in Console)"))
	}
	assertContains(t, "members", body, `role="note"`, "Managed in Console", `href="https://console.example.com" target="_blank"`)
	if strings.Contains(body, `action="/o/main/members"`) {
		t.Fatal("managed members page offers a write")
	}
	local := shellRequest(t, fixtures.handler(tenantdomain.OrganizationRoleAdmin, nil), "/o/main/members", false).Body.String()
	if strings.Contains(local, "(managed in Console)") || strings.Contains(local, `role="note"`) {
		t.Fatal("local members page marked as managed")
	}
}

func TestHomeGreetsByFirstNameOrPlainly(t *testing.T) {
	fixtures := newHomeFixtures()
	plain := shellRequest(t, fixtures.handler(tenantdomain.OrganizationRoleMember, nil), "/o/main/", false).Body.String()
	if !strings.Contains(plain, `<h1 class="bw-page-title">Hello</h1>`) {
		t.Fatal("home without a display name does not say a plain hello")
	}
	fixtures.displayName = "Ada Lovelace"
	named := shellRequest(t, fixtures.handler(tenantdomain.OrganizationRoleMember, nil), "/o/main/", false).Body.String()
	if !strings.Contains(named, `<h1 class="bw-page-title">Hello Ada</h1>`) {
		t.Fatal("home does not greet by first name")
	}
}

func TestHomeOfAReaderLeavesOutTheCollectionsItFailedToRead(t *testing.T) {
	fixtures := newHomeFixtures()
	fixtures.search.choiceErr = errors.New("store unavailable")
	rec := shellRequest(t, fixtures.handler(tenantdomain.OrganizationRoleMember, nil), "/o/main/", false)
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, `name="q"`) {
		t.Fatalf("status=%d without the search", rec.Code)
	}
	if strings.Contains(body, "Your collections") || strings.Contains(body, "No collection is open to you yet") {
		t.Fatal("a failed read is shown as no readable collection")
	}
	if !strings.Contains(fixtures.logs.String(), "home search choices") {
		t.Fatalf("failed read not logged: %s", fixtures.logs.String())
	}
}

// A profile being built while the served one holds nothing gives the bar no
// maximum: the panel is left out rather than drawn empty.
func TestHomeDrawsNoProgressWithoutServedDocuments(t *testing.T) {
	fixtures := newHomeFixtures()
	fixtures.indexing.snapshot = reindex.Snapshot{Progress: reindex.Progress{State: reindex.State{Serving: 1, Building: 2}, Building: reindex.Counts{Pending: 4}}}
	body := shellRequest(t, fixtures.handler(tenantdomain.OrganizationRoleAdmin, nil), "/o/main/", false).Body.String()
	if strings.Contains(body, "<progress") {
		t.Fatal("home draws a progress bar without a maximum")
	}
	assertContains(t, "home", body, "A new profile is being built")
}
