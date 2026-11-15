package reindex

import (
	"context"
	"errors"
	"fmt"

	"github.com/beewii/rag/internal/core/indexing/domain"
	"github.com/beewii/rag/internal/core/indexing/port/driven"
)

// ServingStore reads the profile an organization serves.
type ServingStore interface {
	Serving(ctx context.Context, scope domain.Scope) (int, error)
}

// Searcher is the one read path into the index: it searches, for a member,
// the profile the organization serves among the documents the member may
// read, which it asks the effective access service for on every search.
type Searcher struct {
	store    ServingStore
	index    driven.Index
	access   driven.Access
	profiles map[int]domain.Profile
}

func NewSearcher(store ServingStore, index driven.Index, access driven.Access, profiles []domain.Profile) (*Searcher, error) {
	if store == nil || index == nil || access == nil {
		return nil, errors.New("searching needs a store, an index and an access service")
	}
	s := &Searcher{store: store, index: index, access: access, profiles: map[int]domain.Profile{}}
	for _, profile := range profiles {
		s.profiles[profile.Storage] = profile
	}
	return s, nil
}

// Search searches the documents the account may read, in every collection
// granted to it, or in the one it names. A collection it may not read is
// ErrUnknownCollection, never the rest of its readable set. When it may read
// nothing, the answer is empty and the index is not asked: an empty filter
// would match every document.
func (s *Searcher) Search(ctx context.Context, scope domain.Scope, accountID, collectionID, query string, limit int) ([]domain.SearchResult, error) {
	if err := scope.Validate(); err != nil {
		return nil, err
	}
	if err := domain.ValidateSearch(query, limit); err != nil {
		return nil, err
	}
	documents, err := s.access.ReadableDocuments(ctx, scope, accountID, collectionID)
	if err != nil {
		return nil, err
	}
	if len(documents) == 0 {
		return nil, nil
	}
	storage, err := s.store.Serving(ctx, scope)
	if err != nil {
		return nil, err
	}
	profile, ok := s.profiles[storage]
	if !ok {
		return nil, fmt.Errorf("%w: storage %d", ErrUnknownProfile, storage)
	}
	return s.index.Search(ctx, scope, profile, query, limit, documents)
}
