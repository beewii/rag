package persistence

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func withTenant(ctx context.Context, pool *pgxpool.Pool, tenantID string, operation func(pgx.Tx) error) error {
	// Owner checks issue their reads after acquiring the scope lock and must
	// see the preceding holder's commit, even if the connection default differs.
	return withTenantTx(ctx, pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, tenantID, func(tx pgx.Tx) error {
		if err := LockLifecycleWrites(ctx, tx); err != nil {
			return err
		}
		return operation(tx)
	})
}

// withTenantReadOnly is withTenant for query paths. The read-only access mode
// makes a stray write fail in PostgreSQL rather than in review.
func withTenantReadOnly(ctx context.Context, pool *pgxpool.Pool, tenantID string, operation func(pgx.Tx) error) error {
	return withTenantTx(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, tenantID, operation)
}

func withTenantTx(ctx context.Context, pool *pgxpool.Pool, options pgx.TxOptions, tenantID string, operation func(pgx.Tx) error) error {
	tx, err := pool.BeginTx(ctx, options)
	if err != nil {
		return fmt.Errorf("begin tenant transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT set_config('app.tenant_id', $1, true)`, tenantID); err != nil {
		return fmt.Errorf("set tenant transaction context: %w", err)
	}
	if err := operation(tx); err != nil {
		return lifecycleError(err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit tenant transaction: %w", err)
	}
	return nil
}
