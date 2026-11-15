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

func (s *Search) ReadableSet(ctx context.Context, scope search.Scope, accountID, collectionID string) ([]string, []string, error) {
	if err := scope.Validate(); err != nil {
		return nil, nil, err
	}
	target, err := collections.NewScope(scope.TenantID(), scope.OrganizationID())
	if err != nil {
		return nil, nil, fmt.Errorf("%w: %v", search.ErrInvalidScope, err)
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
