package collectionaccess

import (
	"context"
	"errors"
	"fmt"

	collections "github.com/beewii/rag/internal/core/collections/domain"
	indexing "github.com/beewii/rag/internal/core/indexing/domain"
	"github.com/beewii/rag/internal/core/indexing/port/driven"
)

// readable is what the adapter needs from collections service.Access.
type readable interface {
	ReadableEntries(ctx context.Context, scope collections.Scope, accountID, collectionID string) ([]string, error)
}

// Adapter serves the indexing access port from the collections access
// service.
type Adapter struct{ access readable }

var _ driven.Access = (*Adapter)(nil)

func New(access readable) (*Adapter, error) {
	if access == nil {
		return nil, errors.New("collection access needs the access service")
	}
	return &Adapter{access: access}, nil
}

func (a *Adapter) ReadableDocuments(ctx context.Context, scope indexing.Scope, accountID, collectionID string) ([]string, error) {
	if err := scope.Validate(); err != nil {
		return nil, err
	}
	target, err := collections.NewScope(scope.TenantID(), scope.OrganizationID())
	if err != nil {
		return nil, fmt.Errorf("%w: %v", indexing.ErrInvalidScope, err)
	}
	documents, err := a.access.ReadableEntries(ctx, target, accountID, collectionID)
	switch {
	case err == nil:
		return documents, nil
	case errors.Is(err, collections.ErrNotFound):
		return nil, indexing.ErrUnknownCollection
	case errors.Is(err, collections.ErrTooManyEntries):
		return nil, indexing.ErrTooManyDocuments
	case errors.Is(err, collections.ErrInvalidScope):
		return nil, fmt.Errorf("%w: %v", indexing.ErrInvalidScope, err)
	default:
		return nil, fmt.Errorf("read readable documents: %w", err)
	}
}
