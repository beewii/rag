package persistence

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/kvitrvn/go-saas/internal/core/tenancy/domain"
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
