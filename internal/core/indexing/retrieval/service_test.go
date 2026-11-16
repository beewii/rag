package retrieval

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/beewii/rag/internal/core/indexing/domain"
)

const (
	account    = "11111111-2222-4333-8444-555555555555"
	collection = "21111111-2222-4333-8444-555555555555"
)

type fakeReader struct {
	passages []domain.RetrievedPassage
	err      error
	asked    []string
}

func (r *fakeReader) RetrievePassages(_ context.Context, _ domain.Scope, accountID, collectionID, query string, limit int) ([]domain.RetrievedPassage, error) {
	r.asked = append(r.asked, fmt.Sprintf("%s/%s/%s/%d", accountID, collectionID, query, limit))
	return r.passages, r.err
}

type fakeStore struct {
	collection Collection
	documents  map[string]Document
	err        error
	asked      [][]string
}

func (s *fakeStore) Describe(_ context.Context, _ domain.Scope, collectionID string, documentIDs []string) (Collection, map[string]Document, error) {
	s.asked = append(s.asked, append([]string{collectionID}, documentIDs...))
	return s.collection, s.documents, s.err
}

func passage(document, id, text string, score float64) domain.RetrievedPassage {
	return domain.RetrievedPassage{PassageText: domain.PassageText{PassageRef: domain.PassageRef{DocumentID: document, PassageID: id}, Text: text}, Score: score}
}

func testScope(t *testing.T) domain.Scope {
	t.Helper()
	scope, err := domain.NewScope("0b9f6d1e-5a52-4d0a-9d3e-6f1f0a3c2b10", "7c1d2e3f-4a5b-4c6d-8e7f-901a2b3c4d5e")
	if err != nil {
		t.Fatal(err)
	}
	return scope
}

func TestRetrieveNamesEveryPassageInTheOrderOfTheSearch(t *testing.T) {
	reader := &fakeReader{passages: []domain.RetrievedPassage{
		passage("doc-a", "p1", "first", 0.03),
		passage("doc-b", "p1", "second", 0.02),
		passage("doc-a", "p2", "third", 0.015),
		passage("doc-gone", "p1", "fourth", 0.01),
	}}
	policies := Collection{ID: collection, Name: "Policies"}
	store := &fakeStore{collection: policies, documents: map[string]Document{
		"doc-a": {ID: "doc-a", Name: "travel.md", Path: "policies/travel.md", Source: Source{ID: "s3", Name: "Documents S3"}},
		"doc-b": {ID: "doc-b", Name: "security.md", Path: "policies/security.md", Source: Source{ID: "smb", Name: "Share"}},
	}}
	service, err := New(reader, store)
	if err != nil {
		t.Fatal(err)
	}
	found, err := service.Retrieve(context.Background(), testScope(t), account, Request{Query: "travel", CollectionID: collection, Limit: 4})
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(reader.asked) != "["+account+"/"+collection+"/travel/4]" {
		t.Fatalf("reader asked %v", reader.asked)
	}
	// Each document is described once, in the order of its first passage.
	if fmt.Sprint(store.asked) != "[["+collection+" doc-a doc-b doc-gone]]" {
		t.Fatalf("store asked %v", store.asked)
	}
	// A passage whose document left the collection is dropped; the others
	// keep their order, two passages of one document included.
	if len(found) != 3 || found[0].Text != "first" || found[1].Text != "second" || found[2].Text != "third" {
		t.Fatalf("found %+v", found)
	}
	if found[0].Score != 0.03 || found[0].Document.Path != "policies/travel.md" || found[0].Document.Source.Name != "Documents S3" || found[0].Collection != policies {
		t.Fatalf("first = %+v", found[0])
	}
	if found[1].Document.Name != "security.md" || found[1].Document.Source.ID != "smb" {
		t.Fatalf("second = %+v", found[1])
	}
}

func TestRetrieveAppliesTheDefaultLimit(t *testing.T) {
	reader, store := &fakeReader{}, &fakeStore{}
	service, err := New(reader, store)
	if err != nil {
		t.Fatal(err)
	}
	found, err := service.Retrieve(context.Background(), testScope(t), account, Request{Query: "travel", CollectionID: collection})
	if err != nil {
		t.Fatal(err)
	}
	if found == nil || len(found) != 0 {
		t.Fatalf("no passage = %#v, want an empty result", found)
	}
	if fmt.Sprint(reader.asked) != fmt.Sprintf("[%s/%s/travel/%d]", account, collection, domain.DefaultRetrievalLimit) {
		t.Fatalf("reader asked %v", reader.asked)
	}
	if len(store.asked) != 0 {
		t.Fatalf("metadata read without a passage: %v", store.asked)
	}
}

func TestRetrieveKeepsTheClassOfAnErrorButNotItsMessage(t *testing.T) {
	const secret = "confidential-marker"
	for _, class := range []error{
		domain.ErrInvalidSearch,
		domain.ErrUnknownCollection,
		domain.ErrTooManyDocuments,
		domain.ErrEmbeddingUnavailable,
		domain.ErrEmbeddingMisconfigured,
		domain.ErrStorageUnavailable,
		domain.ErrInvalidScope,
	} {
		upstream := fmt.Errorf("%w: query %q, passage %q, path %q", class, secret, secret, secret)
		service, err := New(&fakeReader{err: upstream}, &fakeStore{})
		if err != nil {
			t.Fatal(err)
		}
		_, err = service.Retrieve(context.Background(), testScope(t), account, Request{Query: secret, CollectionID: collection})
		if !errors.Is(err, class) || strings.Contains(err.Error(), secret) {
			t.Errorf("%v = %v", class, err)
		}
	}
	store := &fakeStore{err: fmt.Errorf("database said %q", secret)}
	service, err := New(&fakeReader{passages: []domain.RetrievedPassage{passage("doc-a", "p1", secret, 1)}}, store)
	if err != nil {
		t.Fatal(err)
	}
	if found, err := service.Retrieve(context.Background(), testScope(t), account, Request{Query: "travel", CollectionID: collection}); err == nil || found != nil || strings.Contains(err.Error(), secret) {
		t.Fatalf("store failure = %v, %v", found, err)
	}
}

func TestNewNeedsItsPorts(t *testing.T) {
	if _, err := New(nil, &fakeStore{}); err == nil {
		t.Fatal("a service without a reader was built")
	}
	if _, err := New(&fakeReader{}, nil); err == nil {
		t.Fatal("a service without a store was built")
	}
}
