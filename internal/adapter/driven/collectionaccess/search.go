package collectionaccess

import (
	"context"
	"errors"
	"fmt"

	collections "github.com/beewii/rag/internal/core/collections/domain"
	search "github.com/beewii/rag/internal/core/search/domain"
	"github.com/beewii/rag/internal/core/search/port/driven"
)

// readableSet is what the search adapter needs from collections
// service.Access.
type readableSet interface {
	ReadableEntries(ctx context.Context, scope collections.Scope, accountID, collectionID string) ([]string, error)
	ReadableCollections(ctx context.Context, scope collections.Scope, accountID string) ([]string, error)
}

// Search serves the access port of the search context from the collections
// access service.
type Search struct{ access readableSet }

var _ driven.Access = (*Search)(nil)

func NewSearch(access readableSet) (*Search, error) {
	if access == nil {
		return nil, errors.New("search access needs the access service")
	}
	return &Search{access: access}, nil
}

// ReadableSet reads the entries, then the collections: two reads of current
// rows, so a change between them may label a result with a collection that
// just closed, or leave one out; it never widens the entries, which alone
// decide what is returned.
func (s *Search) ReadableSet(ctx context.Context, scope search.Scope, accountID, collectionID string) ([]string, []string, error) {
	target, err := collectionScope(scope)
	if err != nil {
		return nil, nil, err
	}
	entries, err := s.access.ReadableEntries(ctx, target, accountID, collectionID)
	if err != nil {
		return nil, nil, searchError(err)
	}
	readable, err := s.access.ReadableCollections(ctx, target, accountID)
	if err != nil {
		return nil, nil, searchError(err)
	}
	return entries, readable, nil
}

func (s *Search) ReadableCollectionSet(ctx context.Context, scope search.Scope, accountID string) ([]string, error) {
	target, err := collectionScope(scope)
	if err != nil {
		return nil, err
	}
	readable, err := s.access.ReadableCollections(ctx, target, accountID)
	if err != nil {
		return nil, searchError(err)
	}
	return readable, nil
}

func collectionScope(scope search.Scope) (collections.Scope, error) {
	if err := scope.Validate(); err != nil {
		return collections.Scope{}, err
	}
	target, err := collections.NewScope(scope.TenantID(), scope.OrganizationID())
	if err != nil {
		return collections.Scope{}, fmt.Errorf("%w: %v", search.ErrInvalidScope, err)
	}
	return target, nil
}

func searchError(err error) error {
	switch {
	case errors.Is(err, collections.ErrNotFound):
		return search.ErrNotFound
	case errors.Is(err, collections.ErrTooManyEntries):
		return search.ErrTooManyEntries
	case errors.Is(err, collections.ErrInvalidScope):
		return fmt.Errorf("%w: %v", search.ErrInvalidScope, err)
	default:
		return fmt.Errorf("read the readable set: %w", err)
	}
}
