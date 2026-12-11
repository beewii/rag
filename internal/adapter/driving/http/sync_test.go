package httpadapter

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"golang.org/x/text/language"

	"github.com/beewii/rag/internal/core/sources/catalog"
	sourcedomain "github.com/beewii/rag/internal/core/sources/domain"
	"github.com/beewii/rag/internal/core/sources/synchronization"
	tenantdomain "github.com/beewii/rag/internal/core/tenancy/domain"
	"github.com/beewii/rag/internal/i18n"
)

const (
	httpEntryID   = "00000000-0000-0000-0000-000000000401"
	httpRunID     = "00000000-0000-0000-0000-000000000501"
	httpFailedRun = "00000000-0000-0000-0000-000000000502"
	// providerMessage stands for what a provider may answer: no page may show
	// it, and no run holds it.
	providerMessage = "AccessDenied: bucket contracts refused"
)

var syncStarted = time.Date(2026, 11, 13, 8, 0, 0, 0, time.UTC)

// fakeSync stands in for the synchronization console and records the
// requests it receives.
type fakeSync struct {
	entries   []catalog.Entry
	next      string
	runs      []synchronization.RunRecord
	catalogs  []catalog.ListRequest
	histories []synchronization.RunListRequest
	scopes    []sourcedomain.Scope
	triggered []string
	stale     bool
	err       error
}

func newFakeSync() *fakeSync {
	return &fakeSync{
		entries: []catalog.Entry{{ID: httpEntryID, SourceID: httpSourceID, ProviderID: "2026/q4/contract-ada.pdf", Name: "contract-ada.pdf", Path: "q4/contract-ada.pdf",
			Size: 2_621_440, ContentType: "application/pdf", ModifiedAt: syncStarted.Add(-time.Hour), State: catalog.ContentChanged, Missed: true}},
		runs: []synchronization.RunRecord{
			{ID: httpRunID, SourceID: httpSourceID, Trigger: synchronization.TriggerManual, Mode: synchronization.ModeChanges, State: synchronization.RunSucceeded, StartedAt: syncStarted, HeartbeatAt: syncStarted.Add(time.Minute),
				EndedAt: syncStarted.Add(95 * time.Second), Counters: synchronization.Counters{Seen: 1204, New: 3, Changed: 2, Unchanged: 1199, NewlyMissed: 1, Removed: 4}},
			{ID: httpFailedRun, SourceID: httpSourceID, Trigger: synchronization.TriggerScheduled, Mode: synchronization.ModeDiscovery, State: synchronization.RunFailed, Reason: synchronization.ReasonPermissionMissing,
				StartedAt: syncStarted.Add(-time.Hour), HeartbeatAt: syncStarted.Add(-time.Hour), EndedAt: syncStarted.Add(-time.Hour + 4*time.Second)},
		},
	}
}

func (f *fakeSync) Catalog(_ context.Context, scope sourcedomain.Scope, _ string, request catalog.ListRequest) (catalog.Page, error) {
	f.catalogs, f.scopes = append(f.catalogs, request), append(f.scopes, scope)
	if f.stale && request.After != "" {
		return catalog.Page{}, catalog.ErrStaleCursor
	}
	return catalog.Page{Entries: f.entries, Next: f.next}, f.err
}

func (f *fakeSync) History(_ context.Context, scope sourcedomain.Scope, _ string, request synchronization.RunListRequest) (synchronization.RunPage, error) {
	f.histories, f.scopes = append(f.histories, request), append(f.scopes, scope)
	if f.stale && request.After != "" {
		return synchronization.RunPage{}, catalog.ErrStaleCursor
	}
	return synchronization.RunPage{Runs: f.runs, Next: f.next}, f.err
}

func (f *fakeSync) Run(_ context.Context, scope sourcedomain.Scope, _, runID string) (synchronization.RunRecord, error) {
	f.scopes = append(f.scopes, scope)
	for _, run := range f.runs {
		if run.ID == runID {
			return run, nil
		}
	}
	return synchronization.RunRecord{}, sourcedomain.ErrNotFound
}

func (f *fakeSync) Synchronize(_ context.Context, scope sourcedomain.Scope, sourceID string) error {
	f.scopes, f.triggered = append(f.scopes, scope), append(f.triggered, sourceID)
	return f.err
}

func newSyncTestHandler(role tenantdomain.OrganizationRole, sources *fakeSources, sync *fakeSync) http.Handler {
	auth, tenancy := defaultFakes()
	tenancy.membershipRole = role
	options := Options{Logger: slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)), Readiness: fakeReadiness{}, Auth: auth, Tenancy: tenancy, Teams: &fakeTeams{}, Sources: sources, BaseURL: "http://app.localhost:8080",
		SessionTTL: time.Hour, AuthRequestTTL: 10 * time.Minute, AuthHandoffTTL: time.Minute, AuthRateLimitPerClient: 30, AuthRateLimitGlobal: 100, TenantConsoleWrites: true, Development: true}
	if sync != nil {
		options.Sync = sync
	}
	return NewHandler(options)
}

func TestSyncScreensRenderDocumentAndFragment(t *testing.T) {
	sources, sync := newFakeSources(), newFakeSync()
	handler := newSyncTestHandler(tenantdomain.OrganizationRoleAdmin, sources, sync)
	item := "/o/main/sources/" + httpSourceID
	for path, want := range map[string][]string{
		item + "/catalog": {"Catalog", "contract-ada.pdf", "q4/contract-ada.pdf", "2.5 MB", "application/pdf", "Changed", "Missed by the last discovery",
			`name="state"`, `name="missed"`, `datetime="2026-11-13T07:00:00Z"`, "Documents of Contracts", `href="` + item + `"`},
		item + "/runs": {"Sync runs", `href="` + item + `/runs/` + httpRunID + `"`, "Manual", "Scheduled", "Reading", "Reported changes", "Complete discovery", "Succeeded", "Failed", "1 min 35 s", "4 s", "1,204",
			"Permission missing", "None", `action="` + item + `/sync"`, "Synchronize now"},
		item + "/runs/" + httpRunID:     {"Sync run", "Manual", "Reading", "Reported changes", "2026-11-13 08:00 UTC", "2026-11-13 08:01 UTC", "1 min 35 s", "Seen", "1,204", "1,199", "Newly missed", "Removed", `href="` + item + `/runs"`},
		item + "/runs/" + httpFailedRun: {"This run failed: Permission missing.", "Scheduled", "Complete discovery"},
		item:                            {"Synchronization", `href="` + item + `/catalog"`, `href="` + item + `/runs"`, `action="` + item + `/sync"`},
	} {
		document := getSource(t, handler, path, false)
		body := document.Body.String()
		if document.Code != http.StatusOK || !strings.HasPrefix(body, "<!doctype html>") {
			t.Fatalf("GET %s document status=%d", path, document.Code)
		}
		for _, fragment := range append(want, `aria-current="page"`) {
			if !strings.Contains(body, fragment) {
				t.Errorf("GET %s lacks %q", path, fragment)
			}
		}
		if strings.Contains(body, providerMessage) || strings.Contains(body, "2026/q4/contract-ada.pdf") {
			t.Errorf("GET %s shows a provider message or identifier", path)
		}
		fragment := getSource(t, handler, path, true)
		if fragment.Code != http.StatusOK || strings.Contains(fragment.Body.String(), "<!doctype html>") || !strings.Contains(fragment.Body.String(), "main-content") {
			t.Errorf("GET %s fragment status=%d", path, fragment.Code)
		}
	}
	for _, scope := range sync.scopes {
		if scope.TenantID() != httpTenantID || scope.OrganizationID() != httpOrganizationID {
			t.Fatalf("scope = %+v, want the resolved organization", scope)
		}
	}
	if sync.catalogs[0].Limit != catalogPageLength || sync.histories[0].Limit != runPageLength {
		t.Fatalf("page lengths = %d, %d", sync.catalogs[0].Limit, sync.histories[0].Limit)
	}
}

func TestCatalogShowsTheExtractionOfEachDocument(t *testing.T) {
	sources, sync := newFakeSources(), newFakeSync()
	base := sync.entries[0]
	outcomes := []catalog.Extraction{
		{State: catalog.ExtractionPending},
		{State: catalog.ExtractionExtracted},
		{State: catalog.ExtractionExtracted, OCR: true},
		{State: catalog.ExtractionUnsupported, Reason: catalog.ReasonUnsupportedFormat},
		{State: catalog.ExtractionFailed, Reason: catalog.ReasonOCRUnavailable},
	}
	sync.entries = nil
	for _, outcome := range outcomes {
		entry := base
		entry.Extraction = outcome
		sync.entries = append(sync.entries, entry)
	}
	handler := newSyncTestHandler(tenantdomain.OrganizationRoleAdmin, sources, sync)
	path := "/o/main/sources/" + httpSourceID + "/catalog"
	want := []string{"<th", ">Extraction<", ">Pending<", ">Text extracted<", ">Unsupported<", ">Failed<",
		`<span aria-hidden="true">OCR</span>`, `<span class="sr-only">Text read by OCR</span>`,
		"This format is not supported.", "The document needs OCR, which this deployment does not provide."}
	for _, htmx := range []bool{false, true} {
		body := getSource(t, handler, path, htmx).Body.String()
		for _, fragment := range want {
			if !strings.Contains(body, fragment) {
				t.Errorf("GET %s (htmx=%t) lacks %q", path, htmx, fragment)
			}
		}
		if got := strings.Count(body, "Text read by OCR"); got != 1 {
			t.Errorf("GET %s (htmx=%t) labels OCR %d times, want once", path, htmx, got)
		}
	}
}

func TestSyncScreensShowTheirEmptyStates(t *testing.T) {
	sources, sync := newFakeSources(), newFakeSync()
	sync.entries, sync.runs = nil, nil
	handler := newSyncTestHandler(tenantdomain.OrganizationRoleAdmin, sources, sync)
	item := "/o/main/sources/" + httpSourceID
	for path, want := range map[string]string{
		item + "/catalog":                        "The catalog fills in at the first synchronization",
		item + "/catalog?state=failed&missed=no": "No document matches this filter.",
		item + "/runs":                           "No run yet.",
	} {
		if body := getSource(t, handler, path, false).Body.String(); !strings.Contains(body, want) {
			t.Errorf("GET %s lacks its empty state %q", path, want)
		}
	}
	if body := getSource(t, handler, item+"/catalog", false).Body.String(); strings.Contains(body, "Next page") || strings.Contains(body, "First page") {
		t.Error("a single page shows a pager")
	}
}

func TestCatalogFiltersAndPagesAreCarriedToTheConsole(t *testing.T) {
	sources, sync := newFakeSources(), newFakeSync()
	sync.next = httpEntryID
	handler := newSyncTestHandler(tenantdomain.OrganizationRoleAdmin, sources, sync)
	item := "/o/main/sources/" + httpSourceID
	body := getSource(t, handler, item+"/catalog?state=changed&missed=yes&after="+httpRunID, false).Body.String()
	request := sync.catalogs[0]
	if request.After != httpRunID || request.Filter.State == nil || *request.Filter.State != catalog.ContentChanged || request.Filter.Missed == nil || !*request.Filter.Missed {
		t.Fatalf("request = %+v", request)
	}
	for _, want := range []string{`href="` + item + `/catalog?state=changed&amp;missed=yes&amp;after=` + httpEntryID + `"`, `href="` + item + `/catalog?state=changed&amp;missed=yes"`,
		`<option value="changed" selected>`, `<option value="yes" selected>`} {
		if !strings.Contains(body, want) {
			t.Errorf("filtered page lacks %q", want)
		}
	}
	for _, query := range []string{"state=lost", "missed=maybe", "after=not-a-uuid"} {
		sync.err = nil
		if query == "after=not-a-uuid" {
			sync.err = catalog.ErrInvalidEntry
		}
		if rec := getSource(t, handler, item+"/catalog?"+query, false); rec.Code != http.StatusBadRequest {
			t.Errorf("catalog?%s status = %d, want 400", query, rec.Code)
		}
	}
}

func TestAStaleCursorShowsTheFirstPageAgain(t *testing.T) {
	sources, sync := newFakeSources(), newFakeSync()
	sync.stale = true
	handler := newSyncTestHandler(tenantdomain.OrganizationRoleAdmin, sources, sync)
	item := "/o/main/sources/" + httpSourceID
	for _, path := range []string{item + "/catalog?after=" + httpEntryID, item + "/runs?after=" + httpRunID} {
		rec := getSource(t, handler, path, false)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "it starts again from the first page") {
			t.Errorf("GET %s status=%d without the restart notice", path, rec.Code)
		}
	}
	if len(sync.catalogs) != 2 || sync.catalogs[1].After != "" || len(sync.histories) != 2 || sync.histories[1].After != "" {
		t.Fatalf("catalog requests = %+v, history requests = %+v", sync.catalogs, sync.histories)
	}
}

func TestSynchronizeNowRedirectsToTheRuns(t *testing.T) {
	sources, sync := newFakeSources(), newFakeSync()
	handler := newSyncTestHandler(tenantdomain.OrganizationRoleAdmin, sources, sync)
	item := "/o/main/sources/" + httpSourceID
	rec := postSource(t, handler, item+"/sync", url.Values{})
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != item+"/runs?requested=1" || len(sync.triggered) != 1 || sync.triggered[0] != httpSourceID {
		t.Fatalf("POST sync status=%d location=%q triggered=%v", rec.Code, rec.Header().Get("Location"), sync.triggered)
	}
	if body := getSource(t, handler, item+"/runs?requested=1", false).Body.String(); !strings.Contains(body, "Synchronization requested.") {
		t.Error("the runs screen does not confirm the request")
	}

	// A disabled source offers no synchronization.
	disabled := "/o/main/sources/" + httpSMBSourceID
	for _, path := range []string{disabled, disabled + "/runs"} {
		body := getSource(t, handler, path, false).Body.String()
		if strings.Contains(body, `action="`+disabled+`/sync"`) || !strings.Contains(body, "A disabled source is not synchronized.") {
			t.Errorf("GET %s offers a synchronization of a disabled source", path)
		}
	}

	// A direct request for a disabled source is refused on its page.
	sync.err = synchronization.ErrInactive
	rec = postSource(t, handler, disabled+"/sync", url.Values{})
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "it cannot be synchronized") || strings.Contains(rec.Header().Get("Location"), "requested") {
		t.Fatalf("POST sync of a disabled source status=%d location=%q", rec.Code, rec.Header().Get("Location"))
	}

	// A refusal of the console shows on the page of the source.
	sync.err = sourcedomain.ErrOwnerDeleted
	rec = postSource(t, handler, item+"/sync", url.Values{})
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "This organization is being deleted") {
		t.Fatalf("refused POST sync status=%d", rec.Code)
	}
	if rec := formRequest(t, handler, item+"/sync", ""); rec.Code != http.StatusSeeOther && rec.Code != http.StatusConflict {
		t.Fatalf("POST sync without a body status=%d", rec.Code)
	}
}

func TestSyncRoutesRefuseAMemberAndUnknownTargets(t *testing.T) {
	sources, sync := newFakeSources(), newFakeSync()
	item := "/o/main/sources/" + httpSourceID
	routes := []struct{ method, path string }{
		{http.MethodGet, item + "/catalog"}, {http.MethodGet, item + "/runs"}, {http.MethodGet, item + "/runs/" + httpRunID}, {http.MethodPost, item + "/sync"},
	}
	member := newSyncTestHandler(tenantdomain.OrganizationRoleMember, sources, sync)
	for _, route := range routes {
		var rec *httptest.ResponseRecorder
		if route.method == http.MethodGet {
			rec = getSource(t, member, route.path, false)
		} else {
			rec = postSource(t, member, route.path, url.Values{})
		}
		if rec.Code != http.StatusForbidden {
			t.Errorf("member %s %s status = %d, want 403", route.method, route.path, rec.Code)
		}
	}
	if len(sync.scopes) != 0 || len(sources.calls) != 0 {
		t.Fatalf("a member reached the console: %d calls", len(sync.scopes))
	}

	admin := newSyncTestHandler(tenantdomain.OrganizationRoleAdmin, sources, sync)
	unknown := "/o/main/sources/00000000-0000-0000-0000-000000000999"
	for _, path := range []string{unknown + "/catalog", unknown + "/runs", item + "/runs/00000000-0000-0000-0000-000000000999", item + "/runs/not-a-run", "/o/main/sources/not-an-id/runs"} {
		if rec := getSource(t, admin, path, false); rec.Code != http.StatusNotFound {
			t.Errorf("GET %s status = %d, want 404", path, rec.Code)
		}
	}

	// Without a console the screens do not exist and the source page does
	// not link to them.
	unwired := newSyncTestHandler(tenantdomain.OrganizationRoleAdmin, sources, nil)
	if rec := getSource(t, unwired, item+"/runs", false); rec.Code != http.StatusNotFound {
		t.Errorf("unwired runs status = %d, want 404", rec.Code)
	}
	if body := getSource(t, unwired, item, false).Body.String(); strings.Contains(body, item+"/runs") {
		t.Error("an unwired source page links to its runs")
	}
}

func TestSyncFormatsSizesAndDurations(t *testing.T) {
	ctx := englishContext(t)
	for bytes, want := range map[int64]string{0: "0 B", 1023: "1,023 B", 1536: "1.5 KB", 5 << 30: "5.0 GB"} {
		if got := size(ctx, bytes); got != want {
			t.Errorf("size(%d) = %q, want %q", bytes, got, want)
		}
	}
	for d, want := range map[time.Duration]string{-time.Second: "0 s", 59 * time.Second: "59 s", 61 * time.Second: "1 min 1 s", 3*time.Hour + 5*time.Minute: "3 h 5 min"} {
		if got := duration(ctx, d); got != want {
			t.Errorf("duration(%v) = %q, want %q", d, got, want)
		}
	}
}

// localeContext carries the catalog of a language, as a request does.
func localeContext(t *testing.T, tag language.Tag) context.Context {
	t.Helper()
	bundle, err := i18n.Load()
	if err != nil {
		t.Fatal(err)
	}
	return context.WithValue(context.Background(), localeKey, localization{tag: tag, printer: bundle.Printer(tag), bundle: bundle})
}

func englishContext(t *testing.T) context.Context { return localeContext(t, language.English) }

func TestSyncSizesFollowTheLocale(t *testing.T) {
	if got := size(localeContext(t, language.French), 1536); got != "1,5 Ko" {
		t.Fatalf("French size = %q, want 1,5 Ko", got)
	}
}
