// Package driven declares the seams the search context consumes: effective
// access and the catalog store.
package driven

import (
	"context"

	"github.com/beewii/rag/internal/core/search/domain"
)

// Access answers the readable set of a member from the effective access
// service of the collections context, read afresh on every call.
type Access interface {
	// ReadableSet returns the catalog entries the account may read, or those
	// of the one collection it names, and the collections it may read. A
	// collection it may not read is ErrNotFound, and a set above the bound
	// is ErrTooManyEntries.
	ReadableSet(ctx context.Context, scope domain.Scope, accountID, collectionID string) (entryIDs, collectionIDs []string, err error)
	// ReadableCollectionSet returns the collections the account may read,
	// whatever the number of their entries.
	ReadableCollectionSet(ctx context.Context, scope domain.Scope, accountID string) ([]string, error)
}

// Store reads the catalog under the tenant. Every method takes a part of
// the readable set as a required parameter, the entries or the collections,
// and applies it in the query; an empty one returns nothing without
// querying.
type Store interface {
	// SearchEntries returns at most limit readable entries matching the
	// filter, after the cursor, ordered by path then identifier, each with
	// its readable collections. A cursor whose entry left the catalog is
	// ErrStaleCursor.
	SearchEntries(ctx context.Context, scope domain.Scope, entryIDs, collectionIDs []string, request domain.Request, limit int) (domain.Page, error)
	// SearchChoices returns the readable collections and the sources of
	// their entries, by name. It reads no entry set, so a member whose
	// readable set exceeds the bound still gets the collections to narrow by.
	SearchChoices(ctx context.Context, scope domain.Scope, collectionIDs []string) (domain.Choices, error)
}
