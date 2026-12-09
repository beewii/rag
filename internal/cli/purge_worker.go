package cli

import (
	"context"
	"log/slog"
	"time"

	"github.com/beewii/rag/internal/adapter/driven/persistence"
	"github.com/beewii/rag/internal/config"
	pluginsvc "github.com/beewii/rag/internal/core/plugins/service"
)

func purgeWorker(ctx context.Context, cfg config.Config, logger *slog.Logger) error {
	pool, err := persistence.Open(ctx, cfg.WebhookDatabaseURL, cfg.DatabaseMaxConns)
	if err != nil {
		return err
	}
	defer pool.Close()
	store := persistence.NewLifecycleStore(pool)
	if cfg.PluginsDir != "" {
		plugins, closePlugins, err := startPurgePlugins(ctx, cfg, logger)
		if err != nil {
			return err
		}
		// Deferred after the purge pool: the plugins stop first.
		defer closePlugins()
		store.BeforeTenantPurge(plugins.NotifyTenantPurge)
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

// startPurgePlugins starts the worker's own plugin processes, to tell them
// about a tenant purge. Their activations are read through the application
// role, under the tenant's row security, which the purge role bypasses.
func startPurgePlugins(ctx context.Context, cfg config.Config, logger *slog.Logger) (*pluginsvc.Service, func(), error) {
	pool, err := persistence.Open(ctx, cfg.DatabaseURL, cfg.DatabaseMaxConns)
	if err != nil {
		return nil, nil, err
	}
	activation, manager, err := newPluginRuntime(ctx, cfg, logger, pool, nil)
	if err != nil {
		pool.Close()
		return nil, nil, err
	}
	return activation, func() {
		manager.Shutdown()
		pool.Close()
	}, nil
}
