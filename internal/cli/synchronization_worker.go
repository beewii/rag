package cli

import (
	"context"
	"errors"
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
// connectors and the credential keys serve uses, plugin sources through the
// plugin processes of the worker, and deletes the index content of removed
// sources through the tenant indexes.
func synchronizationWorker(ctx context.Context, cfg config.Config, logger *slog.Logger, plugins *pluginRuntime) error {
	connectors, _, keyring, err := sourceConnectors(cfg, logger, plugins)
	if err != nil {
		return err
	}
	pool, err := persistence.Open(ctx, cfg.DatabaseURL, cfg.DatabaseMaxConns)
	if err != nil {
		return err
	}
	defer pool.Close()
	target, profiles, err := indexProfiles(ctx, pool, cfg.IndexProfile)
	if err != nil {
		return err
	}
	// A first catalog page gives a new organization the target, even when
	// indexing is off.
	if err := persistence.NewReindexStore(pool).SetTarget(ctx, target.Storage); err != nil {
		return err
	}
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
		persistence.NewSourceStore(pool), keyring, connectors, indexCleaner{index: index, profiles: profiles}, logger, synchronization.Options{
			Interval: cfg.SyncInterval, FullInterval: cfg.SyncFullInterval, Concurrency: cfg.SyncConcurrency, TenantConcurrency: cfg.SyncTenantConcurrency,
			Lease: cfg.SyncLease, MaxBackoff: cfg.SyncMaxBackoff, RunRetention: cfg.SyncRunRetention, Poll: cfg.WorkerPollInterval,
		})
	if err != nil {
		return err
	}
	return worker.Run(ctx)
}

// indexCleaner deletes the index content of a catalog entry, indexed under
// its UUID in the scope of its organization, under every profile in use.
type indexCleaner struct {
	index interface {
		Delete(ctx context.Context, scope indexing.Scope, profile indexing.Profile, documentID string) error
	}
	profiles []indexing.Profile
}

// Delete stops at the first failure, which synchronization retries: a
// delete that already succeeded under a profile succeeds again.
func (c indexCleaner) Delete(ctx context.Context, scope domain.Scope, entryID string) error {
	target, err := indexing.NewScope(scope.TenantID(), scope.OrganizationID())
	if err != nil {
		return err
	}
	for _, profile := range c.profiles {
		// A profile retired since the worker started has no schema left, so
		// nothing to delete.
		if err := c.index.Delete(ctx, target, profile, entryID); err != nil && !errors.Is(err, indexing.ErrStorageUnavailable) {
			return fmt.Errorf("delete under index profile %s: %w", profile.ID(), err)
		}
	}
	return nil
}
