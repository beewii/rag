//go:build integration

package persistence

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/beewii/rag/internal/core/indexing/pipeline"
	"github.com/beewii/rag/internal/core/sources/catalog"
	sources "github.com/beewii/rag/internal/core/sources/domain"
)

var firstStorage = []int{1}

type taskRow struct {
	state    string
	revision int64
	attempts int
	reason   *string
	leased   bool
}

func (f *sourceFixture) task(t *testing.T, entryID string) (taskRow, bool) {
	t.Helper()
	var row taskRow
	err := f.owner.QueryRow(t.Context(), `SELECT state, revision, attempts, reason, lease_token IS NOT NULL FROM indexing_tasks WHERE entry_id = $1 AND storage_number = 1`, entryID).
		Scan(&row.state, &row.revision, &row.attempts, &row.reason, &row.leased)
	if errors.Is(err, pgx.ErrNoRows) {
		return taskRow{}, false
	}
	if err != nil {
		t.Fatal(err)
	}
	return row, true
}

func (f *sourceFixture) contentState(t *testing.T, tenant, entryID string) string {
	t.Helper()
	var state string
	asTenant(t, f.owner, tenant, func(tx pgx.Tx) error {
		return tx.QueryRow(context.Background(), `SELECT content_state FROM catalog_entries WHERE id = $1`, entryID).Scan(&state)
	})
	return state
}

func (f *sourceFixture) claim(t *testing.T, store *IndexingStore, tenantLimit int) pipeline.Task {
	t.Helper()
	task, err := store.Claim(t.Context(), firstStorage, time.Minute, tenantLimit)
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	return task
}

func TestIndexingTasksFollowTheCatalogPages(t *testing.T) {
	eachSourceCluster(t, func(t *testing.T, f *sourceFixture) {
		ctx := t.Context()
		store := NewIndexingStore(f.app)
		source := f.source(t, f.a1, f.actorA, "Indexed")
		stored := f.record(t, f.a1, source.ID, catalogRun1, catalogEntry("a.pdf"))
		entry := stored[0]
		if row, ok := f.task(t, entry.ID); !ok || row.state != "pending" || row.revision != 1 {
			t.Fatalf("task of a new entry = %+v, %t, want pending at revision 1", row, ok)
		}

		task := f.claim(t, store, 1)
		if task.EntryID != entry.ID || task.SourceID != source.ID || task.Revision != 1 || task.Scope.OrganizationID() != sourceOrgA1 {
			t.Fatalf("claimed %+v", task)
		}
		if err := store.Begin(ctx, task); err != nil {
			t.Fatal(err)
		}
		if err := store.Renew(ctx, task); err != nil {
			t.Fatal(err)
		}
		if err := store.Complete(ctx, task, 3, true); err != nil {
			t.Fatal(err)
		}
		if row, _ := f.task(t, entry.ID); row.state != "indexed" || row.leased {
			t.Fatalf("completed task = %+v", row)
		}
		if state := f.contentState(t, sourceTenantA, entry.ID); state != string(catalog.ContentUnchanged) {
			t.Fatalf("content state = %s, want unchanged", state)
		}

		// The same page again keeps the indexed task: nothing is due.
		f.record(t, f.a1, source.ID, catalogRun2, catalogEntry("a.pdf"))
		if row, _ := f.task(t, entry.ID); row.state != "indexed" {
			t.Fatalf("a repeated page reset the task: %+v", row)
		}
		if _, err := store.Claim(ctx, firstStorage, time.Minute, 1); !errors.Is(err, pipeline.ErrNothingDue) {
			t.Fatalf("claim after a repeated page = %v, want ErrNothingDue", err)
		}

		// A newer revision queues the task again.
		if err := f.appExec(t, sourceTenantA, `UPDATE catalog_entries SET content_revision = 2 WHERE id = $1`, entry.ID); err != nil {
			t.Fatal(err)
		}
		f.record(t, f.a1, source.ID, catalogRun2, catalogEntry("a.pdf"))
		if row, _ := f.task(t, entry.ID); row.state != "pending" || row.revision != 2 || row.attempts != 0 {
			t.Fatalf("task after a new revision = %+v, want pending at revision 2", row)
		}
		// The worker of the old revision commits nothing.
		if err := store.Complete(ctx, task, 3, true); !errors.Is(err, pipeline.ErrLeaseLost) {
			t.Fatalf("complete of an old revision = %v, want ErrLeaseLost", err)
		}
	})
}

func TestIndexingClaimHoldsTheLeaseAndTheTenantCap(t *testing.T) {
	eachSourceCluster(t, func(t *testing.T, f *sourceFixture) {
		ctx := t.Context()
		store := NewIndexingStore(f.app)
		sourceA := f.source(t, f.a1, f.actorA, "Tenant A")
		sourceB := f.source(t, f.b1, f.actorB, "Tenant B")
		f.record(t, f.a1, sourceA.ID, catalogRun1, catalogEntry("a1.pdf"))
		f.record(t, f.a2, f.source(t, f.a2, f.actorA, "Tenant A, second").ID, catalogRun1, catalogEntry("a2.pdf"))
		f.record(t, f.b1, sourceB.ID, catalogRun1, catalogEntry("b1.pdf"))

		first := f.claim(t, store, 1)
		second := f.claim(t, store, 1)
		if first.Scope.TenantID() == second.Scope.TenantID() {
			t.Fatal("a tenant at its cap got a second lease")
		}
		if _, err := store.Claim(ctx, firstStorage, time.Minute, 1); !errors.Is(err, pipeline.ErrNothingDue) {
			t.Fatalf("third claim = %v, want ErrNothingDue while both tenants are at their cap", err)
		}
		if _, err := store.Claim(ctx, []int{2}, time.Minute, 5); !errors.Is(err, pipeline.ErrNothingDue) {
			t.Fatalf("claim of another profile = %v, want ErrNothingDue", err)
		}

		// An expired lease goes to the next worker; the late one commits
		// nothing.
		if _, err := f.owner.Exec(ctx, `UPDATE indexing_tasks SET lease_expires_at = clock_timestamp() - interval '1 second' WHERE id = $1`, first.ID); err != nil {
			t.Fatal(err)
		}
		// The other task of the tenant of first is taken too, so that the
		// last claim can only reclaim first.
		var again pipeline.Task
		for range 2 {
			if again = f.claim(t, store, 2); again.ID == first.ID {
				break
			}
		}
		if again.ID != first.ID || again.Token == first.Token {
			t.Fatalf("reclaim = %+v, want a new lease on task %s", again, first.ID)
		}
		for name, write := range map[string]func() error{
			"renew":    func() error { return store.Renew(ctx, first) },
			"begin":    func() error { return store.Begin(ctx, first) },
			"complete": func() error { return store.Complete(ctx, first, 1, true) },
			"fail":     func() error { return store.Fail(ctx, first, pipeline.ReasonTimeout, false, time.Minute, true) },
			"release":  func() error { return store.Release(ctx, first, 0) },
		} {
			if err := write(); !errors.Is(err, pipeline.ErrLeaseLost) {
				t.Fatalf("%s with an expired lease = %v, want ErrLeaseLost", name, err)
			}
		}
	})
}

func TestIndexingFailuresRetriesAndPauses(t *testing.T) {
	eachSourceCluster(t, func(t *testing.T, f *sourceFixture) {
		ctx := t.Context()
		store := NewIndexingStore(f.app)
		source := f.source(t, f.a1, f.actorA, "Failing")
		entry := f.record(t, f.a1, source.ID, catalogRun1, catalogEntry("a.pdf"))[0]

		// A failure that can change counts an attempt and waits.
		task := f.claim(t, store, 1)
		if err := store.Fail(ctx, task, pipeline.ReasonTimeout, false, time.Hour, true); err != nil {
			t.Fatal(err)
		}
		if row, _ := f.task(t, entry.ID); row.state != "pending" || row.attempts != 1 || row.reason == nil || *row.reason != "timeout" || row.leased {
			t.Fatalf("retried task = %+v", row)
		}
		if _, err := store.Claim(ctx, firstStorage, time.Minute, 1); !errors.Is(err, pipeline.ErrNothingDue) {
			t.Fatalf("claim during the backoff = %v, want ErrNothingDue", err)
		}
		if _, err := f.owner.Exec(ctx, `UPDATE indexing_tasks SET due_at = now() WHERE entry_id = $1`, entry.ID); err != nil {
			t.Fatal(err)
		}

		// A release counts no attempt.
		task = f.claim(t, store, 1)
		if task.Attempts != 1 {
			t.Fatalf("attempts of the claim = %d, want 1", task.Attempts)
		}
		if err := store.Release(ctx, task, 0); err != nil {
			t.Fatal(err)
		}
		task = f.claim(t, store, 1)
		if task.Attempts != 1 {
			t.Fatalf("a release counted an attempt: %d", task.Attempts)
		}

		// A final failure fails the task and the content state.
		if err := store.Fail(ctx, task, pipeline.ReasonUnsupportedFormat, true, time.Minute, true); err != nil {
			t.Fatal(err)
		}
		if row, _ := f.task(t, entry.ID); row.state != "failed" || *row.reason != "unsupported_format" {
			t.Fatalf("failed task = %+v", row)
		}
		if state := f.contentState(t, sourceTenantA, entry.ID); state != string(catalog.ContentFailed) {
			t.Fatalf("content state = %s, want failed", state)
		}

		// A disabled source pauses its tasks.
		other := f.record(t, f.a1, source.ID, catalogRun1, catalogEntry("b.pdf"))[0]
		disabled := source
		disabled.State = sources.StateDisabled
		if _, err := f.store.Update(ctx, f.a1, f.actorA, disabled, source.UpdatedAt); err != nil {
			t.Fatal(err)
		}
		task = f.claim(t, store, 1)
		if task.EntryID != other.ID {
			t.Fatalf("claimed %s, want %s", task.EntryID, other.ID)
		}
		if err := store.Begin(ctx, task); !errors.Is(err, pipeline.ErrInactive) {
			t.Fatalf("begin under a disabled source = %v, want ErrInactive", err)
		}
		if err := store.Fail(ctx, task, "made_up", true, 0, true); err == nil {
			t.Fatal("an unknown reason was recorded")
		}
	})
}

func TestIndexingTasksLeaveBeforeTheirEntries(t *testing.T) {
	eachSourceCluster(t, func(t *testing.T, f *sourceFixture) {
		ctx := t.Context()
		source := f.source(t, f.a1, f.actorA, "Removed")
		entry := f.record(t, f.a1, source.ID, catalogRun1, catalogEntry("a.pdf"))[0]
		// No path deletes an entry and forgets its task: the foreign key
		// fails closed.
		if err := f.appExec(t, sourceTenantA, `DELETE FROM catalog_entries WHERE id = $1`, entry.ID); !pgCode(err, "23503") {
			t.Fatalf("delete an entry with a task err=%v, want 23503", err)
		}
		// Removing the source removes the tasks of its entries at once.
		if err := f.store.Delete(ctx, f.a1, f.actorA, source.ID); err != nil {
			t.Fatal(err)
		}
		if _, ok := f.task(t, entry.ID); ok {
			t.Fatal("a removed source left the task of its entry")
		}

		// A purge removes the tasks of its organization.
		kept := f.source(t, f.a2, f.actorA, "Purged")
		purged := f.record(t, f.a2, kept.ID, catalogRun1, catalogEntry("b.pdf"))[0]
		if err := f.purgeDue(t, "organization", sourceTenantA, sourceOrgA2); err != nil {
			t.Fatalf("purge the organization: %v", err)
		}
		if _, ok := f.task(t, purged.ID); ok {
			t.Fatal("a purged organization left its task")
		}
	})
}

// Begin locks the source before the task, as the removal of a source does:
// a removal in flight makes it wait, then report the source gone, where the
// reverse order would deadlock.
func TestIndexingBeginWaitsForTheRemovalOfItsSource(t *testing.T) {
	eachSourceCluster(t, func(t *testing.T, f *sourceFixture) {
		ctx := t.Context()
		store := NewIndexingStore(f.app)
		source := f.source(t, f.a1, f.actorA, "Removed meanwhile")
		f.record(t, f.a1, source.ID, catalogRun1, catalogEntry("a.pdf"))
		task := f.claim(t, store, 1)

		removal, err := f.app.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = removal.Rollback(ctx) }()
		if _, err := removal.Exec(ctx, `SELECT set_config('app.tenant_id', $1, true)`, sourceTenantA); err != nil {
			t.Fatal(err)
		}
		if _, err := removal.Exec(ctx, `DELETE FROM sources WHERE id = $1`, source.ID); err != nil {
			t.Fatal(err)
		}
		begun := make(chan error, 1)
		go func() { begun <- store.Begin(ctx, task) }()
		select {
		case err := <-begun:
			t.Fatalf("begin ran beside an uncommitted removal of its source: %v", err)
		case <-time.After(300 * time.Millisecond):
		}
		if _, err := removal.Exec(ctx, `DELETE FROM indexing_tasks WHERE source_id = $1`, source.ID); err != nil {
			t.Fatalf("the removal could not delete the tasks: %v", err)
		}
		if err := removal.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		if err := <-begun; !errors.Is(err, pipeline.ErrGone) {
			t.Fatalf("begin after the removal of its source = %v, want ErrGone", err)
		}
	})
}
