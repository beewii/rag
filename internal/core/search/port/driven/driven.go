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
}

// Store reads the catalog under the tenant. Every method takes the readable
// set as a required parameter and applies it in the query; an empty set
// returns nothing without querying.
type Store interface {
	// SearchEntries returns at most limit readable entries matching the
	// filter, after the cursor, ordered by path then identifier, each with
	// its readable collections. A cursor whose entry left the catalog is
	// ErrStaleCursor.
	SearchEntries(ctx context.Context, scope domain.Scope, entryIDs, collectionIDs []string, request domain.Request, limit int) (domain.Page, error)
	// SearchChoices returns the sources of the readable entries and the
	// readable collections, by name.
	SearchChoices(ctx context.Context, scope domain.Scope, entryIDs, collectionIDs []string) (domain.Choices, error)
}
