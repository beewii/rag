// Package driven declares the seam the collections context consumes: the
// store of collections.
package driven

import (
	"context"
	"time"

	"github.com/beewii/rag/internal/core/collections/domain"
)

// Store persists the collections of an organization. Every method takes a
// Scope, and a collection of another organization or tenant is ErrNotFound.
// Writes take the lifecycle write barrier, refuse a deleted owner with
// ErrOwnerDeleted, record their audit fact in the same transaction, and
// treat an identical state as a no-op that records nothing.
type Store interface {
	// List returns the collections of the organization ordered by name,
	// compared without case.
	List(ctx context.Context, scope domain.Scope) ([]domain.Collection, error)
	Get(ctx context.Context, scope domain.Scope, id string) (domain.Collection, error)
	// Create stores a new collection and returns it with its identifier and
	// version. A name already used in the organization, compared without
	// case, is ErrConflict.
	Create(ctx context.Context, scope domain.Scope, actor domain.Actor, item domain.Collection) (domain.Collection, error)
	// Update replaces the name and the description of a collection whose
	// version, its UpdatedAt, is still version; a collection changed since,
	// or a name already used, is ErrConflict.
	Update(ctx context.Context, scope domain.Scope, actor domain.Actor, item domain.Collection, version time.Time) (domain.Collection, error)
	// Delete removes a collection. Deleting an absent collection succeeds.
	Delete(ctx context.Context, scope domain.Scope, actor domain.Actor, id string) error
}
