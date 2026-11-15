// Package driven declares the seams the collections context consumes: the
// store of collections, of their documents and of their grants, and the
// store of effective access.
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
	// Delete removes a collection, its grants and its document links, with
	// one fact per grant and per link. Deleting an absent collection
	// succeeds.
	Delete(ctx context.Context, scope domain.Scope, actor domain.Actor, id string) error

	// Documents lists the documents linked to a collection. A cursor that
	// names a document no longer linked is ErrStaleCursor.
	Documents(ctx context.Context, scope domain.Scope, collectionID string, query domain.DocumentQuery) (domain.DocumentPage, error)
	// Candidates lists the documents of the catalog of the organization that
	// the collection does not hold yet, whose source still exists. A cursor
	// that names a document no longer in the catalog is ErrStaleCursor.
	Candidates(ctx context.Context, scope domain.Scope, collectionID string, query domain.DocumentQuery) (domain.DocumentPage, error)
	// Sources lists the sources of the organization by name, to filter the
	// candidates by.
	Sources(ctx context.Context, scope domain.Scope) ([]domain.Source, error)
	// AddDocuments links catalog entries to a collection, all or none: an
	// entry that is not in the catalog of the organization, or whose source
	// was removed, is ErrDocumentGone and links nothing. It returns the
	// number of new links; a link that exists already is kept as it is.
	AddDocuments(ctx context.Context, scope domain.Scope, actor domain.Actor, collectionID string, entryIDs []string) (int, error)
	// RemoveDocuments unlinks catalog entries from a collection and returns
	// the number of links removed; an absent link is skipped.
	RemoveDocuments(ctx context.Context, scope domain.Scope, actor domain.Actor, collectionID string, entryIDs []string) (int, error)

	// Grants lists the grants of a collection, members first, each by label.
	Grants(ctx context.Context, scope domain.Scope, collectionID string) ([]domain.Grant, error)
	// Grantees lists the members and the teams of the organization the
	// collection is not granted to yet, members first, each by label.
	Grantees(ctx context.Context, scope domain.Scope, collectionID string) ([]domain.Grantee, error)
	// Grant gives the collection to a member or a team of its organization
	// and reports whether the grant is new; a grant that exists already is
	// kept as it is and records nothing. A subject that is not in the
	// organization is ErrSubjectGone.
	Grant(ctx context.Context, scope domain.Scope, actor domain.Actor, collectionID string, kind domain.SubjectKind, subjectID string) (bool, error)
	// Revoke removes a grant and reports whether it existed.
	Revoke(ctx context.Context, scope domain.Scope, actor domain.Actor, collectionID string, kind domain.SubjectKind, subjectID string) (bool, error)
}

// AccessStore reads effective access from the current rows, on every call.
// A grant counts only while every link of its path is active: the tenant,
// the organization, the account and its organization membership, and for a
// team grant the team and the team membership.
type AccessStore interface {
	// ReadableCollections returns the identifiers of the collections of the
	// organization the account may read, in identifier order.
	ReadableCollections(ctx context.Context, scope domain.Scope, accountID string) ([]string, error)
	// ReadableEntries returns the catalog entries linked to a collection the
	// account may read, or to that one collection when collectionID is set,
	// in identifier order and without duplicates: at most limit of them.
	ReadableEntries(ctx context.Context, scope domain.Scope, accountID, collectionID string, limit int) ([]string, error)
}
