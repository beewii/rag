package cli

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/beewii/rag/internal/adapter/driven/amoxtli"
	"github.com/beewii/rag/internal/adapter/driven/persistence"
	"github.com/beewii/rag/internal/config"
	indexing "github.com/beewii/rag/internal/core/indexing/domain"
	"github.com/beewii/rag/internal/core/sources/domain"
	"github.com/beewii/rag/internal/core/sources/synchronization"
)

// synchronizationWorker synchronizes sources as rag_app, through the
// connectors and the credential keys serve uses, and deletes the index
// content of removed sources through the tenant indexes.
func synchronizationWorker(ctx context.Context, cfg config.Config, logger *slog.Logger) error {
	connectors, keyring, err := sourceConnectors(cfg)
	if err != nil {
		return err
	}
	pool, err := persistence.Open(ctx, cfg.DatabaseURL, cfg.DatabaseMaxConns)
	if err != nil {
		return err
	}
	defer pool.Close()
	base, err := pgxpool.ParseConfig(cfg.DatabaseURL)
	if err != nil {
		return fmt.Errorf("parse PostgreSQL configuration: %w", err)
	}
	index, err := amoxtli.New(base, pool)
	if err != nil {
		return err
	}
	defer index.Close()
	worker, err := synchronization.NewWorker(persistence.NewSynchronizationStore(pool), persistence.NewCatalogStore(pool),
		persistence.NewSourceStore(pool), keyring, connectors, indexCleaner{index}, logger, synchronization.Options{
			Interval: cfg.SyncInterval, Concurrency: cfg.SyncConcurrency, TenantConcurrency: cfg.SyncTenantConcurrency,
			Lease: cfg.SyncLease, MaxBackoff: cfg.SyncMaxBackoff, RunRetention: cfg.SyncRunRetention, Poll: cfg.WorkerPollInterval,
		})
	if err != nil {
		return err
	}
	return worker.Run(ctx)
}

// indexCleaner deletes the index content of a catalog entry, indexed under
// its UUID in the scope of its organization.
type indexCleaner struct{ index *amoxtli.Adapter }

func (c indexCleaner) Delete(ctx context.Context, scope domain.Scope, entryID string) error {
	target, err := indexing.NewScope(scope.TenantID(), scope.OrganizationID())
	if err != nil {
		return err
	}
	return c.index.Delete(ctx, target, entryID)
}
