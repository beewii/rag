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

const fullInterval = 7 * 24 * time.Hour

type changeRow struct {
	Mode, State, Token string
	Discovered         bool
}

// changeRuns reads what the runs of a source keep of their changes, in the
// order they started.
func (h *syncHarness) changeRuns(t *testing.T, scope sources.Scope, sourceID string) []changeRow {
	t.Helper()
	var runs []changeRow
	asTenant(t, h.owner, scope.TenantID(), func(tx pgx.Tx) error {
		rows, err := tx.Query(context.Background(), `SELECT mode, state, COALESCE(change_token, ''), discovered_at IS NOT NULL
			FROM source_runs WHERE tenant_id = $1 AND source_id = $2 ORDER BY started_at, id`, scope.TenantID(), sourceID)
		if err != nil {
			return err
		}
		runs, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (changeRow, error) {
			var run changeRow
			return run, row.Scan(&run.Mode, &run.State, &run.Token, &run.Discovered)
		})
		return err
	})
	return runs
}

// discovered walks a complete discovery of the entries given, whose last
// page reports token, and makes the source due again.
func (h *syncHarness) discovered(t *testing.T, store *SynchronizationStore, source sources.Source, token string, providerIDs ...string) {
	t.Helper()
	claim := h.claim(t, store)
	start, err := store.Begin(t.Context(), claim, time.Hour, fullInterval)
	if err != nil || start.Run.Mode != synchronization.ModeDiscovery {
		t.Fatalf("begin = %+v, %v", start.Run, err)
	}
	page := synchronization.Page{RunID: start.Run.ID, SourceVersion: source.UpdatedAt, ChangeToken: token, Counters: synchronization.Counters{Seen: int64(len(providerIDs)), New: int64(len(providerIDs))}}
	for _, id := range providerIDs {
		page.Entries = append(page.Entries, catalogEntry(id))
	}
	if err := store.Commit(t.Context(), claim, page); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Complete(t.Context(), claim, synchronization.Sweep{RunID: start.Run.ID, SourceVersion: source.UpdatedAt, Interval: time.Hour}); err != nil {
		t.Fatal(err)
	}
	h.due(t, source.ID)
}

func TestARunReadsTheChangesSinceTheDiscoveryThatLeftAToken(t *testing.T) {
	eachSyncCluster(t, func(t *testing.T, h *syncHarness) {
		source := h.withCredential(t, h.a1, h.actorA, "Archives", h.keyring)
		_, store := h.worker(t, newPagedConnector(0), &recordingIndex{})
		h.discovered(t, store, source, "token-1", "a.pdf", "b.pdf")

		claim := h.claim(t, store)
		start, err := store.Begin(t.Context(), claim, time.Hour, fullInterval)
		if err != nil || start.Run.Mode != synchronization.ModeChanges || start.Run.ChangeToken != "token-1" || start.Run.Cursor != "" || start.Run.Discovered {
			t.Fatalf("begin = %+v, %v", start.Run, err)
		}
		changes := synchronization.Changes{RunID: start.Run.ID, SourceVersion: source.UpdatedAt, Token: "token-2", Interval: time.Hour}
		vanished, err := store.Vanished(t.Context(), claim, changes, []string{"b.pdf", "unknown.pdf"})
		if err != nil || len(vanished) != 1 {
			t.Fatalf("vanished = %v, %v", vanished, err)
		}
		// Until the page commits, the entry is kept, marked for reprocessing.
		before := h.catalog(t, h.a1, source.ID)
		if !slices.Equal(providerIDs(before), []string{"a.pdf", "b.pdf"}) || before[1].ID != vanished[0] || before[1].State != "new" {
			t.Fatalf("catalog before the commit = %+v", before)
		}
		changes.Entries, changes.Removed, changes.Counters = []catalog.Entry{catalogEntry("c.pdf")}, vanished, synchronization.Counters{Seen: 1, New: 1}
		removed, err := store.CommitChanges(t.Context(), claim, changes)
		if err != nil || removed != 1 {
			t.Fatalf("commit = %d, %v", removed, err)
		}
		if got := providerIDs(h.catalog(t, h.a1, source.ID)); !slices.Equal(got, []string{"a.pdf", "c.pdf"}) {
			t.Fatalf("catalog = %v", got)
		}
		// A page that is not the last keeps the run and its lease.
		if row := h.schedule(t, source.ID); !row.Leased {
			t.Fatalf("schedule = %+v", row)
		}
		resumed, err := store.Begin(t.Context(), claim, time.Hour, fullInterval)
		if err != nil || resumed.Run.ID != start.Run.ID || resumed.Run.Mode != synchronization.ModeChanges || resumed.Run.ChangeToken != "token-2" ||
			resumed.Run.Counters != (synchronization.Counters{Seen: 1, New: 1, Removed: 1}) {
			t.Fatalf("resumed = %+v, %v", resumed.Run, err)
		}
		last := synchronization.Changes{RunID: start.Run.ID, SourceVersion: source.UpdatedAt, Token: "token-3", Last: true, Interval: time.Hour}
		if _, err := store.CommitChanges(t.Context(), claim, last); err != nil {
			t.Fatal(err)
		}
		want := []changeRow{{"discovery", "succeeded", "token-1", true}, {"changes", "succeeded", "token-3", true}}
		if got := h.changeRuns(t, h.a1, source.ID); !slices.Equal(got, want) {
			t.Fatalf("runs = %+v", got)
		}
		if row := h.schedule(t, source.ID); row.Leased || row.Failures != 0 || row.DueIn < 59*time.Minute {
			t.Fatalf("schedule = %+v", row)
		}
		if _, err := store.CommitChanges(t.Context(), claim, last); !errors.Is(err, synchronization.ErrLeaseLost) {
			t.Fatalf("a commit after the end = %v", err)
		}
		// The next run goes on from the last token, and the console names
		// the mode of each.
		h.due(t, source.ID)
		next, err := store.Begin(t.Context(), h.claim(t, store), time.Hour, fullInterval)
		if err != nil || next.Run.Mode != synchronization.ModeChanges || next.Run.ChangeToken != "token-3" {
			t.Fatalf("next = %+v, %v", next.Run, err)
		}
		page, err := store.ListRuns(t.Context(), h.a1, source.ID, synchronization.RunListRequest{Limit: 10})
		if err != nil || len(page.Runs) != 3 || page.Runs[2].Mode != synchronization.ModeDiscovery || page.Runs[0].Mode != synchronization.ModeChanges {
			t.Fatalf("runs = %+v, %v", page.Runs, err)
		}
	})
}

func TestARunWalksADiscoveryWhenNoTokenCanBeTrusted(t *testing.T) {
	eachSyncCluster(t, func(t *testing.T, h *syncHarness) {
		mode := func(t *testing.T, store *SynchronizationStore, full time.Duration) synchronization.Run {
			t.Helper()
			claim := h.claim(t, store)
			start, err := store.Begin(t.Context(), claim, time.Hour, full)
			if err != nil {
				t.Fatal(err)
			}
			// The next case claims its own source.
			if err := store.Release(t.Context(), claim, time.Hour, false); err != nil {
				t.Fatal(err)
			}
			return start.Run
		}
		t.Run("the discovery reported none", func(t *testing.T) {
			source := h.withCredential(t, h.a1, h.actorA, "No token", h.keyring)
			_, store := h.worker(t, newPagedConnector(0), &recordingIndex{})
			h.discovered(t, store, source, "", "a.pdf")
			if run := mode(t, store, fullInterval); run.Mode != synchronization.ModeDiscovery || run.ChangeToken != "" {
				t.Fatalf("run = %+v", run)
			}
		})
		t.Run("the complete discovery is too old", func(t *testing.T) {
			source := h.withCredential(t, h.a1, h.actorA, "Old discovery", h.keyring)
			_, store := h.worker(t, newPagedConnector(0), &recordingIndex{})
			h.discovered(t, store, source, "token-1", "a.pdf")
			if run := mode(t, store, time.Nanosecond); run.Mode != synchronization.ModeDiscovery || run.ChangeToken != "" {
				t.Fatalf("run = %+v", run)
			}
		})
		t.Run("the source changed since", func(t *testing.T) {
			source := h.withCredential(t, h.a1, h.actorA, "Edited", h.keyring)
			_, store := h.worker(t, newPagedConnector(0), &recordingIndex{})
			h.discovered(t, store, source, "token-1", "a.pdf")
			asTenant(t, h.owner, h.a1.TenantID(), func(tx pgx.Tx) error {
				_, err := tx.Exec(context.Background(), `UPDATE sources SET updated_at = updated_at + interval '1 second' WHERE id = $1`, source.ID)
				return err
			})
			if run := mode(t, store, fullInterval); run.Mode != synchronization.ModeDiscovery || run.ChangeToken != "" {
				t.Fatalf("run = %+v", run)
			}
		})
		t.Run("the discovery failed before its sweep", func(t *testing.T) {
			source := h.withCredential(t, h.a1, h.actorA, "Failed sweep", h.keyring)
			_, store := h.worker(t, newPagedConnector(0), &recordingIndex{})
			claim := h.claim(t, store)
			start, err := store.Begin(t.Context(), claim, time.Hour, fullInterval)
			if err != nil {
				t.Fatal(err)
			}
			if err := store.Commit(t.Context(), claim, synchronization.Page{RunID: start.Run.ID, SourceVersion: source.UpdatedAt, ChangeToken: "token-1",
				Entries: []catalog.Entry{catalogEntry("a.pdf")}, Counters: synchronization.Counters{Seen: 1, New: 1}}); err != nil {
				t.Fatal(err)
			}
			if err := store.Fail(t.Context(), claim, synchronization.Failure{RunID: start.Run.ID, Reason: synchronization.ReasonFailed}); err != nil {
				t.Fatal(err)
			}
			if got := h.changeRuns(t, h.a1, source.ID); !slices.Equal(got, []changeRow{{"discovery", "failed", "", false}}) {
				t.Fatalf("runs = %+v", got)
			}
			h.due(t, source.ID)
			if run := mode(t, store, fullInterval); run.Mode != synchronization.ModeDiscovery {
				t.Fatalf("run = %+v", run)
			}
		})
	})
}

func TestAChangeTokenIsBoundToTheEndOfADiscovery(t *testing.T) {
	eachSyncCluster(t, func(t *testing.T, h *syncHarness) {
		source := h.withCredential(t, h.a1, h.actorA, "Archives", h.keyring)
		_, store := h.worker(t, newPagedConnector(0), &recordingIndex{})
		claim := h.claim(t, store)
		start, err := store.Begin(t.Context(), claim, time.Hour, fullInterval)
		if err != nil {
			t.Fatal(err)
		}
		page := synchronization.Page{RunID: start.Run.ID, SourceVersion: source.UpdatedAt, Next: "k:a", ChangeToken: "token-1"}
		if err := store.Commit(t.Context(), claim, page); err == nil {
			t.Fatal("a page that is not the last kept a change token")
		}
		page.Next, page.ChangeToken = "", string(make([]byte, synchronization.MaxChangeTokenBytes+1))
		if err := store.Commit(t.Context(), claim, page); err == nil {
			t.Fatal("a change token longer than a run keeps was committed")
		}
	})
}

func TestAFailedRunOfChangesResumesAfterItsLastCommittedPage(t *testing.T) {
	eachSyncCluster(t, func(t *testing.T, h *syncHarness) {
		source := h.withCredential(t, h.a1, h.actorA, "Archives", h.keyring)
		_, store := h.worker(t, newPagedConnector(0), &recordingIndex{})
		h.discovered(t, store, source, "token-1", "a.pdf")
		claim := h.claim(t, store)
		start, err := store.Begin(t.Context(), claim, time.Hour, fullInterval)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.CommitChanges(t.Context(), claim, synchronization.Changes{RunID: start.Run.ID, SourceVersion: source.UpdatedAt, Token: "token-2",
			Entries: []catalog.Entry{catalogEntry("b.pdf")}, Counters: synchronization.Counters{Seen: 1, New: 1}}); err != nil {
			t.Fatal(err)
		}
		if err := store.Fail(t.Context(), claim, synchronization.Failure{RunID: start.Run.ID, Reason: synchronization.ReasonUnreachable}); err != nil {
			t.Fatal(err)
		}
		if got := h.changeRuns(t, h.a1, source.ID); len(got) != 2 || got[1] != (changeRow{"changes", "failed", "token-2", true}) {
			t.Fatalf("runs = %+v", got)
		}
		h.due(t, source.ID)
		next, err := store.Begin(t.Context(), h.claim(t, store), time.Hour, fullInterval)
		if err != nil || next.Run.Mode != synchronization.ModeChanges || next.Run.ChangeToken != "token-2" || next.Run.ID == start.Run.ID {
			t.Fatalf("next = %+v, %v", next.Run, err)
		}
	})
}

func TestRefusedChangesTurnTheRunIntoADiscovery(t *testing.T) {
	eachSyncCluster(t, func(t *testing.T, h *syncHarness) {
		source := h.withCredential(t, h.a1, h.actorA, "Archives", h.keyring)
		_, store := h.worker(t, newPagedConnector(0), &recordingIndex{})
		h.discovered(t, store, source, "token-1", "a.pdf")
		claim := h.claim(t, store)
		start, err := store.Begin(t.Context(), claim, time.Hour, fullInterval)
		if err != nil || start.Run.Mode != synchronization.ModeChanges {
			t.Fatalf("begin = %+v, %v", start.Run, err)
		}
		if err := store.Restart(t.Context(), claim, start.Run.ID); err != nil {
			t.Fatal(err)
		}
		if got := h.changeRuns(t, h.a1, source.ID); len(got) != 2 || got[1] != (changeRow{"discovery", "running", "", false}) {
			t.Fatalf("runs = %+v", got)
		}
		// The run now commits discovery pages, and no page of changes.
		if _, err := store.CommitChanges(t.Context(), claim, synchronization.Changes{RunID: start.Run.ID, SourceVersion: source.UpdatedAt, Token: "token-2", Last: true}); !errors.Is(err, synchronization.ErrLeaseLost) {
			t.Fatalf("a page of changes of a discovery = %v", err)
		}
		if err := store.Commit(t.Context(), claim, synchronization.Page{RunID: start.Run.ID, SourceVersion: source.UpdatedAt, ChangeToken: "token-9",
			Entries: []catalog.Entry{catalogEntry("a.pdf")}, Counters: synchronization.Counters{Seen: 1, Unchanged: 1}}); err != nil {
			t.Fatal(err)
		}
		if _, err := store.Complete(t.Context(), claim, synchronization.Sweep{RunID: start.Run.ID, SourceVersion: source.UpdatedAt, Interval: time.Hour}); err != nil {
			t.Fatal(err)
		}
		if got := h.changeRuns(t, h.a1, source.ID); got[1] != (changeRow{"discovery", "succeeded", "token-9", true}) {
			t.Fatalf("runs = %+v", got)
		}
	})
}

func TestAPageOfChangesIsAllOrNothing(t *testing.T) {
	eachSyncCluster(t, func(t *testing.T, h *syncHarness) {
		source := h.withCredential(t, h.a1, h.actorA, "Archives", h.keyring)
		_, store := h.worker(t, newPagedConnector(0), &recordingIndex{})
		h.discovered(t, store, source, "token-1", "a.pdf")
		claim := h.claim(t, store)
		start, err := store.Begin(t.Context(), claim, time.Hour, fullInterval)
		if err != nil {
			t.Fatal(err)
		}
		entry := h.catalog(t, h.a1, source.ID)[0].ID
		changes := synchronization.Changes{RunID: start.Run.ID, SourceVersion: source.UpdatedAt.Add(time.Second), Token: "token-2", Last: true,
			Entries: []catalog.Entry{catalogEntry("b.pdf")}, Removed: []string{entry}}
		if _, err := store.Vanished(t.Context(), claim, changes, []string{"a.pdf"}); !errors.Is(err, synchronization.ErrSourceChanged) {
			t.Fatalf("vanished for a stale version = %v", err)
		}
		if _, err := store.CommitChanges(t.Context(), claim, changes); !errors.Is(err, synchronization.ErrSourceChanged) {
			t.Fatalf("commit of a stale version = %v", err)
		}
		changes.SourceVersion, changes.Token = source.UpdatedAt, ""
		if _, err := store.CommitChanges(t.Context(), claim, changes); err == nil {
			t.Fatal("a page without a token was committed")
		}
		changes.Token, changes.RunID = "token-2", "94000000-0000-4000-8000-0000000000ff"
		if _, err := store.CommitChanges(t.Context(), claim, changes); !errors.Is(err, synchronization.ErrLeaseLost) {
			t.Fatalf("commit of another run = %v", err)
		}
		if got := providerIDs(h.catalog(t, h.a1, source.ID)); !slices.Equal(got, []string{"a.pdf"}) {
			t.Fatalf("a refused page changed the catalog: %v", got)
		}
		if got := h.changeRuns(t, h.a1, source.ID); got[1] != (changeRow{"changes", "running", "token-1", true}) {
			t.Fatalf("a refused page moved the run: %+v", got)
		}
		// Another organization of the tenant removes nothing here.
		other := synchronization.Claim{Scope: h.a2, SourceID: claim.SourceID, Token: claim.Token, Lease: claim.Lease}
		if _, err := store.CommitChanges(t.Context(), other, synchronization.Changes{RunID: start.Run.ID, SourceVersion: source.UpdatedAt, Token: "token-2", Removed: []string{entry}}); err == nil {
			t.Fatal("another organization committed a page")
		}
		if got := providerIDs(h.catalog(t, h.a1, source.ID)); !slices.Equal(got, []string{"a.pdf"}) {
			t.Fatalf("catalog = %v", got)
		}
	})
}
