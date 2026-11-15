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

// SearchAmong searches the profile the organization serves among documents
// the caller already holds as readable for the member, from the effective
// access service in the same request, and returns the best documents with
// the text of their best matched passages. It reads no access itself: only
// the keyword search of the search context calls it, after reading the
// readable set and narrowing it by the catalog filters. The profile is
// resolved once, for the search and the passage read alike. amoxtli bounds a
// search by passages, so it asks for MaxSearchLimit of them and keeps the
// first MaxMatchDocuments documents: fewer when a few documents hold most of
// the matched passages. Matches.Truncated reports either case, when more
// documents may match than it returns.
func (s *Searcher) SearchAmong(ctx context.Context, scope domain.Scope, documentIDs []string, query string) (domain.Matches, error) {
	if err := scope.Validate(); err != nil {
		return domain.Matches{}, err
	}
	if err := domain.ValidateSearch(query, domain.MaxSearchLimit); err != nil {
		return domain.Matches{}, err
	}
	if len(documentIDs) == 0 {
		return domain.Matches{}, nil
	}
	if err := domain.ValidateSearchDocuments(documentIDs); err != nil {
		return domain.Matches{}, err
	}
	storage, err := s.store.Serving(ctx, scope)
	if err != nil {
		return domain.Matches{}, err
	}
	profile, ok := s.profiles[storage]
	if !ok {
		return domain.Matches{}, fmt.Errorf("%w: storage %d", ErrUnknownProfile, storage)
	}
	results, err := s.index.Search(ctx, scope, profile, query, domain.MaxSearchLimit, documentIDs)
	if err != nil {
		return domain.Matches{}, err
	}
	passages := 0
	for _, result := range results {
		passages += len(result.PassageIDs)
	}
	truncated := len(results) > domain.MaxMatchDocuments || passages >= domain.MaxSearchLimit
	if len(results) > domain.MaxMatchDocuments {
		results = results[:domain.MaxMatchDocuments]
	}
	var refs []domain.PassageRef
	for _, result := range results {
		for _, passage := range result.PassageIDs[:min(len(result.PassageIDs), domain.MaxMatchPassages)] {
			refs = append(refs, domain.PassageRef{DocumentID: result.DocumentID, PassageID: passage})
		}
	}
	if len(refs) == 0 {
		return domain.Matches{Truncated: truncated}, nil
	}
	texts, err := s.index.Passages(ctx, scope, profile, refs)
	if err != nil {
		return domain.Matches{}, err
	}
	found := make(map[domain.PassageRef]string, len(texts))
	for _, text := range texts {
		found[text.PassageRef] = text.Text
	}
	matches := make([]domain.Match, 0, len(results))
	for _, result := range results {
		match := domain.Match{DocumentID: result.DocumentID}
		for _, passage := range result.PassageIDs[:min(len(result.PassageIDs), domain.MaxMatchPassages)] {
			ref := domain.PassageRef{DocumentID: result.DocumentID, PassageID: passage}
			if text, ok := found[ref]; ok {
				match.Passages = append(match.Passages, domain.PassageText{PassageRef: ref, Text: text})
			}
		}
		matches = append(matches, match)
	}
	return domain.Matches{Documents: matches, Truncated: truncated}, nil
}
