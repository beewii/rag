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
	searcher, err := NewSearcher(store, index, access, []domain.Profile{profile(1), profile(2)})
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
	if _, err := NewSearcher(&fakeStore{}, &searchIndex{}, nil, nil); err == nil {
		t.Fatal("a searcher without access was built")
	}
}
