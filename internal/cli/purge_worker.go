package cli

import (
	"context"
	"log/slog"
	"time"

	"github.com/beewii/rag/internal/adapter/driven/persistence"
	"github.com/beewii/rag/internal/config"
)

// purgeWorker purges acknowledged, expired resources, and tells the plugins
// of the worker about each tenant purge first.
func purgeWorker(ctx context.Context, cfg config.Config, logger *slog.Logger, plugins *pluginRuntime) error {
	pool, err := persistence.Open(ctx, cfg.WebhookDatabaseURL, cfg.DatabaseMaxConns)
	if err != nil {
		return err
	}
	defer pool.Close()
	store := persistence.NewLifecycleStore(pool)
	if plugins != nil {
		store.BeforeTenantPurge(plugins.activation.NotifyTenantPurge)
	}
	ticker := time.NewTicker(cfg.PurgePollInterval)
	defer ticker.Stop()
	for {
		count, err := store.PurgeDue(ctx)
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			logger.ErrorContext(ctx, "resource purge failed")
		} else if count > 0 {
			logger.InfoContext(ctx, "resources purged", "count", count)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}
