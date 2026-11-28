package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/beewii/rag/internal/core/search/domain"
)

const (
	tenant       = "0b9f6d1e-5a52-4d0a-9d3e-6f1f0a3c2b10"
	organization = "7c1d2e3f-4a5b-4c6d-8e7f-901a2b3c4d5e"
	account      = "11111111-2222-4333-8444-555555555555"
	collection   = "21111111-2222-4333-8444-555555555555"
	entry        = "31111111-2222-4333-8444-555555555555"
)

type fakeAccess struct {
	entries, collections []string
	err                  error
	asked                []string
}

func (a *fakeAccess) ReadableCollectionSet(_ context.Context, _ domain.Scope, accountID string) ([]string, error) {
	a.asked = append(a.asked, accountID+"/collections")
	return a.collections, a.err
}

func (a *fakeAccess) ReadableSet(_ context.Context, _ domain.Scope, accountID, collectionID string) ([]string, []string, error) {
	a.asked = append(a.asked, accountID+"/"+collectionID)
	return a.entries, a.collections, a.err
}

type fakeStore struct {
	filtered []string
	gone     string
	calls    []string
	entries  []string
	requests []domain.Request
	limit    int
	stale    bool
	err      error
}

func (s *fakeStore) SearchEntries(_ context.Context, _ domain.Scope, entryIDs, _ []string, request domain.Request, limit int) (domain.Page, error) {
	s.calls, s.entries, s.limit = append(s.calls, "search"), entryIDs, limit
	s.requests = append(s.requests, request)
	if s.stale && request.After != "" {
		return domain.Page{}, domain.ErrStaleCursor
	}
	return domain.Page{Results: []domain.Result{{EntryID: entry}}}, s.err
}

func (s *fakeStore) SearchChoices(context.Context, domain.Scope, []string) (domain.Choices, error) {
	s.calls = append(s.calls, "choices")
	return domain.Choices{Sources: []domain.Source{{ID: entry}}}, s.err
}

func (s *fakeStore) FilterEntries(_ context.Context, _ domain.Scope, entryIDs []string, _ domain.Filter) ([]string, error) {
	s.calls = append(s.calls, "filter")
	if s.filtered != nil {
		return s.filtered, s.err
	}
	return entryIDs, s.err
}

func (s *fakeStore) DescribeEntries(_ context.Context, _ domain.Scope, entryIDs, _ []string) ([]domain.Result, error) {
	s.calls = append(s.calls, "describe")
	var results []domain.Result
	// Described in reverse, and without the entry that left the catalog.
	for i := len(entryIDs) - 1; i >= 0; i-- {
		if entryIDs[i] != s.gone {
			results = append(results, domain.Result{EntryID: entryIDs[i], Name: entryIDs[i]})
		}
	}
	return results, s.err
}

type fakeKeywords struct {
	matches   []domain.Match
	truncated bool
	entries   []string
	asked     int
	err       error
}

func (k *fakeKeywords) SearchKeywords(_ context.Context, _ domain.Scope, entryIDs []string, _ string) (domain.Matches, error) {
	k.asked++
	k.entries = entryIDs
	return domain.Matches{Documents: k.matches, Truncated: k.truncated}, k.err
}

func newCatalog(t *testing.T, access *fakeAccess, store *fakeStore) (*Catalog, domain.Scope) {
	return newCatalogWith(t, access, store, &fakeKeywords{})
}

func newCatalogWith(t *testing.T, access *fakeAccess, store *fakeStore, keywords *fakeKeywords) (*Catalog, domain.Scope) {
	t.Helper()
	catalog, err := New(access, store, keywords)
	if err != nil {
		t.Fatal(err)
	}
	scope, err := domain.NewScope(tenant, organization)
	if err != nil {
		t.Fatal(err)
	}
	return catalog, scope
}

func TestNewNeedsItsSeams(t *testing.T) {
	if _, err := New(nil, &fakeStore{}, &fakeKeywords{}); err == nil {
		t.Fatal("a search without access was built")
	}
	if _, err := New(&fakeAccess{}, nil, &fakeKeywords{}); err == nil {
		t.Fatal("a search without a store was built")
	}
	if _, err := New(&fakeAccess{}, &fakeStore{}, nil); err == nil {
		t.Fatal("a search without a keyword index was built")
	}
}

func TestSearchReadsTheReadableSetOnceAndPassesItToTheStore(t *testing.T) {
	access, store := &fakeAccess{entries: []string{entry}, collections: []string{collection}}, &fakeStore{}
	catalog, scope := newCatalog(t, access, store)
	page, err := catalog.Search(t.Context(), scope, account, domain.Request{Filter: domain.Filter{CollectionID: collection, Contains: " report "}})
	if err != nil || len(page.Results) != 1 {
		t.Fatalf("page = %+v, %v", page, err)
	}
	if len(access.asked) != 1 || access.asked[0] != account+"/"+collection {
		t.Fatalf("access asked %v", access.asked)
	}
	if len(store.entries) != 1 || store.entries[0] != entry || store.limit != domain.PageLength || store.requests[0].Filter.Contains != "report" {
		t.Fatalf("store got %v, limit %d, %+v", store.entries, store.limit, store.requests)
	}
	// Access is read afresh on every search.
	if _, err := catalog.Search(t.Context(), scope, account, domain.Request{}); err != nil || len(access.asked) != 2 {
		t.Fatalf("second search = %v, access asked %v", err, access.asked)
	}
}

func TestSearchOfNothingReadableNeverQueriesTheCatalog(t *testing.T) {
	store := &fakeStore{}
	catalog, scope := newCatalog(t, &fakeAccess{collections: []string{collection}}, store)
	if page, err := catalog.Search(t.Context(), scope, account, domain.Request{}); err != nil || len(page.Results) != 0 || page.Next != "" {
		t.Fatalf("empty set = %+v, %v", page, err)
	}
	empty, _ := newCatalog(t, &fakeAccess{entries: []string{entry}}, store)
	if choices, err := empty.Choices(t.Context(), scope, account); err != nil || len(choices.Sources) != 0 {
		t.Fatalf("empty choices = %+v, %v", choices, err)
	}
	if len(store.calls) != 0 {
		t.Fatalf("the store was queried: %v", store.calls)
	}
}

func TestSearchPassesAccessRefusalsThrough(t *testing.T) {
	for _, refused := range []error{domain.ErrNotFound, domain.ErrTooManyEntries, errors.New("database unavailable")} {
		store := &fakeStore{}
		catalog, scope := newCatalog(t, &fakeAccess{entries: []string{entry}, err: refused}, store)
		if _, err := catalog.Search(t.Context(), scope, account, domain.Request{}); !errors.Is(err, refused) {
			t.Errorf("search with %v = %v", refused, err)
		}
		if _, err := catalog.Choices(t.Context(), scope, account); !errors.Is(err, refused) {
			t.Errorf("choices with %v = %v", refused, err)
		}
		if len(store.calls) != 0 {
			t.Errorf("a refused search queried the store: %v", store.calls)
		}
	}
}

func TestSearchValidatesBeforeReadingAccess(t *testing.T) {
	access := &fakeAccess{entries: []string{entry}}
	catalog, scope := newCatalog(t, access, &fakeStore{})
	const secret = "confidential-marker"
	if _, err := catalog.Search(t.Context(), scope, account, domain.Request{Filter: domain.Filter{SourceID: secret}}); !errors.Is(err, domain.ErrInvalidFilter) || strings.Contains(err.Error(), secret) {
		t.Fatalf("malformed filter = %v", err)
	}
	if _, err := catalog.Search(t.Context(), scope, "account", domain.Request{}); !errors.Is(err, domain.ErrInvalidScope) {
		t.Fatalf("malformed account = %v", err)
	}
	if _, err := catalog.Choices(t.Context(), domain.Scope{}, account); !errors.Is(err, domain.ErrInvalidScope) {
		t.Fatalf("zero scope = %v", err)
	}
	if len(access.asked) != 0 {
		t.Fatalf("access was read for an invalid request: %v", access.asked)
	}
}

func TestAStaleCursorStartsAgainFromTheFirstPage(t *testing.T) {
	store := &fakeStore{stale: true}
	catalog, scope := newCatalog(t, &fakeAccess{entries: []string{entry}}, store)
	if page, err := catalog.Search(t.Context(), scope, account, domain.Request{After: entry}); err != nil || len(page.Results) != 1 {
		t.Fatalf("stale cursor = %+v, %v", page, err)
	}
	if len(store.requests) != 2 || store.requests[1].After != "" {
		t.Fatalf("requests = %+v, want one restart from the first page", store.requests)
	}
}

// Above the bound the member still gets the collections to narrow by: the
// choices read no entry set.
func TestChoicesReadOnlyTheReadableCollections(t *testing.T) {
	access, store := &fakeAccess{collections: []string{collection}, err: nil}, &fakeStore{}
	catalog, scope := newCatalog(t, access, store)
	if choices, err := catalog.Choices(t.Context(), scope, account); err != nil || len(choices.Sources) != 1 {
		t.Fatalf("choices = %+v, %v", choices, err)
	}
	if len(access.asked) != 1 || access.asked[0] != account+"/collections" || store.calls[0] != "choices" {
		t.Fatalf("access asked %v, store %v", access.asked, store.calls)
	}
}

func TestKeywordSearchNarrowsByTheFilterBeforeTheIndex(t *testing.T) {
	access := &fakeAccess{entries: []string{"e1", "e2", "e3"}, collections: []string{collection}}
	store := &fakeStore{filtered: []string{"e2", "e3"}, gone: "e3"}
	keywords := &fakeKeywords{matches: []domain.Match{
		{EntryID: "e3", Passages: []string{"gone"}},
		{EntryID: "e2", Passages: []string{"the annual report", "a second report", "a third report", "a fourth report"}},
	}}
	catalog, scope := newCatalogWith(t, access, store, keywords)
	page, err := catalog.Search(t.Context(), scope, account, domain.Request{Keywords: "report", Filter: domain.Filter{ContentType: "application/pdf"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(access.asked) != 1 || strings.Join(store.calls, ",") != "filter,describe" || strings.Join(keywords.entries, ",") != "e2,e3" {
		t.Fatalf("access %v, store %v, index among %v", access.asked, store.calls, keywords.entries)
	}
	// The order of the index is kept, an entry that left the catalog is
	// dropped, and a result holds at most three snippets, unpaged.
	if len(page.Results) != 1 || page.Results[0].EntryID != "e2" || len(page.Results[0].Snippets) != domain.MaxSnippets || page.Next != "" {
		t.Fatalf("page = %+v", page)
	}
	if snippet := page.Results[0].Snippets[0]; snippet.Text != "the annual report" || len(snippet.Matches) != 1 {
		t.Fatalf("snippet = %+v", snippet)
	}
}

func TestKeywordSearchWithoutFilterOrMatchStopsEarly(t *testing.T) {
	access := &fakeAccess{entries: []string{"e1"}}
	store, keywords := &fakeStore{}, &fakeKeywords{}
	catalog, scope := newCatalogWith(t, access, store, keywords)
	// No filter: the readable set goes to the index as it is.
	if page, err := catalog.Search(t.Context(), scope, account, domain.Request{Keywords: "report"}); err != nil || len(page.Results) != 0 {
		t.Fatalf("no match = %+v, %v", page, err)
	}
	if len(store.calls) != 0 || keywords.asked != 1 || strings.Join(keywords.entries, ",") != "e1" {
		t.Fatalf("store %v, index asked %d among %v", store.calls, keywords.asked, keywords.entries)
	}
	// A filter that leaves nothing never reaches the index.
	store.filtered = []string{}
	if page, err := catalog.Search(t.Context(), scope, account, domain.Request{Keywords: "report", Filter: domain.Filter{Contains: "x"}}); err != nil || len(page.Results) != 0 || keywords.asked != 1 {
		t.Fatalf("an empty narrowed set = %+v, %v, index asked %d", page, err, keywords.asked)
	}
	// Nothing readable reaches neither.
	empty, _ := newCatalogWith(t, &fakeAccess{}, store, keywords)
	if _, err := empty.Search(t.Context(), scope, account, domain.Request{Keywords: "report"}); err != nil || keywords.asked != 1 {
		t.Fatalf("an empty readable set = %v, index asked %d", err, keywords.asked)
	}
	keywords.err = errors.New("index unavailable")
	if _, err := catalog.Search(t.Context(), scope, account, domain.Request{Keywords: "report"}); !errors.Is(err, keywords.err) {
		t.Fatalf("an index failure = %v", err)
	}
}

func TestKeywordSearchReportsTruncation(t *testing.T) {
	access := &fakeAccess{entries: []string{"e1"}}
	keywords := &fakeKeywords{matches: []domain.Match{{EntryID: "e1"}}}
	catalog, scope := newCatalogWith(t, access, &fakeStore{}, keywords)
	if page, err := catalog.Search(t.Context(), scope, account, domain.Request{Keywords: "report"}); err != nil || page.Truncated {
		t.Fatalf("a complete search = %+v, %v", page, err)
	}
	keywords.truncated = true
	if page, err := catalog.Search(t.Context(), scope, account, domain.Request{Keywords: "report"}); err != nil || !page.Truncated {
		t.Fatalf("a truncated search = %+v, %v", page, err)
	}
	// More matches than results is a truncation too.
	keywords.truncated, keywords.matches = false, nil
	for i := range domain.MaxKeywordResults + 1 {
		keywords.matches = append(keywords.matches, domain.Match{EntryID: fmt.Sprintf("e%d", i)})
	}
	if page, err := catalog.Search(t.Context(), scope, account, domain.Request{Keywords: "report"}); err != nil || !page.Truncated || len(page.Results) > domain.MaxKeywordResults {
		t.Fatalf("too many matches = %d results, truncated %v, %v", len(page.Results), page.Truncated, err)
	}
}
