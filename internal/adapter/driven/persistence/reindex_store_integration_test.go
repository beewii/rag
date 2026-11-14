//go:build integration

package persistence

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	indexing "github.com/beewii/rag/internal/core/indexing/domain"
	"github.com/beewii/rag/internal/core/indexing/pipeline"
	"github.com/beewii/rag/internal/core/indexing/reindex"
	"github.com/beewii/rag/internal/core/sources/catalog"
	sources "github.com/beewii/rag/internal/core/sources/domain"
)

const secondProfileID = "test-768-v1"

// registerSecondProfile registers a profile of storage 2 as a migration
// would; the cleanup takes everything that refers to it away.
func (f *sourceFixture) registerSecondProfile(t *testing.T) {
	t.Helper()
	ctx := t.Context()
	if _, err := f.owner.Exec(ctx, `INSERT INTO index_profiles (storage_number, id, dimension) VALUES (2, $1, 768)`, secondProfileID); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx := context.Background()
		for _, statement := range []string{
			`UPDATE index_target SET storage_number = 1`,
			`DELETE FROM indexing_tasks WHERE storage_number = 2`,
			`DELETE FROM organization_index_profiles`,
			`DO $$ DECLARE s text; BEGIN FOR s IN SELECT nspname FROM pg_namespace WHERE nspname ~ '^idx_[0-9a-f]{32}_p2$' LOOP EXECUTE format('DROP SCHEMA %I CASCADE', s); END LOOP; END $$`,
			`DELETE FROM index_profiles WHERE storage_number = 2`,
		} {
			if _, err := f.owner.Exec(ctx, statement); err != nil {
				t.Errorf("%s: %v", statement, err)
			}
		}
	})
}

func indexingScope(t *testing.T, scope sources.Scope) indexing.Scope {
	t.Helper()
	target, err := indexing.NewScope(scope.TenantID(), scope.OrganizationID())
	if err != nil {
		t.Fatal(err)
	}
	return target
}

// taskOf reads the task of an entry under a storage number.
func (f *sourceFixture) taskOf(t *testing.T, entryID string, storage int) (state string, priority int, ok bool) {
	t.Helper()
	err := f.owner.QueryRow(t.Context(), `SELECT state, priority FROM indexing_tasks WHERE entry_id = $1 AND storage_number = $2`, entryID, storage).Scan(&state, &priority)
	if err != nil {
		return "", 0, false
	}
	return state, priority, true
}

// indexAll completes every due task of the storage numbers.
func (f *sourceFixture) indexAll(t *testing.T, storages ...int) {
	t.Helper()
	store := NewIndexingStore(f.app)
	for {
		task, err := store.Claim(t.Context(), storages, time.Minute, 10)
		if errors.Is(err, pipeline.ErrNothingDue) {
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		if err := store.Complete(t.Context(), task, 1); err != nil {
			t.Fatal(err)
		}
	}
}

func TestReindexBuildsSwitchesAndCancels(t *testing.T) {
	eachSourceCluster(t, func(t *testing.T, f *sourceFixture) {
		ctx := t.Context()
		store := NewReindexStore(f.app)
		source := f.source(t, f.a1, f.actorA, "Reindexed")
		first := f.record(t, f.a1, source.ID, catalogRun1, catalogEntry("a.pdf"))[0]
		scope := indexingScope(t, f.a1)

		// A first page gives the organization the target, and queues it only.
		organizations, err := store.Organizations(ctx)
		if err != nil || len(organizations) != 1 || organizations[0].State != (reindex.State{Serving: 1}) {
			t.Fatalf("organizations = %+v, %v", organizations, err)
		}
		f.registerSecondProfile(t)
		f.record(t, f.a1, source.ID, catalogRun1, catalogEntry("a.pdf"))
		if _, _, ok := f.taskOf(t, first.ID, 2); ok {
			t.Fatal("a profile neither served nor built was queued")
		}
		f.indexAll(t, 1)

		// A build queues every entry at reindex priority, once.
		if err := store.Start(ctx, scope, 2); err != nil {
			t.Fatal(err)
		}
		if err := store.Start(ctx, scope, 2); err != nil {
			t.Fatal(err)
		}
		if err := store.Start(ctx, scope, 1); err == nil {
			t.Fatal("a build of the served profile was accepted")
		}
		if state, priority, ok := f.taskOf(t, first.ID, 2); !ok || state != "pending" || priority != 1 {
			t.Fatalf("build task = %s %d %t", state, priority, ok)
		}
		// Content changes are queued under both profiles meanwhile.
		second := f.record(t, f.a1, source.ID, catalogRun1, catalogEntry("a.pdf"), catalogEntry("b.pdf"))[1]
		for _, storage := range []int{1, 2} {
			if _, priority, ok := f.taskOf(t, second.ID, storage); !ok || priority != 0 {
				t.Fatalf("a new entry during a build has no change task under %d", storage)
			}
		}

		// A build task whose source did not answer holds the switch, then is
		// queued again.
		progress, err := store.Progress(ctx, scope)
		if err != nil || progress.State != (reindex.State{Serving: 1, Building: 2}) || progress.Building.Pending != 2 || progress.Serving.Indexed != 1 || progress.Serving.Pending != 1 {
			t.Fatalf("progress = %+v, %v", progress, err)
		}
		tasks := NewIndexingStore(f.app)
		task, err := tasks.Claim(ctx, []int{2}, time.Minute, 10)
		if err != nil {
			t.Fatal(err)
		}
		if err := tasks.Fail(ctx, task, pipeline.ReasonUnreachable, true, time.Minute); err != nil {
			t.Fatal(err)
		}
		f.indexAll(t, 1, 2)
		if switched, err := store.Switch(ctx, scope); err != nil || switched {
			t.Fatalf("switch with a source outage = %t, %v, want held", switched, err)
		}
		if err := store.Requeue(ctx, scope, 0); err != nil {
			t.Fatal(err)
		}
		if state, _, _ := f.taskOf(t, task.EntryID, 2); state != "pending" {
			t.Fatalf("a source outage was not queued again: %s", state)
		}
		f.indexAll(t, 2)

		// A complete build switches: the old tasks go, the content state comes
		// from the new profile.
		if switched, err := store.Switch(ctx, scope); err != nil || !switched {
			t.Fatalf("switch of a complete build = %t, %v", switched, err)
		}
		if serving, err := store.Serving(ctx, scope); err != nil || serving != 2 {
			t.Fatalf("served profile = %d, %v", serving, err)
		}
		if _, _, ok := f.taskOf(t, first.ID, 1); ok {
			t.Fatal("the switch kept the tasks of the old profile")
		}
		if state := f.contentState(t, sourceTenantA, first.ID); state != string(catalog.ContentUnchanged) {
			t.Fatalf("content state after the switch = %s", state)
		}

		// A build started and cancelled leaves no task.
		if err := store.Start(ctx, scope, 1); err != nil {
			t.Fatal(err)
		}
		if err := store.Cancel(ctx, scope); err != nil {
			t.Fatal(err)
		}
		if _, _, ok := f.taskOf(t, first.ID, 1); ok {
			t.Fatal("a cancelled build kept its tasks")
		}

		// A reindex under the served profile queues every document again.
		if err := store.Reindex(ctx, scope, ""); err != nil {
			t.Fatal(err)
		}
		if state, priority, _ := f.taskOf(t, first.ID, 2); state != "pending" || priority != 1 {
			t.Fatalf("reindexed task = %s %d", state, priority)
		}
		if err := store.Reindex(ctx, scope, "not-a-uuid"); err == nil {
			t.Fatal("a malformed source was accepted")
		}

		// The served profile and the target cannot be retired.
		if _, err := RetireIndexProfile(ctx, f.owner, secondProfileID); err == nil || !strings.Contains(err.Error(), "serves or builds") {
			t.Fatalf("retire a served profile = %v", err)
		}
		if err := store.SetTarget(ctx, 2); err != nil {
			t.Fatal(err)
		}
		if _, err := RetireIndexProfile(ctx, f.owner, "bekko-a25m-384-v1"); err != nil {
			t.Fatalf("retire a profile nothing uses: %v", err)
		}
		var retired bool
		if err := f.owner.QueryRow(ctx, `SELECT retired_at IS NOT NULL FROM index_profiles WHERE storage_number = 1`).Scan(&retired); err != nil || !retired {
			t.Fatalf("retired = %t, %v", retired, err)
		}
		var schemas int
		if err := f.owner.QueryRow(ctx, `SELECT count(*) FROM pg_namespace WHERE nspname ~ '^idx_[0-9a-f]{32}_p1$'`).Scan(&schemas); err != nil || schemas != 0 {
			t.Fatalf("a retired profile kept %d schemas, %v", schemas, err)
		}
		if err := store.Start(ctx, scope, 1); err == nil {
			t.Fatal("a build of a retired profile was accepted")
		}
		// The first profile comes back for the other tests.
		if _, err := f.owner.Exec(ctx, `UPDATE index_profiles SET retired_at = NULL WHERE storage_number = 1`); err != nil {
			t.Fatal(err)
		}
		if _, err := f.owner.Exec(ctx, `SELECT create_index_schema(id, 1) FROM tenants`); err != nil {
			t.Fatal(err)
		}
	})
}

func TestReindexSwitchIgnoresADisabledSource(t *testing.T) {
	eachSourceCluster(t, func(t *testing.T, f *sourceFixture) {
		ctx := t.Context()
		store := NewReindexStore(f.app)
		live := f.source(t, f.a1, f.actorA, "Live")
		paused := f.source(t, f.a1, f.actorA, "Paused")
		f.record(t, f.a1, live.ID, catalogRun1, catalogEntry("a.pdf"))
		f.record(t, f.a1, paused.ID, catalogRun1, catalogEntry("b.pdf"))
		f.registerSecondProfile(t)
		scope := indexingScope(t, f.a1)
		if err := store.Start(ctx, scope, 2); err != nil {
			t.Fatal(err)
		}
		disabled := paused
		disabled.State = sources.StateDisabled
		if _, err := f.store.Update(ctx, f.a1, f.actorA, disabled, paused.UpdatedAt); err != nil {
			t.Fatal(err)
		}
		if switched, err := store.Switch(ctx, scope); err != nil || switched {
			t.Fatalf("switch with a live source pending = %t, %v", switched, err)
		}
		// Index only the task of the live source.
		tasks := NewIndexingStore(f.app)
		for {
			task, err := tasks.Claim(ctx, []int{2}, time.Minute, 10)
			if err != nil {
				t.Fatal(err)
			}
			if task.SourceID == live.ID {
				if err := tasks.Complete(ctx, task, 1); err != nil {
					t.Fatal(err)
				}
				break
			}
		}
		if switched, err := store.Switch(ctx, scope); err != nil || !switched {
			t.Fatalf("switch with only a disabled source pending = %t, %v", switched, err)
		}
	})
}

func TestReindexTargetGivesNewOrganizationsTheirProfile(t *testing.T) {
	eachSourceCluster(t, func(t *testing.T, f *sourceFixture) {
		ctx := t.Context()
		store := NewReindexStore(f.app)
		f.registerSecondProfile(t)
		if err := store.SetTarget(ctx, 2); err != nil {
			t.Fatal(err)
		}
		source := f.source(t, f.a1, f.actorA, "New")
		entry := f.record(t, f.a1, source.ID, catalogRun1, catalogEntry("a.pdf"))[0]
		if serving, err := store.Serving(ctx, indexingScope(t, f.a1)); err != nil || serving != 2 {
			t.Fatalf("a new organization serves %d, %v, want the target", serving, err)
		}
		if _, _, ok := f.taskOf(t, entry.ID, 2); !ok {
			t.Fatal("a new organization did not queue its target")
		}
		// A retired or unknown profile is never the target.
		if _, err := f.owner.Exec(ctx, `UPDATE index_profiles SET retired_at = now() WHERE storage_number = 2`); err != nil {
			t.Fatal(err)
		}
		if err := store.SetTarget(ctx, 1); err != nil {
			t.Fatal(err)
		}
		if err := store.SetTarget(ctx, 2); err == nil {
			t.Fatal("a retired profile became the target")
		}
		if err := store.SetTarget(ctx, 7); err == nil {
			t.Fatal("an unknown profile became the target")
		}
	})
}

// A retirement locks the state tables before the profile row, as their
// writers do through their foreign key: a writer in flight is waited for,
// and neither side deadlocks.
func TestRetirementWaitsForAWriterOfTheTarget(t *testing.T) {
	eachSourceCluster(t, func(t *testing.T, f *sourceFixture) {
		ctx := t.Context()
		f.registerSecondProfile(t)
		writer, err := f.app.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = writer.Rollback(ctx) }()
		// The writer holds the target table, as SetTarget does before its
		// foreign key check.
		if _, err := writer.Exec(ctx, `UPDATE index_target SET updated_at = now() WHERE false`); err != nil {
			t.Fatal(err)
		}
		retired := make(chan error, 1)
		go func() {
			_, err := RetireIndexProfile(context.Background(), f.owner, secondProfileID)
			retired <- err
		}()
		select {
		case err := <-retired:
			t.Fatalf("a retirement ran beside a writer of the target: %v", err)
		case <-time.After(300 * time.Millisecond):
		}
		if _, err := writer.Exec(ctx, `UPDATE index_target SET storage_number = 2`); err != nil {
			t.Fatalf("the writer was refused its foreign key check: %v", err)
		}
		if err := writer.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		if err := <-retired; err == nil || !strings.Contains(err.Error(), "is the target") {
			t.Fatalf("retirement of the new target = %v, want a refusal", err)
		}
	})
}

func TestReindexFailuresAndRetryStayInTheirOrganization(t *testing.T) {
	eachSourceCluster(t, func(t *testing.T, f *sourceFixture) {
		ctx := t.Context()
		store := NewReindexStore(f.app)
		tasks := NewIndexingStore(f.app)
		source := f.source(t, f.a1, f.actorA, "Failing")
		other := f.source(t, f.b1, f.actorB, "Elsewhere")
		entries := f.record(t, f.a1, source.ID, catalogRun1, catalogEntry("b.pdf"), catalogEntry("a.pdf"), catalogEntry("c.pdf"))
		f.record(t, f.b1, other.ID, catalogRun1, catalogEntry("z.pdf"))
		scope := indexingScope(t, f.a1)

		// Fail a.pdf and b.pdf, index c.pdf, and fail the document of the
		// other tenant.
		for {
			task, err := tasks.Claim(ctx, firstStorage, time.Minute, 10)
			if errors.Is(err, pipeline.ErrNothingDue) {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			if task.EntryID == entries[2].ID {
				err = tasks.Complete(ctx, task, 1)
			} else {
				err = tasks.Fail(ctx, task, pipeline.ReasonCorrupted, true, time.Minute)
			}
			if err != nil {
				t.Fatal(err)
			}
		}
		first, err := store.Failures(ctx, scope, reindex.FailureRequest{Limit: 1})
		if err != nil || len(first.Failures) != 1 || first.Failures[0].Path != "a.pdf" || first.Failures[0].Reason != "corrupted" || first.Failures[0].Storage != 1 || first.Next == "" {
			t.Fatalf("first page = %+v, %v", first, err)
		}
		second, err := store.Failures(ctx, scope, reindex.FailureRequest{After: first.Next, Limit: 1})
		if err != nil || len(second.Failures) != 1 || second.Failures[0].Path != "b.pdf" || second.Next != "" {
			t.Fatalf("second page = %+v, %v", second, err)
		}
		if _, err := store.Failures(ctx, scope, reindex.FailureRequest{After: entries[2].ID, Limit: 1}); !errors.Is(err, reindex.ErrStaleCursor) {
			t.Fatalf("a cursor that is no failure = %v, want ErrStaleCursor", err)
		}
		elsewhere, err := store.Failures(ctx, indexingScope(t, f.a2), reindex.FailureRequest{Limit: 10})
		if err != nil || len(elsewhere.Failures) != 0 {
			t.Fatalf("another organization lists %+v, %v", elsewhere, err)
		}

		// A retry makes the failures pending again, and nothing else.
		if err := store.Retry(ctx, scope); err != nil {
			t.Fatal(err)
		}
		for i, want := range []string{"pending", "pending", "indexed"} {
			if state, _, _ := f.taskOf(t, entries[i].ID, 1); state != want {
				t.Fatalf("task of %s after the retry = %s, want %s", entries[i].Path, state, want)
			}
		}
		var others string
		if err := f.owner.QueryRow(ctx, `SELECT state FROM indexing_tasks WHERE tenant_id = $1`, sourceTenantB).Scan(&others); err != nil || others != "failed" {
			t.Fatalf("the failure of another tenant = %s, %v, want it untouched", others, err)
		}
		var count int
		if err := f.owner.QueryRow(ctx, `SELECT count(*) FROM indexing_tasks WHERE tenant_id = $1`, sourceTenantA).Scan(&count); err != nil || count != 3 {
			t.Fatalf("tasks after the retry = %d, %v, want no new one", count, err)
		}
		// A disabled source keeps its failures: they wait for it.
		if err := f.appExec(t, sourceTenantA, `UPDATE indexing_tasks SET state = 'failed', reason = 'corrupted' WHERE entry_id = $1`, entries[0].ID); err != nil {
			t.Fatal(err)
		}
		disabled := source
		disabled.State = sources.StateDisabled
		current, err := f.store.Get(ctx, f.a1, source.ID)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.store.Update(ctx, f.a1, f.actorA, disabled, current.UpdatedAt); err != nil {
			t.Fatal(err)
		}
		if err := store.Retry(ctx, scope); err != nil {
			t.Fatal(err)
		}
		if state, _, _ := f.taskOf(t, entries[0].ID, 1); state != "failed" {
			t.Fatalf("a retry queued the failure of a disabled source: %s", state)
		}
		// An organization without a state has nothing to retry.
		if err := store.Retry(ctx, indexingScope(t, f.a2)); err != nil {
			t.Fatalf("retry without a state = %v", err)
		}
	})
}

// A document failed under both profiles fills a page of one with both of
// its rows: the cursor moves past the whole document.
func TestReindexFailuresKeepADocumentOnOnePage(t *testing.T) {
	eachSourceCluster(t, func(t *testing.T, f *sourceFixture) {
		ctx := t.Context()
		store, tasks := NewReindexStore(f.app), NewIndexingStore(f.app)
		source := f.source(t, f.a1, f.actorA, "Both")
		f.record(t, f.a1, source.ID, catalogRun1, catalogEntry("a.pdf"), catalogEntry("b.pdf"))
		f.registerSecondProfile(t)
		scope := indexingScope(t, f.a1)
		if err := store.Start(ctx, scope, 2); err != nil {
			t.Fatal(err)
		}
		for {
			task, err := tasks.Claim(ctx, []int{1, 2}, time.Minute, 10)
			if errors.Is(err, pipeline.ErrNothingDue) {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := tasks.Fail(ctx, task, pipeline.ReasonCorrupted, true, time.Minute); err != nil {
				t.Fatal(err)
			}
		}
		var seen []string
		after := ""
		for range 4 {
			page, err := store.Failures(ctx, scope, reindex.FailureRequest{After: after, Limit: 1})
			if err != nil {
				t.Fatal(err)
			}
			for _, failure := range page.Failures {
				seen = append(seen, failure.Path)
			}
			if page.Next == "" {
				break
			}
			after = page.Next
		}
		if strings.Join(seen, ",") != "a.pdf,a.pdf,b.pdf,b.pdf" {
			t.Fatalf("pages listed %v, want both rows of each document", seen)
		}
	})
}
