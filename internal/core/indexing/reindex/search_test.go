package reindex

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/beewii/rag/internal/core/indexing/domain"
)

const (
	reader     = "11111111-2222-4333-8444-555555555555"
	collection = "21111111-2222-4333-8444-555555555555"
)

type fakeAccess struct {
	documents []string
	err       error
	asked     []string
}

func (a *fakeAccess) ReadableDocuments(_ context.Context, _ domain.Scope, accountID, collectionID string) ([]string, error) {
	a.asked = append(a.asked, accountID+"/"+collectionID)
	return a.documents, a.err
}

func newSearcher(t *testing.T, store *fakeStore, index *searchIndex, access *fakeAccess) *Searcher {
	t.Helper()
	searcher, err := NewSearcher(store, index, access, nil, []domain.Profile{profile(1), profile(2)})
	if err != nil {
		t.Fatal(err)
	}
	return searcher
}

func TestSearchReadsTheServedProfileAmongReadableDocuments(t *testing.T) {
	store, index, access := &fakeStore{serving: 1}, &searchIndex{}, &fakeAccess{documents: []string{"doc-a", "doc-b"}}
	searcher := newSearcher(t, store, index, access)
	target := scope(t, "a1111111-2222-4333-8444-555555555555")
	if _, err := searcher.Search(context.Background(), target, reader, collection, "query", 10); err != nil {
		t.Fatal(err)
	}
	store.serving = 2
	if _, err := searcher.Search(context.Background(), target, reader, "", "query", 10); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(index.searched) != "[1 2]" || fmt.Sprint(index.documents) != "[doc-a doc-b]" {
		t.Fatalf("searched %v among %v, want the served profile each time, filtered", index.searched, index.documents)
	}
	if fmt.Sprint(access.asked) != "["+reader+"/"+collection+" "+reader+"/]" {
		t.Fatalf("access asked %v", access.asked)
	}
	store.serving = 9
	if _, err := searcher.Search(context.Background(), target, reader, "", "query", 10); !errors.Is(err, ErrUnknownProfile) {
		t.Fatalf("search of an unknown profile = %v", err)
	}
}

func TestSearchOfNothingReadableNeverAsksTheIndex(t *testing.T) {
	store, index := &fakeStore{serving: 1}, &searchIndex{}
	target := scope(t, "a1111111-2222-4333-8444-555555555555")
	searcher := newSearcher(t, store, index, &fakeAccess{})
	if results, err := searcher.Search(context.Background(), target, reader, "", "query", 10); err != nil || results != nil {
		t.Fatalf("empty access = %v, %v", results, err)
	}
	for _, refused := range []error{domain.ErrUnknownCollection, domain.ErrTooManyDocuments, errors.New("database unavailable")} {
		searcher := newSearcher(t, store, index, &fakeAccess{documents: []string{"doc-a"}, err: refused})
		if _, err := searcher.Search(context.Background(), target, reader, collection, "query", 10); !errors.Is(err, refused) {
			t.Errorf("access %v = %v", refused, err)
		}
	}
	if len(index.searched) != 0 || len(store.calls) != 0 {
		t.Fatalf("the index was asked %v, the store %v", index.searched, store.calls)
	}
	// A malformed search is refused before access is read.
	access := &fakeAccess{documents: []string{"doc-a"}}
	if _, err := newSearcher(t, store, index, access).Search(context.Background(), target, reader, "", " ", 10); !errors.Is(err, domain.ErrInvalidSearch) || len(access.asked) != 0 {
		t.Fatalf("blank query = %v, access asked %v", err, access.asked)
	}
}

func TestNewSearcherNeedsItsSeams(t *testing.T) {
	if _, err := NewSearcher(&fakeStore{}, &searchIndex{}, nil, nil, nil); err == nil {
		t.Fatal("a searcher without access was built")
	}
}

func TestSearchAmongReadsTheBestPassagesOfTheBestDocuments(t *testing.T) {
	store, index, access := &fakeStore{serving: 2}, &searchIndex{}, &fakeAccess{}
	for i := range domain.MaxMatchDocuments + 2 {
		index.results = append(index.results, domain.SearchResult{DocumentID: fmt.Sprintf("doc-%02d", i), PassageIDs: []string{"p1", "p2", "p3", "p4"}})
	}
	index.texts = []domain.PassageText{
		{PassageRef: domain.PassageRef{DocumentID: "doc-00", PassageID: "p2"}, Text: "second"},
		{PassageRef: domain.PassageRef{DocumentID: "doc-00", PassageID: "p1"}, Text: "first"},
		{PassageRef: domain.PassageRef{DocumentID: "doc-01", PassageID: "p9"}, Text: "never asked"},
	}
	searcher := newSearcher(t, store, index, access)
	target := scope(t, "a1111111-2222-4333-8444-555555555555")
	found, err := searcher.SearchAmong(context.Background(), target, []string{"doc-00", "doc-01"}, "query")
	if err != nil {
		t.Fatal(err)
	}
	matches := found.Documents
	if !found.Truncated {
		t.Fatal("a search of more documents than it returns is not truncated")
	}
	if len(matches) != domain.MaxMatchDocuments || matches[0].DocumentID != "doc-00" || matches[19].DocumentID != "doc-19" {
		t.Fatalf("matches = %d, first %q", len(matches), matches[0].DocumentID)
	}
	// Passages keep the order of the search, and a passage the read did not
	// return, or that was not asked for, is left out.
	if len(matches[0].Passages) != 2 || matches[0].Passages[0].Text != "first" || matches[0].Passages[1].Text != "second" || len(matches[1].Passages) != 0 {
		t.Fatalf("passages = %+v / %+v", matches[0].Passages, matches[1].Passages)
	}
	if len(index.readRef) != domain.MaxMatchDocuments*domain.MaxMatchPassages || index.readRef[3].PassageID != "p1" {
		t.Fatalf("read %d passages, %+v", len(index.readRef), index.readRef[:4])
	}
	// One profile for the search and the read, the documents as given, and
	// no access read.
	if fmt.Sprint(index.searched) != "[2]" || fmt.Sprint(index.read) != "[2]" || index.limit != domain.MaxSearchLimit || len(index.documents) != 2 || len(access.asked) != 0 {
		t.Fatalf("searched %v, read %v, limit %d, documents %v, access %v", index.searched, index.read, index.limit, index.documents, access.asked)
	}
}

func TestSearchAmongNothingAsksNothing(t *testing.T) {
	store, index := &fakeStore{serving: 1}, &searchIndex{}
	searcher := newSearcher(t, store, index, &fakeAccess{})
	target := scope(t, "a1111111-2222-4333-8444-555555555555")
	if matches, err := searcher.SearchAmong(context.Background(), target, nil, "query"); err != nil || matches.Documents != nil || matches.Truncated {
		t.Fatalf("no documents = %v, %v", matches, err)
	}
	if matches, err := searcher.SearchAmong(context.Background(), target, []string{"doc"}, "query"); err != nil || matches.Documents != nil || matches.Truncated {
		t.Fatalf("no result = %v, %v", matches, err)
	}
	if len(index.read) != 0 {
		t.Fatal("passages were read without a result")
	}
	if _, err := searcher.SearchAmong(context.Background(), target, []string{"doc"}, `"" |`); !errors.Is(err, domain.ErrInvalidSearch) {
		t.Fatalf("a query of separators = %v", err)
	}
	if len(index.searched) != 1 || len(store.calls) != 0 {
		t.Fatalf("searched %v, store %v", index.searched, store.calls)
	}
}

func TestSearchAmongIsCompleteBelowItsLimits(t *testing.T) {
	store, index := &fakeStore{serving: 1}, &searchIndex{results: []domain.SearchResult{{DocumentID: "doc", PassageIDs: []string{"p1"}}}}
	index.texts = []domain.PassageText{{PassageRef: domain.PassageRef{DocumentID: "doc", PassageID: "p1"}, Text: "text"}}
	found, err := newSearcher(t, store, index, &fakeAccess{}).SearchAmong(context.Background(), scope(t, "a1111111-2222-4333-8444-555555555555"), []string{"doc"}, "query")
	if err != nil || len(found.Documents) != 1 || found.Truncated {
		t.Fatalf("a complete search = %+v, %v", found, err)
	}
	// A search that fills its passage limit may have left documents out.
	index.results = []domain.SearchResult{{DocumentID: "doc", PassageIDs: make([]string, domain.MaxSearchLimit)}}
	if found, err := newSearcher(t, store, index, &fakeAccess{}).SearchAmong(context.Background(), scope(t, "a1111111-2222-4333-8444-555555555555"), []string{"doc"}, "query"); err != nil || !found.Truncated {
		t.Fatalf("a full passage limit = %+v, %v", found, err)
	}
}
