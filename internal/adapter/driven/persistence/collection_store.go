package persistence

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/beewii/rag/internal/core/collections/domain"
	"github.com/beewii/rag/internal/core/collections/port/driven"
	tenancy "github.com/beewii/rag/internal/core/tenancy/domain"
)

// CollectionStore persists the collections of organizations. Every statement
// names the tenant, the organization and the collection, so forced row-level
// security keeps tenants apart and the predicates keep organizations apart.
type CollectionStore struct{ pool *pgxpool.Pool }

var _ driven.Store = (*CollectionStore)(nil)

func NewCollectionStore(pool *pgxpool.Pool) *CollectionStore { return &CollectionStore{pool: pool} }

const collectionColumns = `id, name, description, updated_at`

func scanCollection(row pgx.Row) (domain.Collection, error) {
	var item domain.Collection
	err := row.Scan(&item.ID, &item.Name, &item.Description, &item.UpdatedAt)
	return item, err
}

// recordCollection writes the identifier-only audit fact of one collection
// change.
func recordCollection(ctx context.Context, tx pgx.Tx, scope domain.Scope, actor domain.Actor, item domain.Collection, action string) error {
	return RecordResourceEvent(ctx, tx, ResourceEvent{
		TenantID: scope.TenantID(), ActorUserID: actor.UserID, RequestID: actor.RequestID,
		Action: action, ResourceType: domain.Subject, SubjectID: item.ID,
		Key:       map[string]string{"tenant_id": scope.TenantID(), "organization_id": scope.OrganizationID(), "collection_id": item.ID},
		UpdatedAt: item.UpdatedAt,
	})
}

// collectionError translates storage and lifecycle errors into the errors of
// the collections context, which never sees the tenancy ones. Only the
// foreign key on the organization means a missing owner; any other integrity
// failure, such as an unknown audit actor, stays an error.
func collectionError(err error, operation string) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, tenancy.ErrDeleted):
		return domain.ErrOwnerDeleted
	case isUnique(err):
		return domain.ErrConflict
	case isConstraint(err, "collections_organization_fkey"), isConstraint(err, "collection_documents_collection_fkey"), isConstraint(err, "collection_grants_collection_fkey"):
		return domain.ErrNotFound
	case isConstraint(err, "collection_grants_member_fkey"), isConstraint(err, "collection_grants_team_fkey"):
		return domain.ErrSubjectGone
	case isConstraint(err, "collection_documents_entry_fkey"):
		return domain.ErrDocumentGone
	case errors.Is(err, domain.ErrNotFound), errors.Is(err, domain.ErrConflict), errors.Is(err, domain.ErrDocumentGone), errors.Is(err, domain.ErrStaleCursor), errors.Is(err, domain.ErrSubjectGone):
		return err
	default:
		return fmt.Errorf("%s: %w", operation, err)
	}
}

// writeCollection runs a collection write inside the lifecycle write barrier,
// which withTenant takes, and refuses a deleted tenant or organization.
func (s *CollectionStore) writeCollection(ctx context.Context, scope domain.Scope, operation string, write func(pgx.Tx) error) error {
	err := withTenant(ctx, s.pool, scope.TenantID(), func(tx pgx.Tx) error {
		if err := RequireLiveResource(ctx, tx, "organization", scope.TenantID(), scope.OrganizationID()); err != nil {
			return err
		}
		return write(tx)
	})
	return collectionError(err, operation)
}

func (s *CollectionStore) List(ctx context.Context, scope domain.Scope) ([]domain.Collection, error) {
	var items []domain.Collection
	err := withTenantReadOnly(ctx, s.pool, scope.TenantID(), func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+collectionColumns+` FROM collections WHERE tenant_id=$1 AND organization_id=$2 ORDER BY lower(name), id`,
			scope.TenantID(), scope.OrganizationID())
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			item, err := scanCollection(rows)
			if err != nil {
				return err
			}
			items = append(items, item)
		}
		return rows.Err()
	})
	return items, collectionError(err, "list collections")
}

func (s *CollectionStore) Get(ctx context.Context, scope domain.Scope, id string) (domain.Collection, error) {
	var item domain.Collection
	err := withTenantReadOnly(ctx, s.pool, scope.TenantID(), func(tx pgx.Tx) error {
		var err error
		item, err = scanCollection(tx.QueryRow(ctx, `SELECT `+collectionColumns+` FROM collections WHERE tenant_id=$1 AND organization_id=$2 AND id=$3`,
			scope.TenantID(), scope.OrganizationID(), id))
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.ErrNotFound
		}
		return err
	})
	if err := collectionError(err, "read collection"); err != nil {
		return domain.Collection{}, err
	}
	return item, nil
}

func (s *CollectionStore) Create(ctx context.Context, scope domain.Scope, actor domain.Actor, item domain.Collection) (domain.Collection, error) {
	err := s.writeCollection(ctx, scope, "create collection", func(tx pgx.Tx) error {
		created, err := scanCollection(tx.QueryRow(ctx, `
			INSERT INTO collections (tenant_id, organization_id, name, description) VALUES ($1, $2, $3, $4)
			RETURNING `+collectionColumns,
			scope.TenantID(), scope.OrganizationID(), item.Name, item.Description))
		if err != nil {
			return err
		}
		item = created
		return recordCollection(ctx, tx, scope, actor, item, domain.EventCreated)
	})
	if err != nil {
		return domain.Collection{}, err
	}
	return item, nil
}

// Update records a rename and a new description as one change.
func (s *CollectionStore) Update(ctx context.Context, scope domain.Scope, actor domain.Actor, item domain.Collection, version time.Time) (domain.Collection, error) {
	err := s.writeCollection(ctx, scope, "update collection", func(tx pgx.Tx) error {
		previous, err := scanCollection(tx.QueryRow(ctx, `SELECT `+collectionColumns+` FROM collections WHERE tenant_id=$1 AND organization_id=$2 AND id=$3 FOR NO KEY UPDATE`,
			scope.TenantID(), scope.OrganizationID(), item.ID))
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.ErrNotFound
		}
		if err != nil {
			return err
		}
		if !previous.UpdatedAt.Equal(version) {
			return domain.ErrConflict
		}
		if previous.Name == item.Name && previous.Description == item.Description {
			item = previous
			return nil
		}
		// clock_timestamp, read after the row lock, keeps versions increasing
		// where now(), the start of the transaction, could go back.
		updated, err := scanCollection(tx.QueryRow(ctx, `
			UPDATE collections SET name = $4, description = $5, updated_at = clock_timestamp()
			WHERE tenant_id=$1 AND organization_id=$2 AND id=$3
			RETURNING `+collectionColumns,
			scope.TenantID(), scope.OrganizationID(), item.ID, item.Name, item.Description))
		if err != nil {
			return err
		}
		item = updated
		return recordCollection(ctx, tx, scope, actor, item, domain.EventUpdated)
	})
	if err != nil {
		return domain.Collection{}, err
	}
	return item, nil
}

// Delete removes a collection, its grants and its document links in one
// transaction. The row is locked first, so a grant or a link added meanwhile
// either lands before they are removed or finds no collection.
func (s *CollectionStore) Delete(ctx context.Context, scope domain.Scope, actor domain.Actor, id string) error {
	return s.writeCollection(ctx, scope, "delete collection", func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `SELECT 1 FROM collections WHERE tenant_id=$1 AND organization_id=$2 AND id=$3 FOR UPDATE`,
			scope.TenantID(), scope.OrganizationID(), id).Scan(new(int))
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if _, err := removeCollectionGrants(ctx, tx, scope.TenantID(), scope.OrganizationID(), memberGrantActor(actor), `collection_id = $3`, id); err != nil {
			return err
		}
		if _, err := removeCollectionLinks(ctx, tx, scope.TenantID(), scope.OrganizationID(), &actor, `collection_id = $3`, id); err != nil {
			return err
		}
		deleted, err := scanCollection(tx.QueryRow(ctx, `DELETE FROM collections WHERE tenant_id=$1 AND organization_id=$2 AND id=$3 RETURNING `+collectionColumns,
			scope.TenantID(), scope.OrganizationID(), id))
		if err != nil {
			return err
		}
		return recordCollection(ctx, tx, scope, actor, deleted, domain.EventDeleted)
	})
}
