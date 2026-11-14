//go:build integration

package amoxtli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/beewii/rag/internal/adapter/driven/persistence"
	"github.com/beewii/rag/internal/core/indexing/domain"
	"github.com/beewii/rag/internal/core/indexing/pipeline"
	"github.com/beewii/rag/internal/core/sources/catalog"
	sources "github.com/beewii/rag/internal/core/sources/domain"
)

const pipelineRun = "97000000-0000-4000-8000-000000000001"

// catalogEntry gives the organization of scope a source and one catalog
// entry, recorded as synchronization does, which queues its task.
func (f *indexFixture) catalogEntry(t *testing.T, scope domain.Scope) (sourceID string, entry catalog.Entry) {
	t.Helper()
	ctx := context.Background()
	err := f.asTenant(scope.TenantID(), func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `INSERT INTO sources (tenant_id, organization_id, provider, name, location) VALUES ($1, $2, 's3', $3, '{}') RETURNING id`,
			scope.TenantID(), scope.OrganizationID(), "source-"+randomUUID(t)).Scan(&sourceID)
	})
	if err != nil {
		t.Fatal(err)
	}
	stored := f.recordPage(t, scope, sourceID)
	t.Cleanup(func() {
		_ = f.asTenant(scope.TenantID(), func(tx pgx.Tx) error {
			for _, statement := range []string{`DELETE FROM indexing_tasks WHERE source_id = $1`, `DELETE FROM catalog_entries WHERE source_id = $1`, `DELETE FROM sources WHERE id = $1`} {
				if _, err := tx.Exec(ctx, statement, sourceID); err != nil {
					return err
				}
			}
			return nil
		})
	})
	return sourceID, stored
}

func (f *indexFixture) recordPage(t *testing.T, scope domain.Scope, sourceID string) catalog.Entry {
	t.Helper()
	target, err := sources.NewScope(scope.TenantID(), scope.OrganizationID())
	if err != nil {
		t.Fatal(err)
	}
	stored, err := persistence.NewCatalogStore(f.app).RecordPage(context.Background(), target, sourceID, pipelineRun, []catalog.Entry{{
		ProviderID: "reports/a.txt", Name: "a.txt", Path: "reports/a.txt", Size: 10, ContentType: "text/plain",
		ModifiedAt: time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC), State: catalog.ContentNew,
	}})
	if err != nil {
		t.Fatal(err)
	}
	return stored[0]
}

func (f *indexFixture) bumpRevision(t *testing.T, scope domain.Scope, sourceID, entryID string) {
	t.Helper()
	err := f.asTenant(scope.TenantID(), func(tx pgx.Tx) error {
		_, err := tx.Exec(context.Background(), `UPDATE catalog_entries SET content_revision = content_revision + 1 WHERE id = $1`, entryID)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	f.recordPage(t, scope, sourceID)
}

func (f *indexFixture) expireLease(t *testing.T, taskID string) {
	t.Helper()
	if _, err := f.owner.Exec(context.Background(), `UPDATE indexing_tasks SET lease_expires_at = clock_timestamp() - interval '1 second' WHERE id = $1`, taskID); err != nil {
		t.Fatal(err)
	}
}

func claimTask(t *testing.T, store *persistence.IndexingStore) pipeline.Task {
	t.Helper()
	task, err := store.Claim(context.Background(), []int{testProfile.Storage}, time.Minute, 5)
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	return task
}

func TestApplyIsFencedByItsTask(t *testing.T) {
	eachCluster(t, func(t *testing.T, fixture *indexFixture) {
		ctx := context.Background()
		tenantID := fixture.newTenant(t)
		scope := mustScope(t, tenantID, fixture.newOrganization(t, tenantID))
		sourceID, entry := fixture.catalogEntry(t, scope)
		store := persistence.NewIndexingStore(fixture.app)
		task := claimTask(t, store)
		written := func(text string) domain.Document {
			return vectored(domain.Document{ID: entry.ID, Passages: []domain.Passage{{ID: "1-p1", Text: text}}})
		}
		if err := fixture.adapter.Apply(ctx, scope, testProfile, task.Fence(), written("A cobalt compass.")); err != nil {
			t.Fatal(err)
		}
		found := func(query string) bool {
			return len(searchUnder(t, fixture.adapter, scope, testProfile, query)) == 1
		}
		if !found("cobalt") {
			t.Fatal("a fenced write of the current task wrote nothing")
		}

		// Another lease, another revision or an expired lease writes nothing.
		for name, fence := range map[string]domain.Fence{
			"another lease":    {TaskID: task.ID, Revision: task.Revision, Token: randomUUID(t)},
			"another revision": {TaskID: task.ID, Revision: task.Revision + 1, Token: task.Token},
			"another task":     {TaskID: randomUUID(t), Revision: task.Revision, Token: task.Token},
		} {
			if err := fixture.adapter.Apply(ctx, scope, testProfile, fence, written("A saffron sextant.")); !errors.Is(err, domain.ErrFenced) {
				t.Fatalf("%s: apply = %v, want ErrFenced", name, err)
			}
		}
		fixture.expireLease(t, task.ID)
		if err := fixture.adapter.Apply(ctx, scope, testProfile, task.Fence(), written("A saffron sextant.")); !errors.Is(err, domain.ErrFenced) {
			t.Fatalf("apply with an expired lease = %v, want ErrFenced", err)
		}
		if found("saffron") || !found("cobalt") {
			t.Fatal("a fenced-out write changed the index")
		}

		// A removal that deletes the task first is never undone: the write
		// waits for it, then writes nothing.
		task = claimTask(t, store)
		removal, err := fixture.owner.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := removal.Exec(ctx, `DELETE FROM indexing_tasks WHERE id = $1`, task.ID); err != nil {
			t.Fatal(err)
		}
		applied := make(chan error, 1)
		go func() {
			applied <- fixture.adapter.Apply(ctx, scope, testProfile, task.Fence(), written("A vermilion vane."))
		}()
		select {
		case err := <-applied:
			t.Fatalf("a write ran beside an uncommitted removal of its task: %v", err)
		case <-time.After(300 * time.Millisecond):
		}
		if err := removal.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		if err := <-applied; !errors.Is(err, domain.ErrFenced) {
			t.Fatalf("a write after the removal of its task = %v, want ErrFenced", err)
		}
		if found("vermilion") {
			t.Fatal("a write undid the removal")
		}

		// A document with no passage clears the index under a fence.
		fixture.recordPage(t, scope, sourceID)
		task = claimTask(t, store)
		if err := fixture.adapter.Apply(ctx, scope, testProfile, task.Fence(), domain.Document{ID: entry.ID}); err != nil {
			t.Fatal(err)
		}
		if found("cobalt") {
			t.Fatal("an empty document left its earlier passages")
		}
	})
}

type textExtractor struct{ text pipeline.Text }

func (e textExtractor) Extract(context.Context, domain.Scope, string, string, int64) (pipeline.Text, error) {
	return e.text, nil
}

type countingEmbedder struct {
	mu    sync.Mutex
	calls int
}

func (e *countingEmbedder) Embed(_ context.Context, model domain.EmbeddingModel, texts []string) (domain.Embeddings, error) {
	e.mu.Lock()
	e.calls++
	e.mu.Unlock()
	vectors := make([][]float32, len(texts))
	for i, text := range texts {
		vectors[i] = textVector(text, model.Dimension)
	}
	return domain.Embeddings{Vectors: vectors}, nil
}

// crashingStore fails the first Complete, as a worker that stopped after its
// index write and before acknowledging the task.
type crashingStore struct {
	*persistence.IndexingStore
	crashed bool
}

func (s *crashingStore) Complete(ctx context.Context, task pipeline.Task, passages int, serving bool) error {
	if !s.crashed {
		s.crashed = true
		return errors.New("worker stopped")
	}
	return s.IndexingStore.Complete(ctx, task, passages, serving)
}

func TestPipelineIndexesOnceAndResumesWithoutDuplicates(t *testing.T) {
	eachCluster(t, func(t *testing.T, fixture *indexFixture) {
		ctx := context.Background()
		tenantID := fixture.newTenant(t)
		scope := mustScope(t, tenantID, fixture.newOrganization(t, tenantID))
		sourceID, entry := fixture.catalogEntry(t, scope)
		var paragraphs []pipeline.Paragraph
		for i := range 5 {
			paragraphs = append(paragraphs, pipeline.Paragraph{Text: fmt.Sprintf("Section %d", i), Heading: 1},
				pipeline.Paragraph{Text: fmt.Sprintf("The indigo ledger, chapter %d.", i)})
		}
		text := pipeline.Text{Pages: []pipeline.Page{{Paragraphs: paragraphs}}}
		embedder := &countingEmbedder{}
		store := &crashingStore{IndexingStore: persistence.NewIndexingStore(fixture.app), crashed: true}
		worker, err := pipeline.NewWorker(store, textExtractor{text}, embedder, fixture.adapter, []domain.Profile{testProfile}, testProfile,
			slog.New(slog.NewTextHandler(io.Discard, nil)), pipeline.Options{Concurrency: 1, TenantConcurrency: 1, Lease: time.Minute,
				MaxAttempts: 3, MaxBackoff: time.Hour, MaxPassages: 100, Poll: time.Millisecond})
		if err != nil {
			t.Fatal(err)
		}
		worker.Process(ctx, claimTask(t, store.IndexingStore))
		if chunks := fixture.chunksUnder(t, scope, testProfile); chunks != 5 {
			t.Fatalf("indexed %d chunks, want 5", chunks)
		}

		// An unchanged document is not indexed again: nothing is due, and
		// nothing is embedded.
		fixture.recordPage(t, scope, sourceID)
		if _, err := store.Claim(ctx, []int{testProfile.Storage}, time.Minute, 5); !errors.Is(err, pipeline.ErrNothingDue) {
			t.Fatalf("claim after an unchanged page = %v, want ErrNothingDue", err)
		}
		if embedder.calls != 1 {
			t.Fatalf("embedded %d times, want once", embedder.calls)
		}
		var state string
		err = fixture.asTenant(tenantID, func(tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT content_state FROM catalog_entries WHERE id = $1`, entry.ID).Scan(&state)
		})
		if err != nil || state != string(catalog.ContentUnchanged) {
			t.Fatalf("content state = %s, %v, want unchanged", state, err)
		}

		// A worker that stops after its write and before its acknowledgement
		// leaves the task to the next one, which writes the same passages
		// once.
		fixture.bumpRevision(t, scope, sourceID, entry.ID)
		store.crashed = false
		task := claimTask(t, store.IndexingStore)
		worker.Process(ctx, task)
		fixture.expireLease(t, task.ID)
		worker.Process(ctx, claimTask(t, store.IndexingStore))
		if chunks := fixture.chunksUnder(t, scope, testProfile); chunks != 5 {
			t.Fatalf("after a resumed task the index holds %d chunks, want 5", chunks)
		}
		if _, err := store.Claim(ctx, []int{testProfile.Storage}, time.Minute, 5); !errors.Is(err, pipeline.ErrNothingDue) {
			t.Fatalf("claim after the resumed task = %v, want ErrNothingDue", err)
		}
	})
}
