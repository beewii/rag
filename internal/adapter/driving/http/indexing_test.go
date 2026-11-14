package httpadapter

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	indexingdomain "github.com/beewii/rag/internal/core/indexing/domain"
	"github.com/beewii/rag/internal/core/indexing/pipeline"
	"github.com/beewii/rag/internal/core/indexing/reindex"
	tenantdomain "github.com/beewii/rag/internal/core/tenancy/domain"
)

const httpFailedEntry = "00000000-0000-0000-0000-000000000601"

// fakeIndexing stands in for the indexing console and records the calls.
type fakeIndexing struct {
	snapshot reindex.Snapshot
	failures []reindex.Failure
	next     string
	stale    bool
	err      error
	requests []reindex.FailureRequest
	scopes   []indexingdomain.Scope
	calls    []string
}

func newFakeIndexing() *fakeIndexing {
	return &fakeIndexing{
		snapshot: reindex.Snapshot{Progress: reindex.Progress{State: reindex.State{Serving: 1},
			Serving: reindex.Counts{Pending: 3, Indexing: 1, Indexed: 1204, Failed: 2}}, ServingProfile: "bekko-a25m-384-v1"},
		failures: []reindex.Failure{
			{EntryID: httpFailedEntry, SourceID: httpSourceID, Name: "scan.tiff", Path: "q4/scan.tiff", Storage: 1, Reason: "unsupported_format"},
			{EntryID: httpEntryID, SourceID: httpSourceID, Name: "huge.pdf", Path: "q4/huge.pdf", Storage: 1, Reason: "too_many_passages"},
		},
	}
}

func (f *fakeIndexing) Snapshot(_ context.Context, scope indexingdomain.Scope) (reindex.Snapshot, error) {
	f.scopes = append(f.scopes, scope)
	return f.snapshot, f.err
}

func (f *fakeIndexing) Profile(storage int) string {
	if storage == 1 {
		return "bekko-a25m-384-v1"
	}
	if storage == 2 {
		return "granite-768-v1"
	}
	return ""
}

func (f *fakeIndexing) Failures(_ context.Context, scope indexingdomain.Scope, request reindex.FailureRequest) (reindex.FailurePage, error) {
	f.scopes, f.requests = append(f.scopes, scope), append(f.requests, request)
	if request.After == "not-an-id" {
		return reindex.FailurePage{}, reindex.ErrInvalidRequest
	}
	if f.stale && request.After != "" {
		return reindex.FailurePage{}, reindex.ErrStaleCursor
	}
	return reindex.FailurePage{Failures: f.failures, Next: f.next}, f.err
}

func (f *fakeIndexing) Retry(_ context.Context, scope indexingdomain.Scope) error {
	f.scopes, f.calls = append(f.scopes, scope), append(f.calls, "retry")
	return f.err
}

func (f *fakeIndexing) Reindex(_ context.Context, scope indexingdomain.Scope) error {
	f.scopes, f.calls = append(f.scopes, scope), append(f.calls, "reindex")
	return f.err
}

func newIndexingTestHandler(role tenantdomain.OrganizationRole, indexing *fakeIndexing) http.Handler {
	auth, tenancy := defaultFakes()
	tenancy.membershipRole = role
	options := Options{Logger: slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)), Readiness: fakeReadiness{}, Auth: auth, Tenancy: tenancy, Teams: &fakeTeams{}, Sources: newFakeSources(), Sync: newFakeSync(),
		BaseURL: "http://app.localhost:8080", SessionTTL: time.Hour, AuthRequestTTL: 10 * time.Minute, AuthHandoffTTL: time.Minute, AuthRateLimitPerClient: 30, AuthRateLimitGlobal: 100,
		TenantConsoleWrites: true, Development: true}
	if indexing != nil {
		options.Indexing = indexing
	}
	return NewHandler(options)
}

func assertContains(t *testing.T, label, body string, fragments ...string) {
	t.Helper()
	for _, fragment := range fragments {
		if !strings.Contains(body, fragment) {
			t.Errorf("%s lacks %q", label, fragment)
		}
	}
}

func TestIndexingScreenRendersDocumentAndFragment(t *testing.T) {
	indexing := newFakeIndexing()
	handler := newIndexingTestHandler(tenantdomain.OrganizationRoleAdmin, indexing)
	const path = "/o/main/indexing"
	document := getSource(t, handler, path, false)
	body := document.Body.String()
	if document.Code != http.StatusOK || !strings.HasPrefix(body, "<!doctype html>") {
		t.Fatalf("document status = %d", document.Code)
	}
	assertContains(t, "the screen", body, "<h1", ">Indexing<", "Served profile", "bekko-a25m-384-v1", ">Waiting<", ">Indexed<", "1,204",
		`role="status"`, `aria-live="polite"`, `hx-get="/o/main/indexing/progress"`, `hx-trigger="every 5s"`,
		"Failed documents", "scan.tiff", "q4/scan.tiff", "This format is not supported.", "The document yields more passages than one document may have.",
		`href="/o/main/indexing/retry"`, `href="/o/main/indexing/reindex"`, `href="/o/main/indexing"`, `aria-current="page"`)
	// The live region holds no control: links and forms sit after it.
	region := body[strings.Index(body, `id="indexing-progress"`):]
	region = region[:strings.Index(region, "</section>")]
	if strings.Contains(region, "<a ") || strings.Contains(region, "<form") || strings.Contains(region, "<button") {
		t.Fatal("the live region holds a control")
	}
	fragment := getSource(t, handler, path, true)
	if fragment.Code != http.StatusOK || strings.Contains(fragment.Body.String(), "<!doctype html>") || !strings.Contains(fragment.Body.String(), "main-content") {
		t.Fatalf("fragment status = %d", fragment.Code)
	}
	for _, scope := range indexing.scopes {
		if scope.TenantID() != httpTenantID || scope.OrganizationID() != httpOrganizationID {
			t.Fatalf("scope = %+v, want the resolved organization", scope)
		}
	}
	if indexing.requests[0].Limit != failurePageLength {
		t.Fatalf("page length = %d", indexing.requests[0].Limit)
	}
}

func TestIndexingScreenShowsABuildAndAnEmptyOrganization(t *testing.T) {
	indexing := newFakeIndexing()
	indexing.snapshot = reindex.Snapshot{Progress: reindex.Progress{State: reindex.State{Serving: 1, Building: 2},
		Serving: reindex.Counts{Indexed: 10}, Building: reindex.Counts{Pending: 4, Indexed: 6, Failed: 1}},
		ServingProfile: "bekko-a25m-384-v1", BuildingProfile: "granite-768-v1"}
	indexing.failures = []reindex.Failure{{EntryID: httpFailedEntry, SourceID: httpSourceID, Name: "scan.tiff", Path: "q4/scan.tiff", Storage: 2, Reason: "timeout"}}
	handler := newIndexingTestHandler(tenantdomain.OrganizationRoleAdmin, indexing)
	for _, htmx := range []bool{false, true} {
		body := getSource(t, handler, "/o/main/indexing", htmx).Body.String()
		assertContains(t, "a running build", body, "Profile being built", "granite-768-v1", "(being built)", "Search keeps reading the served profile", `hx-trigger="every 5s"`)
	}

	indexing.snapshot, indexing.failures = reindex.Snapshot{}, nil
	for _, htmx := range []bool{false, true} {
		body := getSource(t, handler, "/o/main/indexing", htmx).Body.String()
		assertContains(t, "an empty organization", body, "Nothing is indexed yet")
		if strings.Contains(body, "/indexing/reindex") || strings.Contains(body, "hx-trigger") || strings.Contains(body, "Failed documents") {
			t.Fatalf("an empty organization shows actions, a refresh or failures (htmx=%t)", htmx)
		}
	}

	// Idle work is shown without a refresh, and without a retry when
	// nothing failed.
	indexing.snapshot = reindex.Snapshot{Progress: reindex.Progress{State: reindex.State{Serving: 1}, Serving: reindex.Counts{Indexed: 10}}, ServingProfile: "bekko-a25m-384-v1"}
	body := getSource(t, handler, "/o/main/indexing", false).Body.String()
	assertContains(t, "an idle organization", body, "No document failed.", `href="/o/main/indexing/reindex"`)
	if strings.Contains(body, "hx-trigger") || strings.Contains(body, "/indexing/retry") {
		t.Fatal("an idle organization refreshes, or offers a retry with nothing failed")
	}
}

func TestIndexingProgressRefreshesUntilTheWorkIsDone(t *testing.T) {
	indexing := newFakeIndexing()
	handler := newIndexingTestHandler(tenantdomain.OrganizationRoleAdmin, indexing)
	busy := getSource(t, handler, "/o/main/indexing/progress", true)
	if busy.Code != http.StatusOK || strings.Contains(busy.Body.String(), "<!doctype html>") || strings.Contains(busy.Body.String(), "main-content") {
		t.Fatalf("progress status = %d", busy.Code)
	}
	assertContains(t, "the progress", busy.Body.String(), "Served profile", "1,204")
	indexing.snapshot.Serving.Pending, indexing.snapshot.Serving.Indexing = 0, 0
	if done := getSource(t, handler, "/o/main/indexing/progress", true); done.Code != 286 {
		t.Fatalf("progress of idle work status = %d, want 286, which stops the refresh", done.Code)
	}
}

func TestIndexingReasonsAreAllTranslated(t *testing.T) {
	indexing := newFakeIndexing()
	indexing.failures = nil
	for _, reason := range pipeline.Reasons() {
		indexing.failures = append(indexing.failures, reindex.Failure{EntryID: httpFailedEntry, Name: "doc", Path: "doc", Storage: 1, Reason: string(reason)})
	}
	body := getSource(t, newIndexingTestHandler(tenantdomain.OrganizationRoleAdmin, indexing), "/o/main/indexing", false).Body.String()
	if strings.Contains(body, "indexing.reason.") {
		t.Fatal("a reason is shown by its key")
	}
	for _, reason := range pipeline.Reasons() {
		if strings.Contains(body, ">"+string(reason)+"<") {
			t.Fatalf("reason %s is shown untranslated", reason)
		}
	}
}

func TestIndexingFailuresPage(t *testing.T) {
	indexing := newFakeIndexing()
	indexing.next = httpFailedEntry
	handler := newIndexingTestHandler(tenantdomain.OrganizationRoleAdmin, indexing)
	assertContains(t, "a first page", getSource(t, handler, "/o/main/indexing", false).Body.String(), `href="/o/main/indexing?after=`+httpFailedEntry+`"`)
	assertContains(t, "a later page", getSource(t, handler, "/o/main/indexing?after="+httpFailedEntry, false).Body.String(), "First page")
	if got := indexing.requests[len(indexing.requests)-1].After; got != httpFailedEntry {
		t.Fatalf("cursor = %q", got)
	}
	indexing.stale = true
	assertContains(t, "a stale cursor", getSource(t, handler, "/o/main/indexing?after="+httpFailedEntry, false).Body.String(), "scan.tiff")
	if rec := getSource(t, handler, "/o/main/indexing?after=not-an-id", false); rec.Code != http.StatusBadRequest {
		t.Fatalf("malformed cursor status = %d, want 400", rec.Code)
	}
}

func TestIndexingActionsNeedTheirConfirmation(t *testing.T) {
	for _, action := range []string{indexingRetry, indexingReindex} {
		t.Run(action, func(t *testing.T) {
			indexing := newFakeIndexing()
			handler := newIndexingTestHandler(tenantdomain.OrganizationRoleAdmin, indexing)
			path := "/o/main/indexing/" + action
			for _, htmx := range []bool{false, true} {
				confirmation := getSource(t, handler, path, htmx)
				assertContains(t, "the confirmation", confirmation.Body.String(), `action="`+path+`"`, `name="confirm" value="yes"`, `href="/o/main/indexing"`)
			}
			if len(indexing.calls) != 0 {
				t.Fatal("a confirmation page ran the action")
			}
			refused := postSource(t, handler, path, url.Values{})
			if refused.Code != http.StatusBadRequest || len(indexing.calls) != 0 {
				t.Fatalf("an unconfirmed action status = %d, calls %v", refused.Code, indexing.calls)
			}
			assertContains(t, "an unconfirmed action", refused.Body.String(), "Confirm the")
			done := postSource(t, handler, path, url.Values{"confirm": {"yes"}})
			if done.Code != http.StatusSeeOther || done.Header().Get("Location") != "/o/main/indexing?requested="+action || len(indexing.calls) != 1 || indexing.calls[0] != action {
				t.Fatalf("a confirmed action status = %d, location %q, calls %v", done.Code, done.Header().Get("Location"), indexing.calls)
			}
			notice := map[string]string{indexingRetry: "The failed documents are queued again.", indexingReindex: "Every document is queued to be indexed again."}[action]
			assertContains(t, "the screen after the action", getSource(t, handler, done.Header().Get("Location"), false).Body.String(), notice)
		})
	}
}

func TestIndexingRoutesNeedManageSources(t *testing.T) {
	indexing := newFakeIndexing()
	member := newIndexingTestHandler(tenantdomain.OrganizationRoleMember, indexing)
	for _, route := range []struct{ method, path string }{
		{http.MethodGet, "/o/main/indexing"}, {http.MethodGet, "/o/main/indexing/progress"},
		{http.MethodGet, "/o/main/indexing/retry"}, {http.MethodPost, "/o/main/indexing/retry"},
		{http.MethodGet, "/o/main/indexing/reindex"}, {http.MethodPost, "/o/main/indexing/reindex"},
	} {
		var rec *httptest.ResponseRecorder
		if route.method == http.MethodGet {
			rec = getSource(t, member, route.path, false)
		} else {
			rec = postSource(t, member, route.path, url.Values{"confirm": {"yes"}})
		}
		if rec.Code != http.StatusForbidden {
			t.Errorf("member %s %s status = %d, want 403", route.method, route.path, rec.Code)
		}
	}
	if len(indexing.scopes) != 0 {
		t.Fatal("a member reached the console")
	}
	if body := getSource(t, member, "/o/main/sources", false).Body.String(); strings.Contains(body, `href="/o/main/indexing"`) {
		t.Fatal("a member is offered the Indexing screen")
	}

	// Without a console the screen does not exist and is not offered.
	unwired := newIndexingTestHandler(tenantdomain.OrganizationRoleAdmin, nil)
	if rec := getSource(t, unwired, "/o/main/indexing", false); rec.Code != http.StatusNotFound {
		t.Errorf("unwired status = %d, want 404", rec.Code)
	}
	if body := getSource(t, unwired, "/o/main/sources", false).Body.String(); strings.Contains(body, `href="/o/main/indexing"`) {
		t.Error("an unwired deployment offers the Indexing screen")
	}

	// A failure of the console is a server error that shows nothing of it.
	indexing.err = errors.New(providerMessage)
	admin := newIndexingTestHandler(tenantdomain.OrganizationRoleAdmin, indexing)
	for _, rec := range []*httptest.ResponseRecorder{getSource(t, admin, "/o/main/indexing", false), postSource(t, admin, "/o/main/indexing/retry", url.Values{"confirm": {"yes"}})} {
		if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), providerMessage) {
			t.Fatalf("console failure status = %d, body shows the error: %t", rec.Code, strings.Contains(rec.Body.String(), providerMessage))
		}
	}
}

// The keys built at runtime from an action or a reason all exist.
func TestIndexingRuntimeKeysExist(test *testing.T) {
	ctx := englishContext(test)
	var keys []string
	for _, action := range []string{indexingRetry, indexingReindex} {
		for _, suffix := range []string{"action", "title", "message", "confirm", "unconfirmed", "requested"} {
			keys = append(keys, "indexing."+action+"."+suffix)
		}
	}
	for _, reason := range pipeline.Reasons() {
		keys = append(keys, "indexing.reason."+string(reason))
	}
	for _, key := range keys {
		if got := t(ctx, key); got == key {
			test.Errorf("key %q is not in the catalog", key)
		}
	}
}

// A refresh carries what the screen offers along with the progress, out of
// the live region, for the page shown.
func TestIndexingRefreshKeepsTheActionsAndFailuresCurrent(t *testing.T) {
	indexing := newFakeIndexing()
	indexing.next = httpEntryID
	handler := newIndexingTestHandler(tenantdomain.OrganizationRoleAdmin, indexing)
	paged := getSource(t, handler, "/o/main/indexing?after="+httpFailedEntry, false).Body.String()
	assertContains(t, "a later page", paged, `hx-get="/o/main/indexing/progress?after=`+httpFailedEntry+`"`)
	refresh := getSource(t, handler, "/o/main/indexing/progress?after="+httpFailedEntry, true).Body.String()
	assertContains(t, "the refresh", refresh, `id="indexing-actions"`, `id="indexing-failures"`, `hx-swap-oob="true"`, `id="indexing-retry"`, `id="indexing-reindex"`,
		"scan.tiff", "This format is not supported.", "First page")
	if got := indexing.requests[len(indexing.requests)-1].After; got != httpFailedEntry {
		t.Fatalf("the refresh read the page after %q, want the page shown", got)
	}
	if strings.Count(refresh, `hx-swap-oob="true"`) != 2 {
		t.Fatal("the refresh swaps something else than the actions and the failures out of band")
	}
	// The refresh that ends the work shows its failures and the retry, so
	// the screen never stops on a stale list.
	indexing.snapshot.Serving.Pending, indexing.snapshot.Serving.Indexing = 0, 0
	done := getSource(t, handler, "/o/main/indexing/progress", true)
	if done.Code != 286 {
		t.Fatalf("final refresh status = %d", done.Code)
	}
	assertContains(t, "the final refresh", done.Body.String(), `id="indexing-retry"`, "scan.tiff")
}

// A build whose tasks all ended keeps refreshing until the organization
// switches to it.
func TestIndexingRefreshesUntilTheSwitch(t *testing.T) {
	indexing := newFakeIndexing()
	indexing.snapshot = reindex.Snapshot{Progress: reindex.Progress{State: reindex.State{Serving: 1, Building: 2},
		Serving: reindex.Counts{Indexed: 10}, Building: reindex.Counts{Indexed: 10}}, ServingProfile: "bekko-a25m-384-v1", BuildingProfile: "granite-768-v1"}
	handler := newIndexingTestHandler(tenantdomain.OrganizationRoleAdmin, indexing)
	assertContains(t, "a build not switched yet", getSource(t, handler, "/o/main/indexing", false).Body.String(), `hx-trigger="every 5s"`)
	if rec := getSource(t, handler, "/o/main/indexing/progress", true); rec.Code != http.StatusOK {
		t.Fatalf("refresh before the switch status = %d, want 200", rec.Code)
	}
	indexing.snapshot = reindex.Snapshot{Progress: reindex.Progress{State: reindex.State{Serving: 2}, Serving: reindex.Counts{Indexed: 10}}, ServingProfile: "granite-768-v1"}
	if rec := getSource(t, handler, "/o/main/indexing/progress", true); rec.Code != 286 {
		t.Fatalf("refresh after the switch status = %d, want 286", rec.Code)
	}
}
