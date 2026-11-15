// Package service holds the use cases of search: the catalog search by
// metadata within the effective access of the member.
package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/beewii/rag/internal/core/search/domain"
	"github.com/beewii/rag/internal/core/search/port/driven"
)

// Catalog searches the catalog metadata a member may read. It checks no
// permission: every member searches, and finds only what they may read.
type Catalog struct {
	access driven.Access
	store  driven.Store
}

func New(access driven.Access, store driven.Store) (*Catalog, error) {
	if access == nil || store == nil {
		return nil, errors.New("catalog search needs access and a store")
	}
	return &Catalog{access: access, store: store}, nil
}

// Search returns one page of the readable entries that match the request.
// The readable set is read once, with the collection the filter names; a
// member who reads nothing gets an empty page without the catalog being
// queried. A cursor whose entry left the catalog starts again from the
// first page.
func (c *Catalog) Search(ctx context.Context, scope domain.Scope, accountID string, request domain.Request) (domain.Page, error) {
	if err := validate(scope, accountID); err != nil {
		return domain.Page{}, err
	}
	request, err := request.Validate()
	if err != nil {
		return domain.Page{}, err
	}
	entries, collections, err := c.access.ReadableSet(ctx, scope, accountID, request.Filter.CollectionID)
	if err != nil {
		return domain.Page{}, fmt.Errorf("read the readable set: %w", err)
	}
	if len(entries) == 0 {
		return domain.Page{}, nil
	}
	page, err := c.store.SearchEntries(ctx, scope, entries, collections, request, domain.PageLength)
	if errors.Is(err, domain.ErrStaleCursor) {
		request.After = ""
		page, err = c.store.SearchEntries(ctx, scope, entries, collections, request, domain.PageLength)
	}
	if err != nil {
		return domain.Page{}, fmt.Errorf("search the catalog: %w", err)
	}
	return page, nil
}

// Choices returns the collections the member may read and the sources of
// their documents, to filter by. It does not read the readable entries, so
// it answers above the bound too, when the member must narrow the search to
// one collection.
func (c *Catalog) Choices(ctx context.Context, scope domain.Scope, accountID string) (domain.Choices, error) {
	if err := validate(scope, accountID); err != nil {
		return domain.Choices{}, err
	}
	collections, err := c.access.ReadableCollectionSet(ctx, scope, accountID)
	if err != nil {
		return domain.Choices{}, fmt.Errorf("read the readable collections: %w", err)
	}
	if len(collections) == 0 {
		return domain.Choices{}, nil
	}
	choices, err := c.store.SearchChoices(ctx, scope, collections)
	if err != nil {
		return domain.Choices{}, fmt.Errorf("list search choices: %w", err)
	}
	return choices, nil
}

func validate(scope domain.Scope, accountID string) error {
	if err := scope.Validate(); err != nil {
		return err
	}
	return domain.ValidateAccount(accountID)
}
