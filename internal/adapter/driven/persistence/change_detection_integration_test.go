//go:build integration

package persistence

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/beewii/rag/internal/core/sources/catalog"
	sources "github.com/beewii/rag/internal/core/sources/domain"
	"github.com/beewii/rag/internal/core/sources/synchronization"
)

// byProvider indexes catalog rows by provider identifier.
func byProvider(entries []catalogRow) map[string]catalogRow {
	found := make(map[string]catalogRow, len(entries))
	for _, entry := range entries {
		found[entry.ProviderID] = entry
	}
	return found
}

type sweepRun struct {
	ID, State                                   string
	Seen, New, Changed, Unchanged, Missed, Gone int64
}

func (h *syncHarness) lastRun(t *testing.T, sourceID string) sweepRun {
	t.Helper()
	var run sweepRun
	asTenant(t, h.owner, sourceTenantA, func(tx pgx.Tx) error {
		return tx.QueryRow(context.Background(), `SELECT id::text, state, items_seen, items_new, items_changed, items_unchanged, items_newly_missed, items_removed
			FROM source_runs WHERE tenant_id = $1 AND source_id = $2 ORDER BY started_at DESC, id LIMIT 1`, sourceTenantA, sourceID).
			Scan(&run.ID, &run.State, &run.Seen, &run.New, &run.Changed, &run.Unchanged, &run.Missed, &run.Gone)
	})
	return run
}

func TestAnEntryLeavesTheCatalogAfterTwoCompleteDiscoveriesOmitIt(t *testing.T) {
	eachSyncCluster(t, func(t *testing.T, h *syncHarness) {
		source := h.withCredential(t, h.a1, h.actorA, "Archives", h.keyring)
		connector := newPagedConnector(150)
		index := &recordingIndex{}
		worker, store := h.worker(t, connector, index)
		run := func() sweepRun {
			t.Helper()
			h.due(t, source.ID)
			worker.Process(t.Context(), h.claim(t, store))
			return h.lastRun(t, source.ID)
		}
		if first := run(); first.State != "succeeded" || first.New != 150 || first.Missed != 0 {
			t.Fatalf("first run = %+v", first)
		}
		original := byProvider(h.catalog(t, h.a1, source.ID))

		// The second discovery omits thirty documents, changes one and
		// renames none: the thirty are missed, not removed.
		for i := 120; i < 150; i++ {
			connector.gone[docID(i)] = true
		}
		connector.versions["doc-005"] = `"etag-new"`
		second := run()
		if second.State != "succeeded" || second.Seen != 120 || second.New != 0 || second.Changed != 1 || second.Unchanged != 119 || second.Missed != 30 || second.Gone != 0 {
			t.Fatalf("second run = %+v", second)
		}
		entries := byProvider(h.catalog(t, h.a1, source.ID))
		if len(entries) != 150 || !entries["doc-130"].Missed || entries["doc-130"].State != "new" || entries["doc-010"].Missed {
			t.Fatalf("after the second run: %d entries, doc-130 %+v", len(entries), entries["doc-130"])
		}
		// doc-005 was never processed, so its change keeps it new.
		if entries["doc-005"].State != "new" || entries["doc-005"].Version != `"etag-new"` || entries["doc-005"].ID != original["doc-005"].ID {
			t.Fatalf("doc-005 = %+v", entries["doc-005"])
		}

		// A failed discovery marks nothing and removes nothing.
		connector.fail["k:doc-099"] = unreachable{}
		if failed := run(); failed.State != "failed" || failed.Missed != 0 || failed.Gone != 0 {
			t.Fatalf("failed run = %+v", failed)
		}
		if len(h.catalog(t, h.a1, source.ID)) != 150 {
			t.Fatal("a failed run removed entries")
		}
		delete(connector.fail, "k:doc-099")

		// One document comes back: it loses the marker and keeps its state.
		// The other twenty-nine leave the catalog with their index content.
		delete(connector.gone, "doc-149")
		third := run()
		if third.State != "succeeded" || third.Gone != 29 || third.Missed != 0 || third.Seen != 121 {
			t.Fatalf("third run = %+v", third)
		}
		entries = byProvider(h.catalog(t, h.a1, source.ID))
		if len(entries) != 121 {
			t.Fatalf("catalog holds %d entries, want 121", len(entries))
		}
		if back := entries["doc-149"]; back.Missed || back.State != "new" || back.ID != original["doc-149"].ID {
			t.Fatalf("doc-149 = %+v", back)
		}
		if _, kept := entries["doc-130"]; kept {
			t.Fatal("doc-130 is still in the catalog")
		}
		var removedIDs []string
		for i := 120; i < 149; i++ {
			removedIDs = append(removedIDs, original[docID(i)].ID)
		}
		slices.Sort(removedIDs)
		deleted := slices.Clone(index.deleted)
		slices.Sort(deleted)
		if !slices.Equal(deleted, removedIDs) {
			t.Fatalf("index deletions = %d, want the UUIDs of the 29 removed entries", len(deleted))
		}
	})
}

func TestAnEmptySourceEmptiesItsCatalogInTwoDiscoveries(t *testing.T) {
	eachSyncCluster(t, func(t *testing.T, h *syncHarness) {
		source := h.withCredential(t, h.a1, h.actorA, "Archives", h.keyring)
		connector := newPagedConnector(20)
		worker, store := h.worker(t, connector, &recordingIndex{})
		worker.Process(t.Context(), h.claim(t, store))
		connector.items = 0
		h.due(t, source.ID)
		worker.Process(t.Context(), h.claim(t, store))
		if run := h.lastRun(t, source.ID); run.State != "succeeded" || run.Seen != 0 || run.Missed != 20 {
			t.Fatalf("first empty discovery = %+v", run)
		}
		if entries := h.catalog(t, h.a1, source.ID); len(entries) != 20 {
			t.Fatalf("one empty discovery removed entries: %d left", len(entries))
		}
		h.due(t, source.ID)
		worker.Process(t.Context(), h.claim(t, store))
		if run := h.lastRun(t, source.ID); run.State != "succeeded" || run.Gone != 20 {
			t.Fatalf("second empty discovery = %+v", run)
		}
		if entries := h.catalog(t, h.a1, source.ID); len(entries) != 0 {
			t.Fatalf("%d entries left", len(entries))
		}
	})
}

func TestAnInterruptedSweepResumesWithoutWalkingTheSourceAgain(t *testing.T) {
	eachSyncCluster(t, func(t *testing.T, h *syncHarness) {
		source := h.withCredential(t, h.a1, h.actorA, "Archives", h.keyring)
		connector := newPagedConnector(10)
		worker, store := h.worker(t, connector, &recordingIndex{})
		worker.Process(t.Context(), h.claim(t, store))
		connector.gone["doc-003"] = true
		h.due(t, source.ID)
		worker.Process(t.Context(), h.claim(t, store))

		// The third discovery would remove doc-003, but the index refuses.
		failing, failingStore := h.worker(t, connector, &recordingIndex{err: errors.New("index unavailable")})
		h.due(t, source.ID)
		failing.Process(t.Context(), h.claim(t, failingStore))
		stuck := h.lastRun(t, source.ID)
		if stuck.State != "running" || stuck.Gone != 0 {
			t.Fatalf("run after an index failure = %+v", stuck)
		}
		if entries := byProvider(h.catalog(t, h.a1, source.ID)); !entries["doc-003"].Missed {
			t.Fatal("doc-003 left the catalog before its index content")
		}
		walked := len(connector.seen())

		index := &recordingIndex{}
		resumed, resumedStore := h.worker(t, connector, index)
		h.due(t, source.ID)
		resumed.Process(t.Context(), h.claim(t, resumedStore))
		if len(connector.seen()) != walked {
			t.Fatalf("the resumed run walked the source again: %v", connector.seen()[walked:])
		}
		done := h.lastRun(t, source.ID)
		if done.ID != stuck.ID || done.State != "succeeded" || done.Gone != 1 || done.Seen != 9 || len(index.deleted) != 1 {
			t.Fatalf("resumed run = %+v, index deletions = %v", done, index.deleted)
		}
	})
}

func TestARemovalNeverReachesAnEntrySeenSince(t *testing.T) {
	eachSyncCluster(t, func(t *testing.T, h *syncHarness) {
		source := h.withCredential(t, h.a1, h.actorA, "Archives", h.keyring)
		connector := newPagedConnector(3)
		worker, store := h.worker(t, connector, &recordingIndex{})
		worker.Process(t.Context(), h.claim(t, store))
		connector.gone["doc-001"] = true
		h.due(t, source.ID)
		worker.Process(t.Context(), h.claim(t, store))
		missedID := byProvider(h.catalog(t, h.a1, source.ID))["doc-001"].ID

		// A run that saw doc-001 again cannot remove it, and a run that has
		// not walked its discovery cannot remove anything.
		delete(connector.gone, "doc-001")
		h.due(t, source.ID)
		claim := h.claim(t, store)
		start, err := store.Begin(t.Context(), claim, 0, 7*24*time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		sweep := synchronization.Sweep{RunID: start.Run.ID, SourceVersion: start.Source.UpdatedAt}
		if _, err := store.Remove(t.Context(), claim, sweep, []string{missedID}); err == nil {
			t.Fatal("a run removed entries before walking its discovery")
		}
		if err := store.Release(t.Context(), claim, 0, false); err != nil {
			t.Fatal(err)
		}
		worker.Process(t.Context(), h.claim(t, store))
		entry := byProvider(h.catalog(t, h.a1, source.ID))["doc-001"]
		if entry.ID != missedID || entry.Missed {
			t.Fatalf("doc-001 = %+v", entry)
		}
		if run := h.lastRun(t, source.ID); run.Gone != 0 || run.Missed != 0 {
			t.Fatalf("run = %+v", run)
		}
	})
}

func TestASourceEditedAfterItsDiscoveryKeepsItsIndexContent(t *testing.T) {
	eachSyncCluster(t, func(t *testing.T, h *syncHarness) {
		source := h.withCredential(t, h.a1, h.actorA, "Archives", h.keyring)
		connector := newPagedConnector(3)
		worker, store := h.worker(t, connector, &recordingIndex{})
		worker.Process(t.Context(), h.claim(t, store))
		connector.gone["doc-001"] = true
		h.due(t, source.ID)
		worker.Process(t.Context(), h.claim(t, store))
		entries := byProvider(h.catalog(t, h.a1, source.ID))

		// A third discovery walks its pages, then the source is edited
		// before its sweep.
		h.due(t, source.ID)
		claim := h.claim(t, store)
		start, err := store.Begin(t.Context(), claim, time.Hour, 7*24*time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		seen := []catalog.Entry{catalogEntry("doc-000"), catalogEntry("doc-002")}
		seen[0].Version, seen[1].Version = entries["doc-000"].Version, entries["doc-002"].Version
		if err := store.Commit(t.Context(), claim, synchronization.Page{RunID: start.Run.ID, SourceVersion: source.UpdatedAt, Entries: seen}); err != nil {
			t.Fatal(err)
		}
		sweep := synchronization.Sweep{RunID: start.Run.ID, SourceVersion: source.UpdatedAt, Interval: time.Hour}
		ids, err := store.Removable(t.Context(), claim, sweep, 10)
		if err != nil || len(ids) != 1 || ids[0] != entries["doc-001"].ID {
			t.Fatalf("removable = %v, %v", ids, err)
		}
		edited := source
		edited.Name = "Edited archives"
		updated, err := h.store.Update(t.Context(), h.a1, h.actorA, edited, source.UpdatedAt)
		if err != nil {
			t.Fatal(err)
		}
		// No index content is deleted for the edited source...
		if _, err := store.Removable(t.Context(), claim, sweep, 10); !errors.Is(err, synchronization.ErrSourceChanged) {
			t.Fatalf("removable after an edit = %v", err)
		}
		// ...but a removal whose index content is already gone completes.
		if removed, err := store.Remove(t.Context(), claim, sweep, ids); err != nil || removed != 1 {
			t.Fatalf("remove after an edit = %d, %v", removed, err)
		}
		if _, err := store.Complete(t.Context(), claim, sweep); !errors.Is(err, synchronization.ErrSourceChanged) {
			t.Fatalf("complete after an edit = %v", err)
		}

		// A disabled source deletes no index content either.
		off := updated
		off.State = sources.StateDisabled
		if _, err := h.store.Update(t.Context(), h.a1, h.actorA, off, updated.UpdatedAt); err != nil {
			t.Fatal(err)
		}
		sweep.SourceVersion = updated.UpdatedAt
		if _, err := store.Removable(t.Context(), claim, sweep, 10); !errors.Is(err, synchronization.ErrInactive) {
			t.Fatalf("removable for a disabled source = %v", err)
		}
	})
}

func TestAnEntryWhoseRemovalStoppedHalfwayIsProcessedAgain(t *testing.T) {
	eachSyncCluster(t, func(t *testing.T, h *syncHarness) {
		source := h.withCredential(t, h.a1, h.actorA, "Archives", h.keyring)
		connector := newPagedConnector(4)
		worker, store := h.worker(t, connector, &recordingIndex{})
		worker.Process(t.Context(), h.claim(t, store))
		if err := h.appExec(t, sourceTenantA, `UPDATE catalog_entries SET content_state = 'unchanged'`); err != nil {
			t.Fatal(err)
		}
		connector.gone["doc-001"], connector.gone["doc-002"] = true, true
		h.due(t, source.ID)
		worker.Process(t.Context(), h.claim(t, store))

		// The third sweep deletes the index content of one entry, then the
		// index fails: both entries stay, missed.
		halfway := &recordingIndex{failAfter: 1}
		stopped, stoppedStore := h.worker(t, connector, halfway)
		h.due(t, source.ID)
		stopped.Process(t.Context(), h.claim(t, stoppedStore))
		if len(halfway.deleted) != 1 || len(h.catalog(t, h.a1, source.ID)) != 4 {
			t.Fatalf("index deletions = %v, catalog = %d", halfway.deleted, len(h.catalog(t, h.a1, source.ID)))
		}

		// The source is edited and both documents come back unchanged: the
		// restarted run walks the source again and keeps the entries, which
		// must be processed again since one lost its index content.
		current, err := h.store.Get(t.Context(), h.a1, source.ID)
		if err != nil {
			t.Fatal(err)
		}
		current.Name = "Edited archives"
		if _, err := h.store.Update(t.Context(), h.a1, h.actorA, current, current.UpdatedAt); err != nil {
			t.Fatal(err)
		}
		delete(connector.gone, "doc-001")
		delete(connector.gone, "doc-002")
		h.due(t, source.ID)
		worker.Process(t.Context(), h.claim(t, store))
		entries := byProvider(h.catalog(t, h.a1, source.ID))
		for _, id := range []string{"doc-001", "doc-002"} {
			if entries[id].Missed || entries[id].State != "changed" {
				t.Fatalf("%s = %+v, want an entry pending reprocessing", id, entries[id])
			}
		}
		if entries["doc-000"].State != "unchanged" {
			t.Fatalf("doc-000 = %+v", entries["doc-000"])
		}
	})
}
