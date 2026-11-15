package indexsearch

import (
	"context"
	"errors"
	"strings"
	"testing"

	indexing "github.com/beewii/rag/internal/core/indexing/domain"
	search "github.com/beewii/rag/internal/core/search/domain"
)

const (
	tenant       = "0b9f6d1e-5a52-4d0a-9d3e-6f1f0a3c2b10"
	organization = "7c1d2e3f-4a5b-4c6d-8e7f-901a2b3c4d5e"
)

type fakeSearcher struct {
	matches   indexing.Matches
	err       error
	scope     indexing.Scope
	documents []string
	query     string
}

func (f *fakeSearcher) SearchAmong(_ context.Context, scope indexing.Scope, documentIDs []string, query string) (indexing.Matches, error) {
	f.scope, f.documents, f.query = scope, documentIDs, query
	return f.matches, f.err
}

func TestSearchKeywordsMapsMatchesInOrder(t *testing.T) {
	searcher := &fakeSearcher{matches: indexing.Matches{Truncated: true, Documents: []indexing.Match{
		{DocumentID: "e2", Passages: []indexing.PassageText{{Text: "best"}, {Text: "second"}}},
		{DocumentID: "e1"},
	}}}
	adapter, err := New(searcher)
	if err != nil {
		t.Fatal(err)
	}
	scope, _ := search.NewScope(tenant, organization)
	matches, err := adapter.SearchKeywords(context.Background(), scope, []string{"e1", "e2"}, "report")
	if err != nil || len(matches.Documents) != 2 || !matches.Truncated || matches.Documents[0].EntryID != "e2" || strings.Join(matches.Documents[0].Passages, ",") != "best,second" || len(matches.Documents[1].Passages) != 0 {
		t.Fatalf("matches = %+v, %v", matches, err)
	}
	if searcher.scope.OrganizationID() != organization || len(searcher.documents) != 2 || searcher.query != "report" {
		t.Fatalf("searcher got %+v %v %q", searcher.scope, searcher.documents, searcher.query)
	}
}

func TestSearchKeywordsClassifiesErrorsWithoutTheirMessage(t *testing.T) {
	scope, _ := search.NewScope(tenant, organization)
	const secret = "confidential passage"
	storage := errors.Join(indexing.ErrStorageUnavailable, errors.New(secret))
	for given, want := range map[error]error{
		indexing.ErrInvalidSearch:    search.ErrInvalidFilter,
		indexing.ErrTooManyDocuments: search.ErrTooManyEntries,
		indexing.ErrInvalidScope:     search.ErrInvalidScope,
		storage:                      indexing.ErrStorageUnavailable,
	} {
		adapter, _ := New(&fakeSearcher{err: given})
		matches, err := adapter.SearchKeywords(context.Background(), scope, []string{"e1"}, "report")
		if !errors.Is(err, want) || len(matches.Documents) != 0 {
			t.Errorf("%v = %v, %v, want %v", given, matches, err, want)
		} else if strings.Contains(err.Error(), secret) {
			t.Errorf("%v keeps its message: %v", given, err)
		}
	}
	adapter, _ := New(&fakeSearcher{})
	if _, err := adapter.SearchKeywords(context.Background(), search.Scope{}, nil, "report"); !errors.Is(err, search.ErrInvalidScope) {
		t.Fatalf("zero scope = %v", err)
	}
	if _, err := New(nil); err == nil {
		t.Fatal("an adapter without a searcher was built")
	}
}
