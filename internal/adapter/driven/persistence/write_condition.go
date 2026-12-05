package persistence

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/beewii/rag/internal/core/tenancy/domain"
	"github.com/jackc/pgx/v5"
)

// The caller acquires scope locks first. FOR UPDATE also serializes with local
// console writers that take only the row lock. Missing rows never become creates.
func checkWriteCondition(ctx context.Context, tx pgx.Tx, condition *domain.WriteCondition, query string, args ...any) error {
	if condition == nil {
		return nil
	}
	var updatedAt time.Time
	err := tx.QueryRow(ctx, query, args...).Scan(&updatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.ErrPreconditionFailed
	}
	if err != nil {
		return err
	}
	if !condition.Any && !slices.Contains(condition.UpdatedAtMicros, updatedAt.UnixMicro()) {
		return domain.ErrPreconditionFailed
	}
	return nil
}

// lockUpsertRow locks the row an upsert may update before the upsert starts and
// reports whether the transaction sees it. In read committed, the upsert's
// snapshot then holds the latest version of that row, which its previous CTE
// compares with the result to report created and changed. The caller's scope
// lock serializes creations of the same key, so a missing row cannot appear in
// between.
func lockUpsertRow(ctx context.Context, tx pgx.Tx, query string, args ...any) (bool, error) {
	var found bool
	err := tx.QueryRow(ctx, query, args...).Scan(&found)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return found, err
}

// onConflictUpdate returns the ON CONFLICT clause of an upsert whose key may
// belong to another tenant, only when the transaction sees the row. PostgreSQL
// 17 checks the row security policy of the conflicting row before the DO UPDATE
// WHERE clause, so a row hidden by RLS fails as a policy violation rather than
// matching no row. A plain insert fails on it as a unique violation instead,
// which callers already report as a conflict.
func onConflictUpdate(found bool, clause string) string {
	if !found {
		return ""
	}
	return clause
}
