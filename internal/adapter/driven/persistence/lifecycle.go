package persistence

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/beewii/rag/internal/core/tenancy/domain"
	"github.com/beewii/rag/internal/core/tenancy/service"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type LifecycleStore struct {
	pool              *pgxpool.Pool
	beforeTenantPurge func(ctx context.Context, tenantID string)
}

func NewLifecycleStore(pool *pgxpool.Pool) *LifecycleStore { return &LifecycleStore{pool: pool} }

// BeforeTenantPurge gives PurgeDue a notice to send before each tenant purge
// it attempts, again on a retry. The notice cannot hold the purge back.
func (s *LifecycleStore) BeforeTenantPurge(notice func(ctx context.Context, tenantID string)) {
	s.beforeTenantPurge = notice
}

// LockLifecycleWrites must precede row locks in every product mutation. Purge
// and deletion use the exclusive counterpart to freeze a complete export scope.
func LockLifecycleWrites(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock_shared(1935761755,2)`)
	return err
}

// RequireLiveResource protects a product's tenant and optional organization or
// member owner. Call after LockLifecycleWrites, inside the write transaction.
func RequireLiveResource(ctx context.Context, tx pgx.Tx, kind, tenant, id string) error {
	_, err := tx.Exec(ctx, `SELECT require_live_resource($1,$2,$3)`, kind, tenant, id)
	return lifecycleError(err)
}
func lifecycleError(err error) error {
	switch {
	case pgCode(err, "P7501"):
		return domain.ErrDeleted
	case pgCode(err, "P7504"):
		return domain.ErrNotFound
	case pgCode(err, "P7509"):
		return domain.ErrLastOwner
	case pgCode(err, "P7510"):
		return domain.ErrConflict
	default:
		return err
	}
}

const deletionSQL = `SELECT resource_type,tenant_id,resource_id,deleted_at,purge_after,COALESCE(export_sha256,''),confirmed_at FROM resource_deletions WHERE resource_type=$1 AND tenant_id=$2 AND resource_id=$3`

func scanDeletion(row pgx.Row) (service.Deletion, error) {
	var d service.Deletion
	err := row.Scan(&d.ResourceType, &d.TenantID, &d.ResourceID, &d.DeletedAt, &d.PurgeAfter, &d.ExportSHA256, &d.ConfirmedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		err = domain.ErrNotFound
	}
	return d, lifecycleError(err)
}
func (s *LifecycleStore) ReadDeletion(ctx context.Context, kind, tenant, id string) (service.Deletion, error) {
	return scanDeletion(s.pool.QueryRow(ctx, deletionSQL, kind, tenant, id))
}
func (s *LifecycleStore) ScheduleDeletion(ctx context.Context, actor domain.ProvisioningActor, kind, tenant, id string, condition *domain.WriteCondition, retention time.Duration) (service.Deletion, error) {
	return s.transition(ctx, kind, tenant, id, condition, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `SELECT schedule_resource_deletion($1,$2,$3,$4,$5,$6)`, kind, tenant, id, actor.URI, actor.RequestID, int64((retention+time.Second-1)/time.Second))
		return err
	})
}
func (s *LifecycleStore) ConfirmExport(ctx context.Context, actor domain.ProvisioningActor, kind, tenant, id string, condition *domain.WriteCondition, digest string) (service.Deletion, error) {
	return s.transition(ctx, kind, tenant, id, condition, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `SELECT confirm_resource_export($1,$2,$3,$4,$5,$6)`, kind, tenant, id, digest, actor.URI, actor.RequestID)
		return err
	})
}
func (s *LifecycleStore) transition(ctx context.Context, kind, tenant, id string, condition *domain.WriteCondition, change func(pgx.Tx) error) (service.Deletion, error) {
	var d service.Deletion
	err := withTenantTx(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, tenant, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(1935761755,2)`); err != nil {
			return err
		}
		table := map[string]string{"tenant": "tenants", "organization": "organizations", "member": "users"}[kind]
		if table == "" {
			return domain.ErrNotFound
		}
		query := `SELECT updated_at FROM ` + table + ` WHERE id=$1`
		args := []any{id}
		if kind != "tenant" {
			query += ` AND tenant_id=$2`
			args = append(args, tenant)
		}
		if err := checkWriteCondition(ctx, tx, condition, query+` FOR UPDATE`, args...); err != nil {
			return err
		}
		if err := change(tx); err != nil {
			return err
		}
		var err error
		d, err = scanDeletion(tx.QueryRow(ctx, deletionSQL, kind, tenant, id))
		return err
	})
	if err != nil {
		return service.Deletion{}, fmt.Errorf("transition resource lifecycle: %w", lifecycleError(err))
	}
	return d, nil
}

// PurgeDue processes a bounded batch with one transaction per resource. A failed
// product hook rolls back that scope and leaves it eligible for a later retry.
func (s *LifecycleStore) PurgeDue(ctx context.Context) (int, error) {
	rows, err := s.pool.Query(ctx, `SELECT resource_type,tenant_id,resource_id FROM pending_resource_purges()`)
	if err != nil {
		return 0, err
	}
	type key struct{ kind, tenant, id string }
	var keys []key
	for rows.Next() {
		var k key
		if err := rows.Scan(&k.kind, &k.tenant, &k.id); err != nil {
			rows.Close()
			return 0, err
		}
		keys = append(keys, k)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return 0, err
	}
	count := 0
	var failures []error
	for _, k := range keys {
		if k.kind == "tenant" && s.beforeTenantPurge != nil {
			// Another worker may have purged the tenant since the batch was
			// read, and the control plane recreated it: notify only a
			// deletion still due.
			var due bool
			if err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pending_resource_purges() WHERE resource_type = 'tenant' AND tenant_id = $1)`, k.tenant).Scan(&due); err != nil {
				failures = append(failures, fmt.Errorf("check tenant purge: %w", err))
				continue
			}
			if !due {
				continue
			}
			s.beforeTenantPurge(ctx, k.tenant)
		}
		var removed bool
		err := s.pool.QueryRow(ctx, `SELECT purge_resource($1,$2,$3)`, k.kind, k.tenant, k.id).Scan(&removed)
		if err != nil {
			failures = append(failures, fmt.Errorf("purge %s: %w", k.kind, err))
			continue
		}
		if removed {
			count++
		}
	}
	return count, errors.Join(failures...)
}
