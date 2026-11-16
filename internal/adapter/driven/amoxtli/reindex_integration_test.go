//go:build integration

package amoxtli

import (
	"context"
	"io"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/beewii/rag/internal/adapter/driven/persistence"
	"github.com/beewii/rag/internal/core/indexing/domain"
	"github.com/beewii/rag/internal/core/indexing/pipeline"
	"github.com/beewii/rag/internal/core/indexing/reindex"
)

// indexDue runs every due task of the profiles through the pipeline.
func indexDue(t *testing.T, worker *pipeline.Worker, store *persistence.IndexingStore, profiles ...domain.Profile) {
	t.Helper()
	var storages []int
	for _, profile := range profiles {
		storages = append(storages, profile.Storage)
	}
	for {
		task, err := store.Claim(context.Background(), storages, time.Minute, 10)
		if err != nil {
			return
		}
		worker.Process(context.Background(), task)
	}
}

// readerAccount stands for the member who searches; readable answers for it.
const readerAccount = "a1111111-2222-4333-8444-555555555555"

// readable grants every search the documents it holds.
type readable []string

func (r readable) ReadableDocuments(context.Context, domain.Scope, string, string) ([]string, error) {
	return r, nil
}

// searcher searches the profile an organization serves among documents.
func (f *indexFixture) searcher(t *testing.T, documents string, profiles ...domain.Profile) *reindex.Searcher {
	t.Helper()
	searcher, err := reindex.NewSearcher(persistence.NewReindexStore(f.app), f.adapter, readable{documents}, nil, profiles)
	if err != nil {
		t.Fatal(err)
	}
	return searcher
}

func TestReindexServesOneProfileBeforeDuringAndAfterTheSwitch(t *testing.T) {
	eachCluster(t, func(t *testing.T, fixture *indexFixture) {
		ctx := context.Background()
		second := secondProfile()
		fixture.registerProfile(t, second)
		tenantID := fixture.newTenant(t)
		scope := mustScope(t, tenantID, fixture.newOrganization(t, tenantID))
		_, entry := fixture.catalogEntry(t, scope)

		logger := slog.New(slog.NewTextHandler(io.Discard, nil))
		tasks := persistence.NewIndexingStore(fixture.app)
		text := pipeline.Text{Pages: []pipeline.Page{{Paragraphs: []pipeline.Paragraph{{Text: "The indigo ledger."}}}}}
		worker, err := pipeline.NewWorker(tasks, textExtractor{text}, &countingEmbedder{}, fixture.adapter, []domain.Profile{testProfile, second}, logger,
			pipeline.Options{Concurrency: 1, TenantConcurrency: 1, Lease: time.Minute, MaxAttempts: 3, MaxBackoff: time.Hour, MaxPassages: 100, Poll: time.Millisecond})
		if err != nil {
			t.Fatal(err)
		}
		indexDue(t, worker, tasks, testProfile, second)
		service := func(target domain.Profile) *reindex.Service {
			s, err := reindex.NewService(persistence.NewReindexStore(fixture.app), fixture.adapter, []domain.Profile{testProfile, second}, target, time.Hour, logger)
			if err != nil {
				t.Fatal(err)
			}
			return s
		}
		toSecond := service(second)
		found := func() []string {
			t.Helper()
			results, err := fixture.searcher(t, entry.ID, testProfile, second).Search(ctx, scope, readerAccount, "", "indigo", 10)
			if err != nil {
				t.Fatal(err)
			}
			var ids []string
			for _, result := range results {
				ids = append(ids, result.DocumentID)
			}
			return ids
		}
		if got := found(); !slices.Equal(got, []string{entry.ID}) {
			t.Fatalf("before the build: %v", got)
		}

		// The target changes: the build indexes the catalog under the new
		// profile, without any source change, while search reads the old one.
		if err := toSecond.Reconcile(ctx); err != nil {
			t.Fatal(err)
		}
		indexDue(t, worker, tasks, testProfile, second)
		if chunks := fixture.chunksUnder(t, scope, second); chunks != 1 {
			t.Fatalf("the build indexed %d chunks, want 1", chunks)
		}
		// Taking the document out of the served index only proves which
		// profile search reads: the built one still holds it.
		if err := fixture.adapter.Delete(ctx, scope, testProfile, entry.ID); err != nil {
			t.Fatal(err)
		}
		if got := found(); len(got) != 0 {
			t.Fatalf("during the build search read the built profile: %v", got)
		}

		// The next reconciliation switches, and search reads the new profile.
		if err := toSecond.Reconcile(ctx); err != nil {
			t.Fatal(err)
		}
		if got := found(); !slices.Equal(got, []string{entry.ID}) {
			t.Fatalf("after the switch: %v", got)
		}

		// Naming the served profile again cancels a build in progress.
		if err := service(testProfile).Reconcile(ctx); err != nil {
			t.Fatal(err)
		}
		progress, err := toSecond.Progress(ctx, scope)
		if err != nil || progress.State != (reindex.State{Serving: second.Storage, Building: testProfile.Storage}) || progress.Building.Pending != 1 {
			t.Fatalf("progress of the build back = %+v, %v", progress, err)
		}
		if err := toSecond.Reconcile(ctx); err != nil {
			t.Fatal(err)
		}
		progress, err = toSecond.Progress(ctx, scope)
		if err != nil || progress.State != (reindex.State{Serving: second.Storage}) || progress.Building != (reindex.Counts{}) {
			t.Fatalf("progress after the cancel = %+v, %v", progress, err)
		}
		if got := found(); !slices.Equal(got, []string{entry.ID}) {
			t.Fatalf("a cancel changed what search reads: %v", got)
		}
	})
}

// switchableExtractor yields its text, or fails the document once failing
// is set.
type switchableExtractor struct {
	text    pipeline.Text
	failing bool
}

func (e *switchableExtractor) Extract(context.Context, domain.Scope, string, string, int64) (pipeline.Text, error) {
	if e.failing {
		return pipeline.Text{}, pipeline.DocumentError{Reason: pipeline.ReasonUnsupportedFormat}
	}
	return e.text, nil
}

func TestAFailedRebuildLeavesNoStalePassagesBehindTheSwitch(t *testing.T) {
	eachCluster(t, func(t *testing.T, fixture *indexFixture) {
		ctx := context.Background()
		second := secondProfile()
		fixture.registerProfile(t, second)
		tenantID := fixture.newTenant(t)
		scope := mustScope(t, tenantID, fixture.newOrganization(t, tenantID))
		_, entry := fixture.catalogEntry(t, scope)
		logger := slog.New(slog.NewTextHandler(io.Discard, nil))
		tasks := persistence.NewIndexingStore(fixture.app)
		extractor := &switchableExtractor{text: pipeline.Text{Pages: []pipeline.Page{{Paragraphs: []pipeline.Paragraph{{Text: "The indigo ledger."}}}}}}
		worker, err := pipeline.NewWorker(tasks, extractor, &countingEmbedder{}, fixture.adapter, []domain.Profile{testProfile, second}, logger,
			pipeline.Options{Concurrency: 1, TenantConcurrency: 1, Lease: time.Minute, MaxAttempts: 3, MaxBackoff: time.Hour, MaxPassages: 100, Poll: time.Millisecond})
		if err != nil {
			t.Fatal(err)
		}
		reconcile := func(target domain.Profile) *reindex.Service {
			t.Helper()
			s, err := reindex.NewService(persistence.NewReindexStore(fixture.app), fixture.adapter, []domain.Profile{testProfile, second}, target, time.Hour, logger)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.Reconcile(ctx); err != nil {
				t.Fatal(err)
			}
			return s
		}
		// Serve the first profile, then move to the second and back: the
		// first one is built again over the passages it still holds.
		indexDue(t, worker, tasks, testProfile, second)
		reconcile(second)
		indexDue(t, worker, tasks, testProfile, second)
		reconcile(second)
		reconcile(testProfile)
		if chunks := fixture.chunksUnder(t, scope, testProfile); chunks != 1 {
			t.Fatalf("the old index of the first profile holds %d chunks, want its earlier passage", chunks)
		}
		// The document fails its rebuild for good: it leaves that index.
		extractor.failing = true
		indexDue(t, worker, tasks, testProfile, second)
		if chunks := fixture.chunksUnder(t, scope, testProfile); chunks != 0 {
			t.Fatalf("a failed rebuild kept %d stale chunks", chunks)
		}
		service := reconcile(testProfile)
		progress, err := service.Progress(ctx, scope)
		if err != nil || progress.State != (reindex.State{Serving: testProfile.Storage}) {
			t.Fatalf("progress after the switch = %+v, %v", progress, err)
		}
		results, err := fixture.searcher(t, entry.ID, testProfile, second).Search(ctx, scope, readerAccount, "", "indigo", 10)
		if err != nil || len(results) != 0 {
			t.Fatalf("search after the switch found %v, %v: a failed document must leave search", results, err)
		}
		var state string
		if err := fixture.asTenant(tenantID, func(tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT content_state FROM catalog_entries WHERE id = $1`, entry.ID).Scan(&state)
		}); err != nil || state != "failed" {
			t.Fatalf("content state = %s, %v, want failed", state, err)
		}
	})
}
