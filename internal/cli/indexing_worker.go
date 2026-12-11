package cli

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/beewii/rag/internal/adapter/driven/amoxtli"
	"github.com/beewii/rag/internal/adapter/driven/extractors"
	"github.com/beewii/rag/internal/adapter/driven/indecisocr"
	"github.com/beewii/rag/internal/adapter/driven/indecisserve"
	"github.com/beewii/rag/internal/adapter/driven/persistence"
	"github.com/beewii/rag/internal/config"
	indexing "github.com/beewii/rag/internal/core/indexing/domain"
	"github.com/beewii/rag/internal/core/indexing/pipeline"
	"github.com/beewii/rag/internal/core/indexing/reindex"
	"github.com/beewii/rag/internal/core/sources/catalog"
	sources "github.com/beewii/rag/internal/core/sources/domain"
	"github.com/beewii/rag/internal/core/sources/extraction"
)

// indexingWorker indexes the catalog as rag_app: it extracts each due
// document through the connectors and credential keys synchronization uses,
// embeds its passages through indecis-serve and writes them to the index of
// every profile in use. Without an embedding endpoint indexing is off: the
// loop claims nothing, and the tasks wait.
func indexingWorker(ctx context.Context, cfg config.Config, logger *slog.Logger, plugins *pluginRuntime) error {
	if !cfg.EmbeddingEnabled() {
		logger.InfoContext(ctx, "indexing is off: no embedding endpoint is configured")
		<-ctx.Done()
		return nil
	}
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
	base, err := pgxpool.ParseConfig(cfg.DatabaseURL)
	if err != nil {
		return fmt.Errorf("parse PostgreSQL configuration: %w", err)
	}
	index, err := amoxtli.New(base, pool)
	if err != nil {
		return err
	}
	defer index.Close()
	embedder, err := indecisserve.New(indecisserve.Options{URL: cfg.EmbeddingURL, APIKey: cfg.EmbeddingAPIKey, Timeout: cfg.EmbeddingTimeout,
		BatchSize: cfg.EmbeddingBatchSize, Concurrency: cfg.EmbeddingConcurrency})
	if err != nil {
		return err
	}
	defer embedder.Close()
	router, err := extractionRouter(cfg)
	if err != nil {
		return err
	}
	extract, err := extraction.NewPipeline(persistence.NewCatalogStore(pool), persistence.NewSourceStore(pool), keyring, connectors, router, logger,
		extraction.Options{Limits: extraction.Limits{MaxBytes: int64(cfg.ExtractionMaxBytes), MaxExpanded: int64(cfg.ExtractionMaxExpanded)},
			Timeout: cfg.ExtractionTimeout, Concurrency: cfg.ExtractionConcurrency})
	if err != nil {
		return err
	}
	worker, err := pipeline.NewWorker(persistence.NewIndexingStore(pool), extractionBridge{extract}, embedder, index, profiles, logger, pipeline.Options{
		Concurrency: cfg.IndexingConcurrency, TenantConcurrency: cfg.IndexingTenantConcurrency, Lease: cfg.IndexingLease,
		MaxAttempts: cfg.IndexingMaxAttempts, MaxBackoff: cfg.IndexingMaxBackoff, MaxPassages: cfg.IndexingMaxPassages, Poll: cfg.WorkerPollInterval,
	})
	if err != nil {
		return err
	}
	store := persistence.NewReindexStore(pool)
	if err := store.SetTarget(ctx, target.Storage); err != nil {
		return err
	}
	reindexing, err := reindex.NewService(store, index, profiles, target, cfg.IndexingMaxBackoff, logger)
	if err != nil {
		return err
	}
	// The reconciliation follows RAG_INDEX_PROFILE beside the indexing loop;
	// both stop with ctx.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	reconciled := make(chan error, 1)
	go func() { reconciled <- reindexing.Run(ctx, reconcileInterval) }()
	err = worker.Run(ctx)
	cancel()
	return errors.Join(err, <-reconciled)
}

// reconcileInterval is how often the worker brings organizations towards
// the target profile.
const reconcileInterval = time.Minute

// extractionRouter routes the retained formats: the native extractors, and
// PDF and images through indecis-ocr. Without OCR models a PDF page with a
// text layer is still read.
func extractionRouter(cfg config.Config) (*extraction.Router, error) {
	var models *indecisocr.Models
	if cfg.OCRModels != "" {
		var err error
		if models, err = indecisocr.LoadModels(cfg.OCRModels); err != nil {
			return nil, fmt.Errorf("load OCR models: %w", err)
		}
	}
	reader, err := indecisocr.NewReader(models, indecisocr.Options{MaxPages: cfg.OCRMaxPages, MaxPixels: cfg.OCRMaxPixels, Concurrency: cfg.OCRConcurrency})
	if err != nil {
		return nil, err
	}
	return extraction.NewRouter(append(extractors.Routes(), reader.Routes()...)...), nil
}

// extractionBridge serves the extraction step of the sources context to the
// indexing pipeline, whose core cannot import it, and copies the text.
type extractionBridge struct{ pipeline *extraction.Pipeline }

func (b extractionBridge) Extract(ctx context.Context, scope indexing.Scope, sourceID, entryID string, revision int64) (pipeline.Text, error) {
	target, err := sources.NewScope(scope.TenantID(), scope.OrganizationID())
	if err != nil {
		return pipeline.Text{}, err
	}
	text, outcome, err := b.pipeline.Process(ctx, extraction.Attempt{Scope: target, SourceID: sourceID, EntryID: entryID, Revision: revision})
	switch {
	case errors.Is(err, extraction.ErrStale):
		return pipeline.Text{}, pipeline.ErrStale
	case errors.Is(err, sources.ErrNotFound):
		return pipeline.Text{}, pipeline.ErrGone
	case errors.Is(err, sources.ErrOwnerDeleted):
		return pipeline.Text{}, indexing.ErrOwnerDeleted
	case err != nil:
		return pipeline.Text{}, err
	case outcome.State != catalog.ExtractionExtracted:
		return pipeline.Text{}, pipeline.DocumentError{Reason: pipeline.Reason(outcome.Reason)}
	}
	copied := pipeline.Text{Pages: make([]pipeline.Page, len(text.Pages))}
	for i, page := range text.Pages {
		paragraphs := make([]pipeline.Paragraph, len(page.Paragraphs))
		for j, paragraph := range page.Paragraphs {
			paragraphs[j] = pipeline.Paragraph{Text: paragraph.Text, Heading: paragraph.Heading}
		}
		copied.Pages[i] = pipeline.Page{Paragraphs: paragraphs}
	}
	return copied, nil
}
