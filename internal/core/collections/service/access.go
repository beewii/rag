package service

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/beewii/rag/internal/core/collections/domain"
	"github.com/beewii/rag/internal/core/collections/port/driven"
)

// Access answers which collections a member may read, and which catalog
// entries a search for that member is filtered by. It is the only reader of
// effective access: every read path asks it, through a port its own context
// owns. It reads the current rows on every call and caches nothing, so a
// revoked grant, a removed link or a suspension takes effect on the next
// request. It checks no permission: administration rights open no content.
type Access struct {
	store driven.AccessStore
}

func NewAccess(store driven.AccessStore) (*Access, error) {
	if store == nil {
		return nil, errors.New("access needs a store")
	}
	return &Access{store: store}, nil
}

// ReadableCollections returns the collections of the organization the
// account may read: those granted to it, and those granted to a team it
// belongs to.
func (a *Access) ReadableCollections(ctx context.Context, scope domain.Scope, accountID string) ([]string, error) {
	if err := validateAccess(scope, accountID); err != nil {
		return nil, err
	}
	readable, err := a.store.ReadableCollections(ctx, scope, accountID)
	if err != nil {
		return nil, fmt.Errorf("read readable collections: %w", err)
	}
	return readable, nil
}

// ReadableEntries returns the catalog entries a search for the account is
// filtered by: those of every collection it may read, or of the one
// collection it names. A collection it may not read, or that does not
// exist, is ErrNotFound alike, never the rest of the readable set. An empty
// set is an empty answer, which a search reads as no result, and a set above
// MaxReadableEntries is ErrTooManyEntries, never a truncated one.
func (a *Access) ReadableEntries(ctx context.Context, scope domain.Scope, accountID, collectionID string) ([]string, error) {
	if err := validateAccess(scope, accountID); err != nil {
		return nil, err
	}
	if collectionID != "" {
		if domain.ValidateID(collectionID) != nil {
			return nil, domain.ErrNotFound
		}
		readable, err := a.ReadableCollections(ctx, scope, accountID)
		if err != nil {
			return nil, err
		}
		if !slices.Contains(readable, collectionID) {
			return nil, domain.ErrNotFound
		}
	}
	entries, err := a.store.ReadableEntries(ctx, scope, accountID, collectionID, domain.MaxReadableEntries+1)
	if err != nil {
		return nil, fmt.Errorf("read readable entries: %w", err)
	}
	if len(entries) > domain.MaxReadableEntries {
		return nil, domain.ErrTooManyEntries
	}
	return entries, nil
}

func validateAccess(scope domain.Scope, accountID string) error {
	if err := scope.Validate(); err != nil {
		return err
	}
	return domain.ValidateAccount(accountID)
}
