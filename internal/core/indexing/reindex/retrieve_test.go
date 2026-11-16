package reindex

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/beewii/rag/internal/core/indexing/domain"
	"github.com/beewii/rag/internal/core/indexing/port/driven"
)

type fakeEmbedder struct {
	models    []domain.EmbeddingModel
	texts     [][]string
	dimension int
	err       error
}

func (e *fakeEmbedder) Embed(_ context.Context, model domain.EmbeddingModel, texts []string) (domain.Embeddings, error) {
	e.models, e.texts = append(e.models, model), append(e.texts, texts)
	if e.err != nil {
		return domain.Embeddings{}, e.err
	}
	dimension := model.Dimension
	if e.dimension != 0 {
		dimension = e.dimension
	}
	vector := make([]float32, dimension)
	vector[0] = 1
	return domain.Embeddings{Vectors: [][]float32{vector}}, nil
}

func newRetriever(t *testing.T, store *fakeStore, index *searchIndex, access *fakeAccess, embedder driven.Embedder) *Searcher {
	t.Helper()
	searcher, err := NewSearcher(store, index, access, embedder, []domain.Profile{profile(1), profile(2)})
	if err != nil {
		t.Fatal(err)
	}
	return searcher
}

func ref(document, passage string) domain.PassageRef {
	return domain.PassageRef{DocumentID: document, PassageID: passage}
}

func TestRetrievePassagesEmbedsTheQueryWithTheServedProfile(t *testing.T) {
	store, index := &fakeStore{serving: 2}, &searchIndex{}
	access, embedder := &fakeAccess{documents: []string{"doc-a", "doc-b"}}, &fakeEmbedder{}
	index.passages = []domain.ScoredPassage{
		{PassageRef: ref("doc-b", "p1"), Score: 0.03},
		{PassageRef: ref("doc-a", "p4"), Score: 0.02},
		{PassageRef: ref("doc-b", "p2"), Score: 0.01},
	}
	index.texts = []domain.PassageText{
		{PassageRef: ref("doc-b", "p2"), Text: "third"},
		{PassageRef: ref("doc-b", "p1"), Text: "first"},
	}
	target := scope(t, "a1111111-2222-4333-8444-555555555555")
	found, err := newRetriever(t, store, index, access, embedder).RetrievePassages(context.Background(), target, reader, collection, "  what is the travel policy?\n", 6)
	if err != nil {
		t.Fatal(err)
	}
	// The trimmed query is embedded with the model of the served profile,
	// then searched by both rankings with that exact text and vector.
	if len(embedder.models) != 1 || embedder.models[0] != profile(2).Model || fmt.Sprint(embedder.texts) != "[[what is the travel policy?]]" {
		t.Fatalf("embedded %v with %v", embedder.texts, embedder.models)
	}
	if fmt.Sprint(index.hybrid) != "[2]" || index.hybridQuery != "what is the travel policy?" || len(index.hybridEmbedding) != profile(2).Model.Dimension {
		t.Fatalf("hybrid search %v of %q with %d values", index.hybrid, index.hybridQuery, len(index.hybridEmbedding))
	}
	if index.hybridLimit != 6 || fmt.Sprint(index.hybridDocuments) != "[doc-a doc-b]" || fmt.Sprint(access.asked) != "["+reader+"/"+collection+"]" {
		t.Fatalf("limit %d among %v, access asked %v", index.hybridLimit, index.hybridDocuments, access.asked)
	}
	// The texts come from the same profile, in the order of the search; a
	// passage no longer indexed is left out.
	if fmt.Sprint(index.read) != "[2]" || len(index.readRef) != 3 {
		t.Fatalf("read %v of %v", index.read, index.readRef)
	}
	if len(found) != 2 || found[0].Text != "first" || found[0].Score != 0.03 || found[1].Text != "third" || found[1].DocumentID != "doc-b" {
		t.Fatalf("found %+v", found)
	}
}

func TestRetrievePassagesUsesOneProfilePerCall(t *testing.T) {
	store, index := &fakeStore{serving: 1}, &searchIndex{passages: []domain.ScoredPassage{{PassageRef: ref("doc-a", "p1")}}}
	access, embedder := &fakeAccess{documents: []string{"doc-a"}}, &fakeEmbedder{}
	searcher := newRetriever(t, store, index, access, embedder)
	target := scope(t, "a1111111-2222-4333-8444-555555555555")
	for _, serving := range []int{1, 2} {
		store.serving = serving
		if _, err := searcher.RetrievePassages(context.Background(), target, reader, collection, "aurora", 3); err != nil {
			t.Fatal(err)
		}
	}
	if fmt.Sprint(index.hybrid) != "[1 2]" || fmt.Sprint(index.read) != "[1 2]" || embedder.models[0] != profile(1).Model || embedder.models[1] != profile(2).Model {
		t.Fatalf("searched %v, read %v, embedded with %v", index.hybrid, index.read, embedder.models)
	}
	// Access is read again on every call.
	if len(access.asked) != 2 {
		t.Fatalf("access asked %v", access.asked)
	}
	store.serving = 9
	if _, err := searcher.RetrievePassages(context.Background(), target, reader, collection, "aurora", 3); !errors.Is(err, ErrUnknownProfile) {
		t.Fatalf("retrieval of an unknown profile = %v", err)
	}
}

func TestRetrievePassagesOfNothingReadableAsksNoModelAndNoIndex(t *testing.T) {
	store, index, embedder := &fakeStore{serving: 1}, &searchIndex{}, &fakeEmbedder{}
	target := scope(t, "a1111111-2222-4333-8444-555555555555")
	found, err := newRetriever(t, store, index, &fakeAccess{}, embedder).RetrievePassages(context.Background(), target, reader, collection, "aurora", 6)
	if err != nil || found != nil {
		t.Fatalf("empty collection = %v, %v", found, err)
	}
	// A nil embedder only matters once there is something to search.
	if found, err := newRetriever(t, store, index, &fakeAccess{}, nil).RetrievePassages(context.Background(), target, reader, collection, "aurora", 6); err != nil || found != nil {
		t.Fatalf("empty collection without an embedder = %v, %v", found, err)
	}
	for _, refused := range []error{domain.ErrUnknownCollection, domain.ErrTooManyDocuments, errors.New("database unavailable")} {
		searcher := newRetriever(t, store, index, &fakeAccess{documents: []string{"doc-a"}, err: refused}, embedder)
		if _, err := searcher.RetrievePassages(context.Background(), target, reader, collection, "aurora", 6); !errors.Is(err, refused) {
			t.Errorf("access %v = %v", refused, err)
		}
	}
	if len(embedder.models) != 0 || len(index.hybrid) != 0 || len(index.read) != 0 {
		t.Fatalf("embedded %v, searched %v, read %v", embedder.models, index.hybrid, index.read)
	}
}

func TestRetrievePassagesRefusesBeforeReadingAccess(t *testing.T) {
	store, index, embedder := &fakeStore{serving: 1}, &searchIndex{}, &fakeEmbedder{}
	target := scope(t, "a1111111-2222-4333-8444-555555555555")
	for name, tc := range map[string]struct {
		collection, query string
		limit             int
	}{
		"no collection":   {collection: "", query: "aurora", limit: 6},
		"blank query":     {collection: collection, query: " \n", limit: 6},
		"too long":        {collection: collection, query: strings.Repeat("a", domain.MaxRetrievalQueryLength+1), limit: 6},
		"limit above":     {collection: collection, query: "aurora", limit: domain.MaxRetrievalLimit + 1},
		"zero limit":      {collection: collection, query: "aurora", limit: 0},
		"no letter/digit": {collection: collection, query: "?!", limit: 6},
	} {
		access := &fakeAccess{documents: []string{"doc-a"}}
		_, err := newRetriever(t, store, index, access, embedder).RetrievePassages(context.Background(), target, reader, tc.collection, tc.query, tc.limit)
		if !errors.Is(err, domain.ErrInvalidSearch) || len(access.asked) != 0 {
			t.Errorf("%s = %v, access asked %v", name, err, access.asked)
		}
	}
	if len(embedder.models) != 0 || len(index.hybrid) != 0 {
		t.Fatalf("embedded %v, searched %v", embedder.models, index.hybrid)
	}
}

func TestRetrievePassagesBoundsTheReadableSet(t *testing.T) {
	target := scope(t, "a1111111-2222-4333-8444-555555555555")
	documents := make([]string, domain.MaxSearchDocuments+1)
	for i := range documents {
		documents[i] = fmt.Sprintf("a%07d-2222-4333-8444-555555555555", i)
	}
	index, embedder := &searchIndex{}, &fakeEmbedder{}
	searcher := newRetriever(t, &fakeStore{serving: 1}, index, &fakeAccess{documents: documents[:domain.MaxSearchDocuments]}, embedder)
	if _, err := searcher.RetrievePassages(context.Background(), target, reader, collection, "aurora", 6); err != nil {
		t.Fatalf("%d documents = %v", domain.MaxSearchDocuments, err)
	}
	searcher = newRetriever(t, &fakeStore{serving: 1}, index, &fakeAccess{documents: documents}, embedder)
	if _, err := searcher.RetrievePassages(context.Background(), target, reader, collection, "aurora", 6); !errors.Is(err, domain.ErrTooManyDocuments) {
		t.Fatalf("%d documents = %v", domain.MaxSearchDocuments+1, err)
	}
	if len(index.hybrid) != 1 || len(embedder.models) != 1 {
		t.Fatalf("searched %v, embedded %d times", index.hybrid, len(embedder.models))
	}
}

func TestRetrievePassagesFailsExplicitly(t *testing.T) {
	target := scope(t, "a1111111-2222-4333-8444-555555555555")
	access := &fakeAccess{documents: []string{"doc-a"}}
	unavailable := fmt.Errorf("%w: timeout", domain.ErrEmbeddingUnavailable)
	for name, tc := range map[string]struct {
		embedder *fakeEmbedder
		index    *searchIndex
		want     error
	}{
		"no embedder":        {embedder: nil, index: &searchIndex{}, want: domain.ErrEmbeddingMisconfigured},
		"embedding down":     {embedder: &fakeEmbedder{err: unavailable}, index: &searchIndex{}, want: domain.ErrEmbeddingUnavailable},
		"wrong dimension":    {embedder: &fakeEmbedder{dimension: 3}, index: &searchIndex{}, want: domain.ErrEmbeddingMisconfigured},
		"index storage down": {embedder: &fakeEmbedder{}, index: &searchIndex{hybridErr: domain.ErrStorageUnavailable}, want: domain.ErrStorageUnavailable},
	} {
		var searcher *Searcher
		if tc.embedder == nil {
			searcher = newRetriever(t, &fakeStore{serving: 1}, tc.index, access, nil)
		} else {
			searcher = newRetriever(t, &fakeStore{serving: 1}, tc.index, access, tc.embedder)
		}
		found, err := searcher.RetrievePassages(context.Background(), target, reader, collection, "aurora", 6)
		if !errors.Is(err, tc.want) || found != nil {
			t.Errorf("%s = %v, %v, want %v", name, found, err, tc.want)
		}
		if tc.want != domain.ErrStorageUnavailable && len(tc.index.hybrid) != 0 {
			t.Errorf("%s searched the index", name)
		}
	}
}
