// Package service holds the use cases of collections: create, list, read,
// edit and remove a collection, list, add and remove its documents, and
// grant and revoke it; and the effective access service that every read
// path asks.
package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/beewii/rag/internal/core/collections/domain"
	"github.com/beewii/rag/internal/core/collections/port/driven"
)

// Collections runs the use cases. It checks no permission: the driving
// adapter has already proven that the actor manages the collections of the
// organization in the scope.
type Collections struct {
	store driven.Store
}

func New(store driven.Store) (*Collections, error) {
	if store == nil {
		return nil, errors.New("collections need a store")
	}
	return &Collections{store: store}, nil
}

func (c *Collections) List(ctx context.Context, scope domain.Scope) ([]domain.Collection, error) {
	if err := scope.Validate(); err != nil {
		return nil, err
	}
	items, err := c.store.List(ctx, scope)
	if err != nil {
		return nil, fmt.Errorf("list collections: %w", err)
	}
	return items, nil
}

func (c *Collections) Collection(ctx context.Context, scope domain.Scope, id string) (domain.Collection, error) {
	if err := scope.Validate(); err != nil {
		return domain.Collection{}, err
	}
	if err := domain.ValidateID(id); err != nil {
		return domain.Collection{}, err
	}
	item, err := c.store.Get(ctx, scope, id)
	if err != nil {
		return domain.Collection{}, fmt.Errorf("read collection: %w", err)
	}
	return item, nil
}

// Create stores a new collection. Its identifier and version come from the
// store, whatever the draft holds.
func (c *Collections) Create(ctx context.Context, scope domain.Scope, actor domain.Actor, draft domain.Collection) (domain.Collection, error) {
	if err := validate(scope, actor); err != nil {
		return domain.Collection{}, err
	}
	draft.ID, draft.UpdatedAt = "", time.Time{}
	item, err := domain.Normalize(draft)
	if err != nil {
		return domain.Collection{}, err
	}
	created, err := c.store.Create(ctx, scope, actor, item)
	if err != nil {
		return domain.Collection{}, fmt.Errorf("create collection: %w", err)
	}
	return created, nil
}

// Edit replaces the name and the description of a collection. change.UpdatedAt
// is the version the edit is based on, the one the person saw: a collection
// changed since is ErrConflict, so a stale form never overwrites a newer one.
func (c *Collections) Edit(ctx context.Context, scope domain.Scope, actor domain.Actor, change domain.Collection) (domain.Collection, error) {
	if err := validate(scope, actor); err != nil {
		return domain.Collection{}, err
	}
	if err := domain.ValidateID(change.ID); err != nil {
		return domain.Collection{}, err
	}
	if change.UpdatedAt.IsZero() {
		return domain.Collection{}, fmt.Errorf("%w: an edit names the version it is based on", domain.ErrInvalidCollection)
	}
	item, err := domain.Normalize(change)
	if err != nil {
		return domain.Collection{}, err
	}
	updated, err := c.store.Update(ctx, scope, actor, item, change.UpdatedAt)
	if err != nil {
		return domain.Collection{}, fmt.Errorf("edit collection: %w", err)
	}
	return updated, nil
}

// Remove deletes a collection. Removing an absent collection succeeds.
func (c *Collections) Remove(ctx context.Context, scope domain.Scope, actor domain.Actor, id string) error {
	if err := validate(scope, actor); err != nil {
		return err
	}
	if err := domain.ValidateID(id); err != nil {
		return err
	}
	if err := c.store.Delete(ctx, scope, actor, id); err != nil {
		return fmt.Errorf("remove collection: %w", err)
	}
	return nil
}

func validate(scope domain.Scope, actor domain.Actor) error {
	if err := scope.Validate(); err != nil {
		return err
	}
	return actor.Validate()
}

// Documents lists the documents linked to a collection.
func (c *Collections) Documents(ctx context.Context, scope domain.Scope, collectionID string, query domain.DocumentQuery) (domain.DocumentPage, error) {
	query, err := validateQuery(scope, collectionID, query)
	if err != nil {
		return domain.DocumentPage{}, err
	}
	// The filters only narrow the candidates.
	query.SourceID, query.Contains = "", ""
	page, err := c.store.Documents(ctx, scope, collectionID, query)
	if err != nil {
		return domain.DocumentPage{}, fmt.Errorf("list collection documents: %w", err)
	}
	return page, nil
}

// Candidates lists the documents of the catalog a collection can receive.
func (c *Collections) Candidates(ctx context.Context, scope domain.Scope, collectionID string, query domain.DocumentQuery) (domain.DocumentPage, error) {
	query, err := validateQuery(scope, collectionID, query)
	if err != nil {
		return domain.DocumentPage{}, err
	}
	page, err := c.store.Candidates(ctx, scope, collectionID, query)
	if err != nil {
		return domain.DocumentPage{}, fmt.Errorf("list collection candidates: %w", err)
	}
	return page, nil
}

// Sources lists the sources the candidates can be filtered by.
func (c *Collections) Sources(ctx context.Context, scope domain.Scope) ([]domain.Source, error) {
	if err := scope.Validate(); err != nil {
		return nil, err
	}
	items, err := c.store.Sources(ctx, scope)
	if err != nil {
		return nil, fmt.Errorf("list collection sources: %w", err)
	}
	return items, nil
}

// AddDocuments links the selected catalog entries to a collection, all or
// none, and returns the number of new links.
func (c *Collections) AddDocuments(ctx context.Context, scope domain.Scope, actor domain.Actor, collectionID string, entryIDs []string) (int, error) {
	selection, err := validateSelection(scope, actor, collectionID, entryIDs)
	if err != nil {
		return 0, err
	}
	added, err := c.store.AddDocuments(ctx, scope, actor, collectionID, selection)
	if err != nil {
		return 0, fmt.Errorf("add collection documents: %w", err)
	}
	return added, nil
}

// RemoveDocuments unlinks the selected catalog entries from a collection and
// returns the number of links removed. The next request no longer reaches
// them through it: no index changes.
func (c *Collections) RemoveDocuments(ctx context.Context, scope domain.Scope, actor domain.Actor, collectionID string, entryIDs []string) (int, error) {
	selection, err := validateSelection(scope, actor, collectionID, entryIDs)
	if err != nil {
		return 0, err
	}
	removed, err := c.store.RemoveDocuments(ctx, scope, actor, collectionID, selection)
	if err != nil {
		return 0, fmt.Errorf("remove collection documents: %w", err)
	}
	return removed, nil
}

func validateQuery(scope domain.Scope, collectionID string, query domain.DocumentQuery) (domain.DocumentQuery, error) {
	if err := scope.Validate(); err != nil {
		return domain.DocumentQuery{}, err
	}
	if err := domain.ValidateID(collectionID); err != nil {
		return domain.DocumentQuery{}, err
	}
	return query.Validate()
}

func validateSelection(scope domain.Scope, actor domain.Actor, collectionID string, entryIDs []string) ([]string, error) {
	if err := validate(scope, actor); err != nil {
		return nil, err
	}
	if err := domain.ValidateID(collectionID); err != nil {
		return nil, err
	}
	return domain.NormalizeSelection(entryIDs)
}

// Grants lists the grants of a collection.
func (c *Collections) Grants(ctx context.Context, scope domain.Scope, collectionID string) ([]domain.Grant, error) {
	if err := validateCollection(scope, collectionID); err != nil {
		return nil, err
	}
	items, err := c.store.Grants(ctx, scope, collectionID)
	if err != nil {
		return nil, fmt.Errorf("list collection grants: %w", err)
	}
	return items, nil
}

// Grantees lists the members and the teams a collection can be granted to.
func (c *Collections) Grantees(ctx context.Context, scope domain.Scope, collectionID string) ([]domain.Grantee, error) {
	if err := validateCollection(scope, collectionID); err != nil {
		return nil, err
	}
	items, err := c.store.Grantees(ctx, scope, collectionID)
	if err != nil {
		return nil, fmt.Errorf("list collection grantees: %w", err)
	}
	return items, nil
}

// Grant gives a collection to a member or a team of its organization and
// reports whether the grant is new.
func (c *Collections) Grant(ctx context.Context, scope domain.Scope, actor domain.Actor, collectionID string, kind domain.SubjectKind, subjectID string) (bool, error) {
	if err := validateGrant(scope, actor, collectionID, kind, subjectID); err != nil {
		return false, err
	}
	given, err := c.store.Grant(ctx, scope, actor, collectionID, kind, subjectID)
	if err != nil {
		return false, fmt.Errorf("grant collection: %w", err)
	}
	return given, nil
}

// Revoke removes a grant and reports whether it existed. It takes effect on
// the next request.
func (c *Collections) Revoke(ctx context.Context, scope domain.Scope, actor domain.Actor, collectionID string, kind domain.SubjectKind, subjectID string) (bool, error) {
	if err := validateGrant(scope, actor, collectionID, kind, subjectID); err != nil {
		return false, err
	}
	revoked, err := c.store.Revoke(ctx, scope, actor, collectionID, kind, subjectID)
	if err != nil {
		return false, fmt.Errorf("revoke collection grant: %w", err)
	}
	return revoked, nil
}

func validateCollection(scope domain.Scope, collectionID string) error {
	if err := scope.Validate(); err != nil {
		return err
	}
	return domain.ValidateID(collectionID)
}

func validateGrant(scope domain.Scope, actor domain.Actor, collectionID string, kind domain.SubjectKind, subjectID string) error {
	if err := validate(scope, actor); err != nil {
		return err
	}
	if err := domain.ValidateID(collectionID); err != nil {
		return err
	}
	return domain.ValidateSubject(kind, subjectID)
}
