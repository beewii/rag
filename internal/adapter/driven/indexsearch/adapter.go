package indexsearch

import (
	"context"
	"errors"
	"fmt"

	indexing "github.com/beewii/rag/internal/core/indexing/domain"
	search "github.com/beewii/rag/internal/core/search/domain"
	"github.com/beewii/rag/internal/core/search/port/driven"
)

// searcher is what the adapter needs from reindex.Searcher.
type searcher interface {
	SearchAmong(ctx context.Context, scope indexing.Scope, documentIDs []string, query string) (indexing.Matches, error)
}

// Adapter serves the keyword port of the search context.
type Adapter struct{ searcher searcher }

var _ driven.Keywords = (*Adapter)(nil)

func New(searcher searcher) (*Adapter, error) {
	if searcher == nil {
		return nil, errors.New("keyword search needs the index searcher")
	}
	return &Adapter{searcher: searcher}, nil
}

func (a *Adapter) SearchKeywords(ctx context.Context, scope search.Scope, entryIDs []string, keywords string) (search.Matches, error) {
	if err := scope.Validate(); err != nil {
		return search.Matches{}, err
	}
	target, err := indexing.NewScope(scope.TenantID(), scope.OrganizationID())
	if err != nil {
		return search.Matches{}, fmt.Errorf("%w: the scope is not an index scope", search.ErrInvalidScope)
	}
	found, err := a.searcher.SearchAmong(ctx, target, entryIDs, keywords)
	if err != nil {
		return search.Matches{}, keywordError(err)
	}
	matches := search.Matches{Documents: make([]search.Match, len(found.Documents)), Truncated: found.Truncated}
	for i, match := range found.Documents {
		matches.Documents[i].EntryID = match.DocumentID
		for _, passage := range match.Passages {
			matches.Documents[i].Passages = append(matches.Documents[i].Passages, passage.Text)
		}
	}
	return matches, nil
}

// keywordError classifies an error of the index without its message.
func keywordError(err error) error {
	switch {
	case errors.Is(err, indexing.ErrInvalidSearch):
		return fmt.Errorf("%w: the keywords are not a valid search", search.ErrInvalidFilter)
	case errors.Is(err, indexing.ErrTooManyDocuments):
		return search.ErrTooManyEntries
	case errors.Is(err, indexing.ErrInvalidScope):
		return fmt.Errorf("%w: the scope is not an index scope", search.ErrInvalidScope)
	default:
		return failure{err}
	}
}

// failure keeps an error of the index for errors.Is, with a message of its
// own.
type failure struct{ err error }

func (f failure) Error() string { return "the keyword search failed in the index" }
func (f failure) Unwrap() error { return f.err }
