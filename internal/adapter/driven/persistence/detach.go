package persistence

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"
)

// DetachWebhooks is operator-only maintenance after all servers and workers
// have stopped. It discards console secrets and delivery state, never resources,
// principals, browser sessions, the feed identity or retained facts.
func DetachWebhooks(ctx context.Context, pool *pgxpool.Pool) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin detach: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var admin bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM principals WHERE platform_role='admin:platform')`).Scan(&admin); err != nil {
		return err
	}
	if !admin {
		return errors.New("detach requires a platform administrator; sign in with the provider's admin:platform permission first")
	}
	if _, err := tx.Exec(ctx, `LOCK TABLE webhook_subscriptions,webhook_deliveries IN ACCESS EXCLUSIVE MODE`); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM webhook_deliveries`); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM webhook_subscriptions`); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit detach: %w", err)
	}
	return nil
}

func RequireDetachedWebhooks(ctx context.Context, pool *pgxpool.Pool) error {
	var exists bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM webhook_subscriptions)`).Scan(&exists); err != nil {
		return fmt.Errorf("check webhook ownership: %w", err)
	}
	if exists {
		return errors.New("locally owned webhooks require an empty subscription store; stop workers and run provision detach --discard-webhooks")
	}
	return nil
}
