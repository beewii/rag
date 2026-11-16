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

	searchdomain "github.com/beewii/rag/internal/core/search/domain"
	tenantdomain "github.com/beewii/rag/internal/core/tenancy/domain"
)

const (
	httpSearchSource     = "00000000-0000-0000-0000-000000000811"
	httpSearchCollection = "00000000-0000-0000-0000-000000000821"
	httpSearchEntry      = "00000000-0000-0000-0000-000000000831"
)

// fakeSearch stands in for the search service and records its requests.
type fakeSearch struct {
	page      searchdomain.Page
	choices   searchdomain.Choices
	err       error
	choiceErr error
	requests  []searchdomain.Request
	scopes    []searchdomain.Scope
	accounts  []string
	choiced   int
}

func (f *fakeSearch) Search(_ context.Context, scope searchdomain.Scope, account string, request searchdomain.Request) (searchdomain.Page, error) {
	f.requests, f.scopes, f.accounts = append(f.requests, request), append(f.scopes, scope), append(f.accounts, account)
	return f.page, f.err
}

func (f *fakeSearch) Choices(context.Context, searchdomain.Scope, string) (searchdomain.Choices, error) {
	f.choiced++
	return f.choices, f.choiceErr
}

func newFakeSearch() *fakeSearch {
	return &fakeSearch{
		choices: searchdomain.Choices{Sources: []searchdomain.Source{{ID: httpSearchSource, Name: "Archives"}}, Collections: []searchdomain.Collection{{ID: httpSearchCollection, Name: "Contracts"}}},
		page: searchdomain.Page{Results: []searchdomain.Result{{
			EntryID: httpSearchEntry, SourceID: httpSearchSource, SourceName: "Archives", Name: "report.pdf", Path: "legal/report.pdf",
			Collections: []searchdomain.Collection{{ID: httpSearchCollection, Name: "Contracts"}},
		}}, Next: httpSearchEntry},
	}
}

func newSearchTestHandler(role tenantdomain.OrganizationRole, search *fakeSearch, logs *bytes.Buffer) http.Handler {
	auth, tenancy := defaultFakes()
	tenancy.membershipRole = role
	if logs == nil {
		logs = &bytes.Buffer{}
	}
	options := Options{Logger: slog.New(slog.NewTextHandler(logs, nil)), Readiness: fakeReadiness{}, Auth: auth, Tenancy: tenancy, Teams: &fakeTeams{}, BaseURL: "http://app.localhost:8080", SessionTTL: time.Hour, AuthRequestTTL: 10 * time.Minute, AuthHandoffTTL: time.Minute, AuthRateLimitPerClient: 30, AuthRateLimitGlobal: 100, TenantConsoleWrites: true, Development: true}
	if search != nil {
		options.Search = search
	}
	return NewHandler(options)
}

func searchRequest(t *testing.T, handler http.Handler, query url.Values, htmx bool) *httptest.ResponseRecorder {
	t.Helper()
	path := "/o/main/search"
	if len(query) > 0 {
		path += "?" + query.Encode()
	}
	return getSource(t, handler, path, htmx)
}

func TestSearchPageRendersDocumentAndFragment(t *testing.T) {
	search := newFakeSearch()
	handler := newSearchTestHandler(tenantdomain.OrganizationRoleMember, search, nil)
	for name, tc := range map[string]struct {
		query url.Values
		want  []string
	}{
		"initial": {nil, []string{"Enter keywords or a filter", `role="search"`, `name="q"`, `<option value="` + httpSearchSource + `">Archives</option>`, `<option value="` + httpSearchCollection + `">Contracts</option>`, `type="date"`}},
		"catalog": {url.Values{"contains": {"report"}}, []string{"report.pdf", "legal/report.pdf", "Archives", "Contracts", `value="report"`,
			`href="/o/main/search?after=` + httpSearchEntry + `&amp;contains=report"`}},
	} {
		document := searchRequest(t, handler, tc.query, false)
		body := document.Body.String()
		if document.Code != http.StatusOK || !strings.HasPrefix(body, "<!doctype html>") {
			t.Fatalf("%s: document status=%d", name, document.Code)
		}
		for _, fragment := range append(tc.want, `aria-current="page"`, `href="/o/main/search"`, `href="/o/main/"`) {
			if !strings.Contains(body, fragment) {
				t.Errorf("%s lacks %q", name, fragment)
			}
		}
		fragment := searchRequest(t, handler, tc.query, true)
		if fragment.Code != http.StatusOK || strings.Contains(fragment.Body.String(), "<!doctype html>") || !strings.Contains(fragment.Body.String(), "main-content") {
			t.Errorf("%s: fragment status=%d", name, fragment.Code)
		}
	}
	// The initial page searches nothing; results never link anywhere.
	if len(search.requests) != 2 {
		t.Fatalf("searched %d times, want the catalog page and its fragment only", len(search.requests))
	}
	if body := searchRequest(t, handler, url.Values{"contains": {"report"}}, false).Body.String(); strings.Contains(body, `href="legal`) || strings.Contains(body, "/sources/") {
		t.Error("a result links to its document or source")
	}
}

func TestSearchRequestCarriesEveryFilter(t *testing.T) {
	search := newFakeSearch()
	handler := newSearchTestHandler(tenantdomain.OrganizationRoleMember, search, nil)
	query := url.Values{"contains": {"legal"}, "type": {"application/pdf"}, "source": {httpSearchSource}, "collection": {httpSearchCollection},
		"from": {"2026-03-01"}, "to": {"2026-03-31"}, "after": {httpSearchEntry}}
	if rec := searchRequest(t, handler, query, false); rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	request := search.requests[0]
	from, to := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC).Add(-time.Microsecond)
	if request.Filter.Contains != "legal" || request.Filter.ContentType != "application/pdf" || request.Filter.SourceID != httpSearchSource || request.Filter.CollectionID != httpSearchCollection ||
		!request.Filter.ModifiedFrom.Equal(from) || !request.Filter.ModifiedTo.Equal(to) || request.After != httpSearchEntry || request.Keywords != "" {
		t.Fatalf("request = %+v", request)
	}
	if scope := search.scopes[0]; scope.TenantID() != httpTenantID || scope.OrganizationID() != "00000000-0000-0000-0000-000000000102" || search.accounts[0] != httpUserID {
		t.Fatalf("scope = %+v, account %q", scope, search.accounts[0])
	}
	// A keyword search carries no cursor and shows no pager.
	search.page.Next = httpSearchEntry
	body := searchRequest(t, handler, url.Values{"q": {"annual report"}, "after": {httpSearchEntry}}, false).Body.String()
	if last := search.requests[len(search.requests)-1]; last.Keywords != "annual report" || last.After != "" {
		t.Fatalf("keyword request = %+v", last)
	}
	if strings.Contains(body, `id="next-page"`) {
		t.Error("a keyword search has a next page")
	}
}

func TestSearchShowsSnippetsEscapedWithTheirMatchesMarked(t *testing.T) {
	search := newFakeSearch()
	search.page = searchdomain.Page{Results: []searchdomain.Result{{
		EntryID: httpSearchEntry, SourceName: `<script>alert("source")</script>`, Name: `<img src=x onerror=alert(1)>`, Path: "é/<b>path</b>",
		Collections: []searchdomain.Collection{{Name: `<i>col</i>`}},
		Snippets: []searchdomain.Snippet{
			{Text: "L'équipe <b>rapport</b> annuel", Matches: []searchdomain.Span{{Start: 2, End: 8}, {Start: 12, End: 19}}},
			{Text: "plain text", Matches: []searchdomain.Span{{Start: 5, End: 99}}},
		},
	}}}
	body := searchRequest(t, newSearchTestHandler(tenantdomain.OrganizationRoleMember, search, nil), url.Values{"q": {"équipe rapport"}}, false).Body.String()
	for _, want := range []string{"L&#39;<mark class=\"" + snippetMark + "\">équipe</mark> &lt;b&gt;<mark class=\"" + snippetMark + "\">rapport</mark>&lt;/b&gt; annuel", "plain text"} {
		if !strings.Contains(body, want) {
			t.Errorf("body lacks %q", want)
		}
	}
	for _, raw := range []string{`<script>alert(`, `<img src=x`, `<b>path</b>`, `<i>col</i>`, `<b>rapport`} {
		if strings.Contains(body, raw) {
			t.Errorf("body renders %q unescaped", raw)
		}
	}
	// A span out of range is skipped, never trusted.
	if strings.Contains(body, `<mark class="font-bold">text</mark>`) {
		t.Error("an out-of-range span was marked")
	}
}

func TestSearchShowsItsStates(t *testing.T) {
	for name, tc := range map[string]struct {
		query  url.Values
		page   searchdomain.Page
		err    error
		status int
		want   string
	}{
		"no result":   {url.Values{"q": {"invoice"}}, searchdomain.Page{}, nil, http.StatusOK, "No document you may read matches this search."},
		"limited":     {url.Values{"q": {"report"}}, searchdomain.Page{Results: make([]searchdomain.Result, 3), Truncated: true}, nil, http.StatusOK, "Other documents may match."},
		"invalid":     {url.Values{"q": {"report"}}, searchdomain.Page{}, searchdomain.ErrInvalidFilter, http.StatusBadRequest, "Check the search"},
		"bad date":    {url.Values{"from": {"yesterday"}}, searchdomain.Page{}, nil, http.StatusBadRequest, "Check the search"},
		"too many":    {url.Values{"q": {"report"}}, searchdomain.Page{}, searchdomain.ErrTooManyEntries, http.StatusUnprocessableEntity, "Choose one collection to search it."},
		"unreadable":  {url.Values{"collection": {httpSearchCollection}}, searchdomain.Page{}, searchdomain.ErrNotFound, http.StatusNotFound, ""},
		"unavailable": {url.Values{"q": {"report"}}, searchdomain.Page{}, errors.New("index unavailable"), http.StatusInternalServerError, ""},
	} {
		search := newFakeSearch()
		search.page, search.err = tc.page, tc.err
		handler := newSearchTestHandler(tenantdomain.OrganizationRoleMember, search, nil)
		for _, htmx := range []bool{false, true} {
			rec := searchRequest(t, handler, tc.query, htmx)
			if rec.Code != tc.status || !strings.Contains(rec.Body.String(), tc.want) {
				t.Errorf("%s (htmx %v): status=%d", name, htmx, rec.Code)
			}
		}
		// The bound error keeps the collections to narrow by, and keeps
		// the typed values.
		if tc.err == searchdomain.ErrTooManyEntries {
			body := searchRequest(t, handler, tc.query, false).Body.String()
			if !strings.Contains(body, `<option value="`+httpSearchCollection+`">Contracts</option>`) || !strings.Contains(body, `value="report"`) || !strings.Contains(body, `aria-describedby="search-error"`) {
				t.Errorf("%s lacks its collection choices or values", name)
			}
		}
	}
	// A date that does not parse never reaches the service.
	search := newFakeSearch()
	searchRequest(t, newSearchTestHandler(tenantdomain.OrganizationRoleMember, search, nil), url.Values{"to": {"2026-13-40"}}, false)
	if len(search.requests) != 0 {
		t.Fatalf("an invalid date was searched: %+v", search.requests)
	}
}

func TestSearchIsOpenToEveryMemberOnly(t *testing.T) {
	for _, role := range []tenantdomain.OrganizationRole{tenantdomain.OrganizationRoleMember, tenantdomain.OrganizationRoleAdmin, tenantdomain.OrganizationRoleOwner} {
		handler := newSearchTestHandler(role, newFakeSearch(), nil)
		if rec := searchRequest(t, handler, nil, false); rec.Code != http.StatusOK {
			t.Errorf("%s status = %d", role, rec.Code)
		}
		if body := getSource(t, handler, "/o/main/", false).Body.String(); !strings.Contains(body, `href="/o/main/search"`) {
			t.Errorf("%s does not see the Search item", role)
		}
	}
	search := newFakeSearch()
	handler := newSearchTestHandler(tenantdomain.OrganizationRoleMember, search, nil)
	if rec := getSource(t, handler, "/o/other/search?q=report", false); rec.Code != http.StatusNotFound {
		t.Errorf("another organization status = %d", rec.Code)
	}
	req := httptest.NewRequest(http.MethodGet, "http://demo.localhost/o/main/search?q=report", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther && rec.Code != http.StatusFound {
		t.Errorf("signed out status = %d, want a redirect to sign in", rec.Code)
	}
	if len(search.requests) != 0 || search.choiced != 0 {
		t.Fatalf("a refused request reached the service: %d searches, %d choices", len(search.requests), search.choiced)
	}
	unwired := newSearchTestHandler(tenantdomain.OrganizationRoleMember, nil, nil)
	if rec := searchRequest(t, unwired, nil, false); rec.Code != http.StatusNotFound {
		t.Errorf("unwired search status = %d", rec.Code)
	}
	if body := getSource(t, unwired, "/o/main/", false).Body.String(); strings.Contains(body, `href="/o/main/search"`) {
		t.Error("the Search item is shown without the search service")
	}
}

func TestSearchLogsNoKeywordsOrContent(t *testing.T) {
	const secret = "confidential-keyword"
	for name, search := range map[string]*fakeSearch{
		"search":  {err: errors.New("failed on " + secret)},
		"choices": {choiceErr: errors.New("failed on " + secret)},
	} {
		logs := &bytes.Buffer{}
		rec := searchRequest(t, newSearchTestHandler(tenantdomain.OrganizationRoleMember, search, logs), url.Values{"q": {secret}, "contains": {secret}}, false)
		if rec.Code != http.StatusInternalServerError || !strings.Contains(logs.String(), "organization_id=") {
			t.Errorf("%s: status=%d log=%q", name, rec.Code, logs.String())
		}
		if strings.Contains(logs.String(), secret) || strings.Contains(rec.Body.String(), secret) {
			t.Errorf("%s exposes the keywords: %q", name, logs.String())
		}
	}
}

// The notice follows what the core reports, never the length of the page.
func TestSearchLimitedNoticeFollowsTheCore(t *testing.T) {
	search := newFakeSearch()
	search.page = searchdomain.Page{Results: make([]searchdomain.Result, searchdomain.MaxKeywordResults)}
	if body := searchRequest(t, newSearchTestHandler(tenantdomain.OrganizationRoleMember, search, nil), url.Values{"q": {"report"}}, false).Body.String(); strings.Contains(body, "Other documents may match.") {
		t.Error("exactly 20 complete results show the limited notice")
	}
}

// White space alone is no keyword: the search is a paged catalog search.
func TestSearchTreatsBlankKeywordsAsACatalogSearch(t *testing.T) {
	search := newFakeSearch()
	search.page.Truncated = true
	body := searchRequest(t, newSearchTestHandler(tenantdomain.OrganizationRoleMember, search, nil), url.Values{"q": {"   "}, "contains": {"legal"}, "after": {httpSearchEntry}}, false).Body.String()
	if request := search.requests[0]; request.Keywords != "" || request.After != httpSearchEntry {
		t.Fatalf("request = %+v, want a catalog search with its cursor", request)
	}
	if !strings.Contains(body, `id="next-page"`) || strings.Contains(body, "Other documents may match.") {
		t.Error("a blank keyword search lost its pager or shows the limited notice")
	}
}

// snippetMark is the class of a matched span: the Pollen highlight.
const snippetMark = "rounded-[3px] bg-highlight px-0.5 font-medium text-highlight-foreground"
