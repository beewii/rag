package retrieval

import (
	"context"
	"errors"

	"github.com/beewii/rag/internal/core/indexing/domain"
)

// PassageReader returns the best readable passages of one collection for a
// retrieval query, best first, with their texts. reindex.Searcher implements
// it.
type PassageReader interface {
	RetrievePassages(ctx context.Context, scope domain.Scope, accountID, collectionID, query string, limit int) ([]domain.RetrievedPassage, error)
}

// MetadataStore names a collection and documents of it within the scope.
// Describe returns the collection, and each named document still in it, by
// identifier; a document no longer in the catalog or in the collection is
// left out.
type MetadataStore interface {
	Describe(ctx context.Context, scope domain.Scope, collectionID string, documentIDs []string) (Collection, map[string]Document, error)
}

// Request is one retrieval. A Limit of zero is DefaultRetrievalLimit.
type Request struct {
	Query        string
	CollectionID string
	Limit        int
}

// Passage is one passage a retrieval returns. Its text is document content:
// never logged, never persisted, never in an error.
type Passage struct {
	Text       string
	Score      float64
	Document   Document
	Collection Collection
}

// Document names a catalog entry and the source it comes from.
type Document struct {
	ID     string
	Name   string
	Path   string
	Source Source
}

type Source struct {
	ID   string
	Name string
}

type Collection struct {
	ID   string
	Name string
}

type Service struct {
	reader PassageReader
	store  MetadataStore
}

func New(reader PassageReader, store MetadataStore) (*Service, error) {
	if reader == nil || store == nil {
		return nil, errors.New("retrieval needs a passage reader and a metadata store")
	}
	return &Service{reader: reader, store: store}, nil
}

// Retrieve returns the best passages of the collection the request names
// that the account may read, best first, each with its references.
func (s *Service) Retrieve(ctx context.Context, scope domain.Scope, accountID string, request Request) ([]Passage, error) {
	limit := request.Limit
	if limit == 0 {
		limit = domain.DefaultRetrievalLimit
	}
	found, err := s.reader.RetrievePassages(ctx, scope, accountID, request.CollectionID, request.Query, limit)
	if err != nil {
		return nil, failure{err}
	}
	if len(found) == 0 {
		return []Passage{}, nil
	}
	ids := make([]string, 0, len(found))
	seen := make(map[string]struct{}, len(found))
	for _, passage := range found {
		if _, ok := seen[passage.DocumentID]; !ok {
			seen[passage.DocumentID] = struct{}{}
			ids = append(ids, passage.DocumentID)
		}
	}
	collection, documents, err := s.store.Describe(ctx, scope, request.CollectionID, ids)
	if err != nil {
		return nil, failure{err}
	}
	passages := make([]Passage, 0, len(found))
	for _, passage := range found {
		document, ok := documents[passage.DocumentID]
		if !ok {
			continue
		}
		passages = append(passages, Passage{Text: passage.Text, Score: passage.Score, Document: document, Collection: collection})
	}
	return passages, nil
}

// failure keeps an error for errors.Is, with a message of its own: an error
// from the index, the embedding service or the database may quote what it
// was given.
type failure struct{ err error }

func (f failure) Error() string { return "the retrieval failed" }
func (f failure) Unwrap() error { return f.err }
