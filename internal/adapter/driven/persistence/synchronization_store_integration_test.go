//go:build integration

package persistence

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/golang-migrate/migrate/v4"
	"github.com/jackc/pgx/v5"

	"github.com/beewii/rag/internal/core/sources/catalog"
	"github.com/beewii/rag/internal/core/sources/credential"
	sources "github.com/beewii/rag/internal/core/sources/domain"
	"github.com/beewii/rag/internal/core/sources/port/driven"
	"github.com/beewii/rag/internal/core/sources/synchronization"
	"github.com/beewii/rag/internal/core/tenancy/domain"
)

// pagedConnector lists items doc-000, doc-001... in order. Its cursor is the
// last identifier of a page; a cursor it did not issue is refused.
type pagedConnector struct {
	mu    sync.Mutex
	items int
	// hold blocks the page at a cursor until the channel is closed.
	hold map[string]chan struct{}
	// fail fails the page at a cursor.
	fail map[string]error
	// late adds an item to the page at a cursor.
	late map[string]string
	// gone hides items, and versions replaces the version of others.
	gone     map[string]bool
	versions map[string]string
	cursors  []string
	reached  chan string
}

func newPagedConnector(items int) *pagedConnector {
	return &pagedConnector{items: items, hold: map[string]chan struct{}{}, fail: map[string]error{}, late: map[string]string{},
		gone: map[string]bool{}, versions: map[string]string{}, reached: make(chan string, 64)}
}

func (c *pagedConnector) Capabilities() sources.Capabilities { return sources.Capabilities{} }
func (c *pagedConnector) Test(context.Context, sources.Scope, sources.Source, sources.Credential) sources.TestOutcome {
	return sources.TestSucceeded
}
func (c *pagedConnector) Open(context.Context, sources.Scope, sources.Source, sources.Credential, string) (io.ReadCloser, error) {
	return nil, errors.New("not used")
}

func docID(i int) string { return fmt.Sprintf("doc-%03d", i) }

func (c *pagedConnector) Discover(ctx context.Context, _ sources.Scope, _ sources.Source, secret sources.Credential, cursor string, limit int) (sources.Page, error) {
	if secret.S3 == nil || secret.S3.SecretAccessKey != credentialCanary {
		return sources.Page{}, errors.New("credential not opened")
	}
	c.mu.Lock()
	c.cursors = append(c.cursors, cursor)
	hold, fail, late := c.hold[cursor], c.fail[cursor], c.late[cursor]
	var listed []sources.Item
	for i := range c.items {
		if c.gone[docID(i)] {
			continue
		}
		version := fmt.Sprintf(`"etag-%d"`, i)
		if replaced, ok := c.versions[docID(i)]; ok {
			version = replaced
		}
		listed = append(listed, sources.Item{ID: docID(i), Name: docID(i) + ".pdf", Path: "reports/" + docID(i) + ".pdf",
			Size: int64(i), ModifiedAt: time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC), Version: version})
	}
	c.mu.Unlock()
	c.reached <- cursor
	if hold != nil {
		select {
		case <-hold:
		case <-ctx.Done():
			return sources.Page{}, ctx.Err()
		}
	}
	if fail != nil {
		return sources.Page{}, fail
	}
	start := 0
	if cursor != "" {
		after, ok := strings.CutPrefix(cursor, "k:")
		if !ok {
			return sources.Page{}, sources.ErrCursorRefused
		}
		for start < len(listed) && listed[start].ID <= after {
			start++
		}
	}
	end := min(start+limit, len(listed))
	page := sources.Page{Items: listed[start:end]}
	if late != "" {
		page.Items = append(page.Items, sources.Item{ID: late, Name: late, Path: late, ModifiedAt: time.Now()})
	}
	if end < len(listed) {
		page.Next = "k:" + listed[end-1].ID
	}
	return page, nil
}

func (c *pagedConnector) seen() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.cursors)
}

type unreachable struct{}

func (unreachable) Error() string                { return "provider said: host private.example refused" }
func (unreachable) Outcome() sources.TestOutcome { return sources.TestUnreachable }

type recordingIndex struct {
	mu      sync.Mutex
	deleted []string
	err     error
	// failAfter, when positive, fails every deletion after that many.
	failAfter int
}

func (i *recordingIndex) Delete(_ context.Context, _ sources.Scope, id string) error {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.err != nil || (i.failAfter > 0 && len(i.deleted) >= i.failAfter) {
		return errors.New("index unavailable")
	}
	i.deleted = append(i.deleted, id)
	return nil
}

const syncLease = time.Minute

type syncHarness struct {
	*sourceFixture
	keyring *credential.Keyring
}

func eachSyncCluster(t *testing.T, test func(t *testing.T, h *syncHarness)) {
	eachSourceCluster(t, func(t *testing.T, f *sourceFixture) {
		test(t, &syncHarness{sourceFixture: f, keyring: testKeyring(t, "k1")})
	})
}

// worker builds a worker of its own pool, as another process would.
func (h *syncHarness) worker(t *testing.T, connector driven.Connector, index synchronization.Index) (*synchronization.Worker, *SynchronizationStore) {
	t.Helper()
	pool := journalPool(t, h.platformStoreFixture, "rag_app")
	store := NewSynchronizationStore(pool)
	worker, err := synchronization.NewWorker(store, NewCatalogStore(pool), NewSourceStore(pool), h.keyring,
		map[sources.Provider]driven.Connector{sources.ProviderS3: connector}, index, slog.New(slog.DiscardHandler), synchronization.Options{
			Interval: time.Hour, FullInterval: 7 * 24 * time.Hour, Concurrency: 4, TenantConcurrency: 2, Lease: syncLease, MaxBackoff: 6 * time.Hour,
			RunRetention: 24 * time.Hour, Poll: 10 * time.Millisecond,
		})
	if err != nil {
		t.Fatal(err)
	}
	return worker, store
}

func (h *syncHarness) claim(t *testing.T, store *SynchronizationStore) synchronization.Claim {
	t.Helper()
	claim, err := store.Claim(t.Context(), syncLease, 2)
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	return claim
}

// due makes a source due now.
func (h *syncHarness) due(t *testing.T, sourceID string) {
	t.Helper()
	if _, err := h.owner.Exec(t.Context(), `UPDATE source_schedules SET next_due_at = now() WHERE source_id = $1`, sourceID); err != nil {
		t.Fatal(err)
	}
}

type runRow struct {
	ID, Trigger, State, Reason, Cursor string
	Seen, New                          int64
}

func (h *syncHarness) runs(t *testing.T, scope sources.Scope, sourceID string) []runRow {
	t.Helper()
	var runs []runRow
	asTenant(t, h.owner, scope.TenantID(), func(tx pgx.Tx) error {
		rows, err := tx.Query(context.Background(), `SELECT id::text, trigger, state, COALESCE(reason, ''), COALESCE(cursor, ''), items_seen, items_new
			FROM source_runs WHERE tenant_id = $1 AND source_id = $2 ORDER BY started_at, id`, scope.TenantID(), sourceID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var run runRow
			if err := rows.Scan(&run.ID, &run.Trigger, &run.State, &run.Reason, &run.Cursor, &run.Seen, &run.New); err != nil {
				return err
			}
			runs = append(runs, run)
		}
		return rows.Err()
	})
	return runs
}

type catalogRow struct {
	ID, ProviderID, Name, Path, Version, State, Run string
	Size                                            int64
	Missed                                          bool
}

func (h *syncHarness) catalog(t *testing.T, scope sources.Scope, sourceID string) []catalogRow {
	t.Helper()
	var entries []catalogRow
	asTenant(t, h.owner, scope.TenantID(), func(tx pgx.Tx) error {
		rows, err := tx.Query(context.Background(), `SELECT id::text, provider_id, name, path, version, content_state, last_seen_run_id::text, size, missed
			FROM catalog_entries WHERE tenant_id = $1 AND source_id = $2 ORDER BY provider_id`, scope.TenantID(), sourceID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var e catalogRow
			if err := rows.Scan(&e.ID, &e.ProviderID, &e.Name, &e.Path, &e.Version, &e.State, &e.Run, &e.Size, &e.Missed); err != nil {
				return err
			}
			entries = append(entries, e)
		}
		return rows.Err()
	})
	return entries
}

type scheduleRow struct {
	Failures         int
	Manual, Leased   bool
	Removed, Present bool
	DueIn            time.Duration
}

func (h *syncHarness) schedule(t *testing.T, sourceID string) scheduleRow {
	t.Helper()
	var row scheduleRow
	var due float64
	err := h.owner.QueryRow(t.Context(), `SELECT failures, manual, lease_token IS NOT NULL, removed_at IS NOT NULL, extract(epoch FROM next_due_at - now())
		FROM source_schedules WHERE source_id = $1`, sourceID).Scan(&row.Failures, &row.Manual, &row.Leased, &row.Removed, &due)
	if errors.Is(err, pgx.ErrNoRows) {
		return row
	}
	if err != nil {
		t.Fatal(err)
	}
	row.Present, row.DueIn = true, time.Duration(due*float64(time.Second))
	return row
}

func providerIDs(entries []catalogRow) []string {
	ids := make([]string, len(entries))
	for i, entry := range entries {
		ids[i] = entry.ProviderID
	}
	return ids
}

func wantDocs(n int) []string {
	ids := make([]string, n)
	for i := range n {
		ids[i] = docID(i)
	}
	return ids
}

// drain forgets the cursors the connector reached so far.
func (c *pagedConnector) drain() {
	for len(c.reached) > 0 {
		<-c.reached
	}
}

// waitFor waits until the connector reaches a cursor.
func waitFor(t *testing.T, connector *pagedConnector, cursor string) {
	t.Helper()
	timeout := time.After(10 * time.Second)
	for {
		select {
		case reached := <-connector.reached:
			if reached == cursor {
				return
			}
		case <-timeout:
			t.Fatalf("the connector never reached cursor %q", cursor)
		}
	}
}

func TestSynchronizationDiscoversASourcePageByPage(t *testing.T) {
	eachSyncCluster(t, func(t *testing.T, h *syncHarness) {
		source := h.withCredential(t, h.a1, h.actorA, "Archives", h.keyring)
		if row := h.schedule(t, source.ID); !row.Present || row.DueIn > 0 {
			t.Fatalf("a new source is not due at once: %+v", row)
		}
		connector := newPagedConnector(250)
		worker, store := h.worker(t, connector, &recordingIndex{})
		worker.Process(t.Context(), h.claim(t, store))

		if got := connector.seen(); !slices.Equal(got, []string{"", "k:doc-099", "k:doc-199"}) {
			t.Fatalf("cursors = %v", got)
		}
		runs := h.runs(t, h.a1, source.ID)
		if len(runs) != 1 || runs[0].State != "succeeded" || runs[0].Trigger != "scheduled" || runs[0].Cursor != "" || runs[0].Seen != 250 || runs[0].New != 250 {
			t.Fatalf("runs = %+v", runs)
		}
		entries := h.catalog(t, h.a1, source.ID)
		if !slices.Equal(providerIDs(entries), wantDocs(250)) {
			t.Fatalf("catalog holds %d entries", len(entries))
		}
		for _, entry := range entries {
			if entry.Run != runs[0].ID || entry.State != "new" || entry.Missed {
				t.Fatalf("entry = %+v", entry)
			}
		}
		if row := h.schedule(t, source.ID); row.Leased || row.Failures != 0 || row.DueIn < 59*time.Minute {
			t.Fatalf("schedule after a run = %+v", row)
		}
		if _, err := store.Claim(t.Context(), syncLease, 2); !errors.Is(err, synchronization.ErrNothingDue) {
			t.Fatalf("a synchronized source is due again: %v", err)
		}
	})
}

func TestSynchronizationResumesAnInterruptedRun(t *testing.T) {
	eachSyncCluster(t, func(t *testing.T, h *syncHarness) {
		source := h.withCredential(t, h.a1, h.actorA, "Archives", h.keyring)
		first := newPagedConnector(250)
		first.hold["k:doc-099"] = make(chan struct{})
		worker, store := h.worker(t, first, &recordingIndex{})
		ctx, stop := context.WithCancel(t.Context())
		done := make(chan struct{})
		claim := h.claim(t, store)
		go func() {
			worker.Process(ctx, claim)
			close(done)
		}()
		waitFor(t, first, "k:doc-099")
		stop()
		<-done
		runs := h.runs(t, h.a1, source.ID)
		if len(runs) != 1 || runs[0].State != "running" || runs[0].Cursor != "k:doc-099" || runs[0].Seen != 100 {
			t.Fatalf("interrupted run = %+v", runs)
		}
		if row := h.schedule(t, source.ID); row.Leased || row.DueIn > 0 {
			t.Fatalf("an interrupted run kept its lease: %+v", row)
		}

		// Another process resumes the same run from its last committed page.
		second := newPagedConnector(250)
		worker, store = h.worker(t, second, &recordingIndex{})
		worker.Process(t.Context(), h.claim(t, store))
		if got := second.seen(); !slices.Equal(got, []string{"k:doc-099", "k:doc-199"}) {
			t.Fatalf("resumed cursors = %v", got)
		}
		resumed := h.runs(t, h.a1, source.ID)
		if len(resumed) != 1 || resumed[0].ID != runs[0].ID || resumed[0].State != "succeeded" || resumed[0].Seen != 250 {
			t.Fatalf("resumed run = %+v", resumed)
		}
		if entries := h.catalog(t, h.a1, source.ID); !slices.Equal(providerIDs(entries), wantDocs(250)) {
			t.Fatalf("catalog after resuming holds %d entries", len(entries))
		}
	})
}

func TestSynchronizationAfterALeaseExpiryFencesTheLateWorker(t *testing.T) {
	eachSyncCluster(t, func(t *testing.T, h *syncHarness) {
		source := h.withCredential(t, h.a1, h.actorA, "Archives", h.keyring)
		slow := newPagedConnector(250)
		hold := make(chan struct{})
		slow.hold["k:doc-099"], slow.late["k:doc-099"] = hold, "late.pdf"
		slowWorker, slowStore := h.worker(t, slow, &recordingIndex{})
		_, otherStore := h.worker(t, newPagedConnector(0), &recordingIndex{})
		claim := h.claim(t, slowStore)
		done := make(chan struct{})
		go func() {
			slowWorker.Process(t.Context(), claim)
			close(done)
		}()
		waitFor(t, slow, "k:doc-099")
		// While the lease holds, a competing worker claims nothing.
		if _, err := otherStore.Claim(t.Context(), syncLease, 2); !errors.Is(err, synchronization.ErrNothingDue) {
			t.Fatalf("a leased source was claimed again: %v", err)
		}
		if _, err := h.owner.Exec(t.Context(), `UPDATE source_schedules SET lease_expires_at = now() - interval '1 second' WHERE source_id = $1`, source.ID); err != nil {
			t.Fatal(err)
		}

		fast := newPagedConnector(250)
		fastWorker, fastStore := h.worker(t, fast, &recordingIndex{})
		fastWorker.Process(t.Context(), h.claim(t, fastStore))
		if got := fast.seen(); !slices.Equal(got, []string{"k:doc-099", "k:doc-199"}) {
			t.Fatalf("the new worker did not resume the run: %v", got)
		}
		close(hold)
		<-done

		runs := h.runs(t, h.a1, source.ID)
		if len(runs) != 1 || runs[0].State != "succeeded" || runs[0].Seen != 250 {
			t.Fatalf("runs = %+v", runs)
		}
		entries := h.catalog(t, h.a1, source.ID)
		if !slices.Equal(providerIDs(entries), wantDocs(250)) {
			t.Fatalf("the late worker changed the catalog: %d entries", len(entries))
		}
		// Its own writes are refused too.
		for name, write := range map[string]func() error{
			"commit": func() error {
				return slowStore.Commit(t.Context(), claim, synchronization.Page{RunID: runs[0].ID, SourceVersion: source.UpdatedAt})
			},
			"restart": func() error { return slowStore.Restart(t.Context(), claim, runs[0].ID) },
			"fail": func() error {
				return slowStore.Fail(t.Context(), claim, synchronization.Failure{RunID: runs[0].ID, Reason: synchronization.ReasonFailed, Delay: time.Hour, Interval: time.Hour})
			},
			"release": func() error { return slowStore.Release(t.Context(), claim, 0, false) },
		} {
			if err := write(); !errors.Is(err, synchronization.ErrLeaseLost) {
				t.Errorf("late %s = %v, want ErrLeaseLost", name, err)
			}
		}
	})
}

func TestSynchronizationTwiceGivesTheSameCatalog(t *testing.T) {
	eachSyncCluster(t, func(t *testing.T, h *syncHarness) {
		source := h.withCredential(t, h.a1, h.actorA, "Archives", h.keyring)
		worker, store := h.worker(t, newPagedConnector(150), &recordingIndex{})
		worker.Process(t.Context(), h.claim(t, store))
		before := h.catalog(t, h.a1, source.ID)
		// A known entry keeps the content state the catalog holds.
		if err := h.appExec(t, sourceTenantA, `UPDATE catalog_entries SET content_state = 'failed' WHERE provider_id = 'doc-007'`); err != nil {
			t.Fatal(err)
		}
		before[7].State = "failed"

		h.due(t, source.ID)
		worker.Process(t.Context(), h.claim(t, store))
		after := h.catalog(t, h.a1, source.ID)
		runs := h.runs(t, h.a1, source.ID)
		if len(runs) != 2 || runs[1].State != "succeeded" || runs[1].Seen != 150 || runs[1].New != 0 {
			t.Fatalf("runs = %+v", runs)
		}
		if len(after) != len(before) {
			t.Fatalf("catalog grew from %d to %d", len(before), len(after))
		}
		for i := range after {
			if after[i].Run != runs[1].ID {
				t.Fatalf("entry %s not seen by the second run", after[i].ProviderID)
			}
			after[i].Run, before[i].Run = "", ""
			if after[i] != before[i] {
				t.Fatalf("entry changed: %+v, was %+v", after[i], before[i])
			}
		}
	})
}

func TestAFailingSourceKeepsItsCatalogAndBacksOff(t *testing.T) {
	eachSyncCluster(t, func(t *testing.T, h *syncHarness) {
		source := h.withCredential(t, h.a1, h.actorA, "Archives", h.keyring)
		connector := newPagedConnector(150)
		worker, store := h.worker(t, connector, &recordingIndex{})
		worker.Process(t.Context(), h.claim(t, store))
		before := h.catalog(t, h.a1, source.ID)

		connector.fail["k:doc-099"] = unreachable{}
		h.due(t, source.ID)
		worker.Process(t.Context(), h.claim(t, store))
		runs := h.runs(t, h.a1, source.ID)
		if len(runs) != 2 || runs[1].State != "failed" || runs[1].Reason != "unreachable" || runs[1].Cursor != "" || runs[1].Seen != 100 {
			t.Fatalf("failed run = %+v", runs)
		}
		after := h.catalog(t, h.a1, source.ID)
		if len(after) != len(before) {
			t.Fatalf("a failed run changed the catalog size: %d, was %d", len(after), len(before))
		}
		for _, entry := range after {
			if entry.Missed {
				t.Fatalf("a failed run marked %s missed", entry.ProviderID)
			}
		}
		row := h.schedule(t, source.ID)
		if row.Failures != 1 || row.Leased || row.DueIn < 40*time.Second || row.DueIn > time.Minute {
			t.Fatalf("schedule after a failure = %+v", row)
		}

		// The next attempt is a new run from the first page.
		delete(connector.fail, "k:doc-099")
		h.due(t, source.ID)
		worker.Process(t.Context(), h.claim(t, store))
		runs = h.runs(t, h.a1, source.ID)
		if len(runs) != 3 || runs[2].State != "succeeded" || runs[2].Seen != 150 {
			t.Fatalf("runs = %+v", runs)
		}
		if row := h.schedule(t, source.ID); row.Failures != 0 {
			t.Fatalf("a succeeded run kept the failures: %+v", row)
		}
	})
}

func TestARefusedCursorRestartsTheSameRun(t *testing.T) {
	eachSyncCluster(t, func(t *testing.T, h *syncHarness) {
		source := h.withCredential(t, h.a1, h.actorA, "Archives", h.keyring)
		connector := newPagedConnector(150)
		connector.fail["k:doc-099"] = errors.New("unused")
		worker, store := h.worker(t, connector, &recordingIndex{})
		claim := h.claim(t, store)
		start, err := store.Begin(t.Context(), claim, time.Hour, 7*24*time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.Commit(t.Context(), claim, synchronization.Page{RunID: start.Run.ID, SourceVersion: source.UpdatedAt, Next: "stale"}); err != nil {
			t.Fatal(err)
		}
		if err := store.Release(t.Context(), claim, 0, false); err != nil {
			t.Fatal(err)
		}
		delete(connector.fail, "k:doc-099")
		worker.Process(t.Context(), h.claim(t, store))
		if got := connector.seen(); !slices.Equal(got, []string{"stale", "", "k:doc-099"}) {
			t.Fatalf("cursors = %v", got)
		}
		runs := h.runs(t, h.a1, source.ID)
		if len(runs) != 1 || runs[0].ID != start.Run.ID || runs[0].State != "succeeded" || runs[0].Seen != 150 {
			t.Fatalf("runs = %+v", runs)
		}
	})
}

func TestACommitIsAllOrNothing(t *testing.T) {
	eachSyncCluster(t, func(t *testing.T, h *syncHarness) {
		source := h.withCredential(t, h.a1, h.actorA, "Archives", h.keyring)
		_, store := h.worker(t, newPagedConnector(0), &recordingIndex{})
		claim := h.claim(t, store)
		start, err := store.Begin(t.Context(), claim, time.Hour, 7*24*time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		page := synchronization.Page{RunID: "94000000-0000-4000-8000-0000000000ff", SourceVersion: source.UpdatedAt,
			Entries: []catalog.Entry{catalogEntry("a.pdf")}, Next: "k:a", Counters: synchronization.Counters{Seen: 1, New: 1}}
		if err := store.Commit(t.Context(), claim, page); !errors.Is(err, synchronization.ErrLeaseLost) {
			t.Fatalf("commit of another run = %v", err)
		}
		page.RunID, page.SourceVersion = start.Run.ID, source.UpdatedAt.Add(time.Second)
		if err := store.Commit(t.Context(), claim, page); !errors.Is(err, synchronization.ErrSourceChanged) {
			t.Fatalf("commit of a stale version = %v", err)
		}
		if entries := h.catalog(t, h.a1, source.ID); len(entries) != 0 {
			t.Fatalf("a refused commit wrote %d entries", len(entries))
		}
		if runs := h.runs(t, h.a1, source.ID); len(runs) != 1 || runs[0].Cursor != "" || runs[0].Seen != 0 {
			t.Fatalf("a refused commit moved the run: %+v", runs)
		}
	})
}

func TestTheLastPageRecordsACompleteDiscovery(t *testing.T) {
	eachSyncCluster(t, func(t *testing.T, h *syncHarness) {
		source := h.withCredential(t, h.a1, h.actorA, "Archives", h.keyring)
		_, store := h.worker(t, newPagedConnector(0), &recordingIndex{})
		claim := h.claim(t, store)
		start, err := store.Begin(t.Context(), claim, time.Hour, 7*24*time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		sweep := synchronization.Sweep{RunID: start.Run.ID, SourceVersion: source.UpdatedAt, Interval: time.Hour}
		if _, err := store.Complete(t.Context(), claim, sweep); err == nil {
			t.Fatal("a run completed before walking its discovery")
		}
		if err := store.Commit(t.Context(), claim, synchronization.Page{RunID: start.Run.ID, SourceVersion: source.UpdatedAt,
			Entries: []catalog.Entry{catalogEntry("a.pdf")}, Counters: synchronization.Counters{Seen: 1, New: 1}}); err != nil {
			t.Fatal(err)
		}
		// A stop right after the last page resumes with the sweep, never
		// with a second walk.
		if err := store.Release(t.Context(), claim, 0, false); err != nil {
			t.Fatal(err)
		}
		claim = h.claim(t, store)
		resumed, err := store.Begin(t.Context(), claim, time.Hour, 7*24*time.Hour)
		if err != nil || resumed.Run.ID != start.Run.ID || !resumed.Run.Discovered || resumed.Run.Cursor != "" || resumed.Run.Counters.Seen != 1 {
			t.Fatalf("resumed = %+v, %v", resumed.Run, err)
		}
		if missed, err := store.Complete(t.Context(), claim, sweep); err != nil || missed != 0 {
			t.Fatalf("complete = %d, %v", missed, err)
		}
		runs := h.runs(t, h.a1, source.ID)
		if len(runs) != 1 || runs[0].State != "succeeded" || runs[0].Seen != 1 {
			t.Fatalf("runs = %+v", runs)
		}
		if row := h.schedule(t, source.ID); row.Leased || row.Failures != 0 || row.DueIn < 59*time.Minute {
			t.Fatalf("schedule = %+v", row)
		}
		if _, err := store.Complete(t.Context(), claim, sweep); !errors.Is(err, synchronization.ErrLeaseLost) {
			t.Fatalf("second complete = %v", err)
		}
	})
}

func TestAFailedPageOfASuspendedOwnerEndsCancelled(t *testing.T) {
	eachSyncCluster(t, func(t *testing.T, h *syncHarness) {
		source := h.withCredential(t, h.b1, h.actorB, "Archives", h.keyring)
		connector := newPagedConnector(150)
		hold := make(chan struct{})
		connector.hold["k:doc-099"], connector.fail["k:doc-099"] = hold, unreachable{}
		worker, store := h.worker(t, connector, &recordingIndex{})
		claim := h.claim(t, store)
		done := make(chan struct{})
		go func() {
			worker.Process(t.Context(), claim)
			close(done)
		}()
		waitFor(t, connector, "k:doc-099")
		tenancy := NewTenancyStore(h.provision)
		if _, err := tenancy.EnsureTenant(t.Context(), journalActor, domain.Tenant{ID: sourceTenantB, Slug: "sources-b0", Name: "Sources", Status: domain.StatusSuspended}, nil); err != nil {
			t.Fatal(err)
		}
		close(hold)
		<-done
		runs := h.runs(t, h.b1, source.ID)
		if len(runs) != 1 || runs[0].State != "cancelled" || runs[0].Reason != "" || runs[0].Cursor != "" {
			t.Fatalf("runs = %+v", runs)
		}
		if row := h.schedule(t, source.ID); row.Failures != 0 || row.Leased || row.DueIn < 59*time.Minute {
			t.Fatalf("a suspension counted as a failure: %+v", row)
		}
	})
}

func TestAChangedSourceRestartsItsDiscovery(t *testing.T) {
	eachSyncCluster(t, func(t *testing.T, h *syncHarness) {
		source := h.withCredential(t, h.a1, h.actorA, "Archives", h.keyring)
		connector := newPagedConnector(150)
		hold := make(chan struct{})
		connector.hold["k:doc-099"] = hold
		worker, store := h.worker(t, connector, &recordingIndex{})
		claim := h.claim(t, store)
		done := make(chan struct{})
		go func() {
			worker.Process(t.Context(), claim)
			close(done)
		}()
		waitFor(t, connector, "k:doc-099")
		changed := source
		changed.Name = "Renamed archives"
		if _, err := h.store.Update(t.Context(), h.a1, h.actorA, changed, source.UpdatedAt); err != nil {
			t.Fatal(err)
		}
		close(hold)
		<-done
		if got := connector.seen(); !slices.Equal(got, []string{"", "k:doc-099", "", "k:doc-099"}) {
			t.Fatalf("cursors = %v", got)
		}
		runs := h.runs(t, h.a1, source.ID)
		if len(runs) != 1 || runs[0].State != "succeeded" || runs[0].Seen != 150 {
			t.Fatalf("runs = %+v", runs)
		}
	})
}

func TestADisabledSourceOrASuspendedOwnerIsNotSynchronized(t *testing.T) {
	eachSyncCluster(t, func(t *testing.T, h *syncHarness) {
		disabled := h.withCredential(t, h.a1, h.actorA, "Disabled", h.keyring)
		off := disabled
		off.State = sources.StateDisabled
		if _, err := h.store.Update(t.Context(), h.a1, h.actorA, off, disabled.UpdatedAt); err != nil {
			t.Fatal(err)
		}
		connector := newPagedConnector(150)
		worker, store := h.worker(t, connector, &recordingIndex{})
		worker.Process(t.Context(), h.claim(t, store))
		if runs := h.runs(t, h.a1, disabled.ID); len(runs) != 0 || len(connector.seen()) != 0 {
			t.Fatalf("a disabled source ran: %+v", runs)
		}
		if row := h.schedule(t, disabled.ID); row.Leased || row.DueIn < 59*time.Minute {
			t.Fatalf("schedule of a disabled source = %+v", row)
		}

		// A run in progress for an organization suspended since ends
		// cancelled at its next page, and the catalog is kept.
		active := h.withCredential(t, h.b1, h.actorB, "Active", h.keyring)
		hold := make(chan struct{})
		connector.hold["k:doc-099"] = hold
		connector.drain()
		claim := h.claim(t, store)
		done := make(chan struct{})
		go func() {
			worker.Process(t.Context(), claim)
			close(done)
		}()
		waitFor(t, connector, "k:doc-099")
		tenancy := NewTenancyStore(h.provision)
		if _, err := tenancy.EnsureOrganization(t.Context(), journalActor, domain.Organization{TenantID: sourceTenantB, ID: sourceOrgB1, Slug: "org-b1", Name: "Organization", Status: domain.StatusSuspended}, nil); err != nil {
			t.Fatal(err)
		}
		close(hold)
		<-done
		runs := h.runs(t, h.b1, active.ID)
		if len(runs) != 1 || runs[0].State != "cancelled" || runs[0].Cursor != "" || runs[0].Reason != "" || runs[0].Seen != 100 {
			t.Fatalf("runs of a suspended organization = %+v", runs)
		}
		if entries := h.catalog(t, h.b1, active.ID); len(entries) != 100 {
			t.Fatalf("a suspension changed the catalog: %d entries", len(entries))
		}
		h.due(t, active.ID)
		worker.Process(t.Context(), h.claim(t, store))
		if runs := h.runs(t, h.b1, active.ID); len(runs) != 1 {
			t.Fatalf("a suspended organization started a run: %+v", runs)
		}
	})
}

func TestTheCleanupOfARemovedSourceSurvivesARestart(t *testing.T) {
	eachSyncCluster(t, func(t *testing.T, h *syncHarness) {
		source := h.withCredential(t, h.a1, h.actorA, "Archives", h.keyring)
		kept := h.withCredential(t, h.a1, h.actorA, "Kept", h.keyring)
		worker, store := h.worker(t, newPagedConnector(150), &recordingIndex{})
		worker.Process(t.Context(), h.claim(t, store))
		worker.Process(t.Context(), h.claim(t, store))
		if len(h.catalog(t, h.a1, source.ID)) != 150 || len(h.catalog(t, h.a1, kept.ID)) != 150 {
			t.Fatal("the sources were not synchronized")
		}
		if err := h.store.Delete(t.Context(), h.a1, h.actorA, source.ID); err != nil {
			t.Fatal(err)
		}
		if row := h.schedule(t, source.ID); !row.Removed || row.Leased || row.DueIn > 0 {
			t.Fatalf("schedule of a removed source = %+v", row)
		}
		if runs := h.runs(t, h.a1, source.ID); len(runs) != 0 {
			t.Fatalf("a removed source kept its runs: %+v", runs)
		}

		// The index is unavailable: the cleanup deletes nothing and waits.
		failing, failingStore := h.worker(t, newPagedConnector(0), &recordingIndex{err: errors.New("index unavailable")})
		claim := h.claim(t, failingStore)
		if !claim.Removed || claim.SourceID != source.ID {
			t.Fatalf("claim = %+v, want the cleanup", claim)
		}
		failing.Process(t.Context(), claim)
		if row := h.schedule(t, source.ID); !row.Present || row.Failures != 1 || row.Leased {
			t.Fatalf("schedule after a failed cleanup = %+v", row)
		}
		if len(h.catalog(t, h.a1, source.ID)) != 150 {
			t.Fatal("a failed cleanup deleted entries whose index content remains")
		}

		// After a restart, another worker completes it.
		h.due(t, source.ID)
		index := &recordingIndex{}
		worker, store = h.worker(t, newPagedConnector(0), index)
		worker.Process(t.Context(), h.claim(t, store))
		if left := h.catalog(t, h.a1, source.ID); len(left) != 0 {
			t.Fatalf("cleanup left %d entries", len(left))
		}
		if row := h.schedule(t, source.ID); row.Present {
			t.Fatalf("the cleanup kept the schedule: %+v", row)
		}
		if len(index.deleted) != 150 {
			t.Fatalf("index deletions = %d", len(index.deleted))
		}
		if len(h.catalog(t, h.a1, kept.ID)) != 150 {
			t.Fatal("the cleanup reached another source")
		}
	})
}

func TestARemovalFencesTheWorkerSynchronizingTheSource(t *testing.T) {
	eachSyncCluster(t, func(t *testing.T, h *syncHarness) {
		source := h.withCredential(t, h.a1, h.actorA, "Archives", h.keyring)
		connector := newPagedConnector(250)
		hold := make(chan struct{})
		connector.hold["k:doc-099"], connector.late["k:doc-099"] = hold, "late.pdf"
		worker, store := h.worker(t, connector, &recordingIndex{})
		claim := h.claim(t, store)
		done := make(chan struct{})
		go func() {
			worker.Process(t.Context(), claim)
			close(done)
		}()
		waitFor(t, connector, "k:doc-099")
		if err := h.store.Delete(t.Context(), h.a1, h.actorA, source.ID); err != nil {
			t.Fatal(err)
		}
		close(hold)
		<-done
		if entries := h.catalog(t, h.a1, source.ID); len(entries) != 100 {
			t.Fatalf("entries after removal = %d, want the first page left to the cleanup", len(entries))
		}
		if row := h.schedule(t, source.ID); !row.Removed || row.Leased {
			t.Fatalf("schedule = %+v", row)
		}
	})
}

func TestClaimsHonourTheTenantLimitAcrossWorkers(t *testing.T) {
	eachSyncCluster(t, func(t *testing.T, h *syncHarness) {
		tenantA := map[string]bool{}
		for i := range 4 {
			tenantA[h.withCredential(t, h.a1, h.actorA, fmt.Sprintf("A%d", i), h.keyring).ID] = true
		}
		other := h.withCredential(t, h.b1, h.actorB, "B", h.keyring)
		stores := make([]*SynchronizationStore, 4)
		for i := range stores {
			_, stores[i] = h.worker(t, newPagedConnector(0), &recordingIndex{})
		}
		var (
			mu      sync.Mutex
			claimed []synchronization.Claim
			group   sync.WaitGroup
		)
		for _, store := range stores {
			for range 2 {
				group.Go(func() {
					claim, err := store.Claim(context.Background(), syncLease, 2)
					if errors.Is(err, synchronization.ErrNothingDue) {
						return
					}
					if err != nil {
						t.Error(err)
						return
					}
					mu.Lock()
					claimed = append(claimed, claim)
					mu.Unlock()
				})
			}
		}
		group.Wait()
		inA, inB := 0, 0
		seen := map[string]bool{}
		for _, claim := range claimed {
			if seen[claim.SourceID] {
				t.Fatalf("source %s claimed twice", claim.SourceID)
			}
			seen[claim.SourceID] = true
			switch {
			case tenantA[claim.SourceID]:
				inA++
			case claim.SourceID == other.ID:
				inB++
			}
		}
		if inA != 2 || inB != 1 {
			t.Fatalf("claims of tenant A = %d, of tenant B = %d, want 2 and 1", inA, inB)
		}
	})
}

func TestAManualTriggerMakesASourceDueOnce(t *testing.T) {
	eachSyncCluster(t, func(t *testing.T, h *syncHarness) {
		source := h.withCredential(t, h.a1, h.actorA, "Archives", h.keyring)
		connector := newPagedConnector(150)
		worker, store := h.worker(t, connector, &recordingIndex{})
		worker.Process(t.Context(), h.claim(t, store))
		if err := synchronization.RequestRun(t.Context(), store, h.a2, source.ID); !errors.Is(err, sources.ErrNotFound) {
			t.Fatalf("trigger from another organization = %v", err)
		}
		if err := synchronization.RequestRun(t.Context(), store, h.b1, source.ID); !errors.Is(err, sources.ErrNotFound) {
			t.Fatalf("trigger from another tenant = %v", err)
		}
		if row := h.schedule(t, source.ID); row.Manual || row.DueIn < 59*time.Minute {
			t.Fatalf("a refused trigger changed the schedule: %+v", row)
		}
		disabled := h.withCredential(t, h.a1, h.actorA, "Disabled", h.keyring)
		off := disabled
		off.State = sources.StateDisabled
		if _, err := h.store.Update(t.Context(), h.a1, h.actorA, off, disabled.UpdatedAt); err != nil {
			t.Fatal(err)
		}
		if _, err := h.owner.Exec(t.Context(), `UPDATE source_schedules SET next_due_at = now() + interval '1 hour' WHERE source_id = $1`, disabled.ID); err != nil {
			t.Fatal(err)
		}
		if err := synchronization.RequestRun(t.Context(), store, h.a1, disabled.ID); !errors.Is(err, synchronization.ErrInactive) {
			t.Fatalf("trigger of a disabled source = %v", err)
		}
		if row := h.schedule(t, disabled.ID); row.Manual || row.DueIn < 59*time.Minute {
			t.Fatalf("a refused trigger of a disabled source changed its schedule: %+v", row)
		}

		// A trigger during a run starts no second run, and makes the source
		// due again when the run ends.
		if err := synchronization.RequestRun(t.Context(), store, h.a1, source.ID); err != nil {
			t.Fatal(err)
		}
		hold := make(chan struct{})
		connector.hold["k:doc-099"] = hold
		connector.drain()
		claim := h.claim(t, store)
		done := make(chan struct{})
		go func() {
			worker.Process(t.Context(), claim)
			close(done)
		}()
		waitFor(t, connector, "k:doc-099")
		if err := synchronization.RequestRun(t.Context(), store, h.a1, source.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := store.Claim(t.Context(), syncLease, 2); !errors.Is(err, synchronization.ErrNothingDue) {
			t.Fatalf("a trigger during a run allowed a second claim: %v", err)
		}
		close(hold)
		<-done
		runs := h.runs(t, h.a1, source.ID)
		if len(runs) != 2 || runs[1].Trigger != "manual" || runs[1].State != "succeeded" {
			t.Fatalf("runs = %+v", runs)
		}
		if row := h.schedule(t, source.ID); !row.Manual || row.DueIn > 0 {
			t.Fatalf("schedule after a trigger during a run = %+v", row)
		}
		delete(connector.hold, "k:doc-099")
		worker.Process(t.Context(), h.claim(t, store))
		if runs := h.runs(t, h.a1, source.ID); len(runs) != 3 || runs[2].Trigger != "manual" {
			t.Fatalf("runs = %+v", runs)
		}
		if row := h.schedule(t, source.ID); row.Manual || row.DueIn < 59*time.Minute {
			t.Fatalf("schedule after the manual run = %+v", row)
		}
	})
}

func TestPruneDeletesOnlyEndedRunsPastTheRetention(t *testing.T) {
	eachSyncCluster(t, func(t *testing.T, h *syncHarness) {
		source := h.withCredential(t, h.a1, h.actorA, "Archives", h.keyring)
		other := h.withCredential(t, h.b1, h.actorB, "Other", h.keyring)
		worker, store := h.worker(t, newPagedConnector(10), &recordingIndex{})
		for range 2 {
			worker.Process(t.Context(), h.claim(t, store))
			worker.Process(t.Context(), h.claim(t, store))
			h.due(t, source.ID)
			h.due(t, other.ID)
		}
		// One old run per tenant, and a run in progress.
		for _, scope := range []sources.Scope{h.a1, h.b1} {
			asTenant(t, h.owner, scope.TenantID(), func(tx pgx.Tx) error {
				_, err := tx.Exec(context.Background(), `UPDATE source_runs SET started_at = now() - interval '3 days', ended_at = now() - interval '2 days'
					WHERE id = (SELECT id FROM source_runs WHERE tenant_id = $1 ORDER BY started_at LIMIT 1)`, scope.TenantID())
				return err
			})
		}
		claim := h.claim(t, store)
		if _, err := store.Begin(t.Context(), claim, time.Hour, 7*24*time.Hour); err != nil {
			t.Fatal(err)
		}
		count, err := store.Prune(t.Context(), time.Now().Add(-24*time.Hour))
		if err != nil || count != 2 {
			t.Fatalf("prune = %d, %v, want 2", count, err)
		}
		left := append(h.runs(t, h.a1, source.ID), h.runs(t, h.b1, other.ID)...)
		states := map[string]int{}
		for _, run := range left {
			states[run.State]++
		}
		if len(left) != 3 || states["succeeded"] != 2 || states["running"] != 1 {
			t.Fatalf("runs after pruning = %+v", left)
		}
	})
}

func TestSynchronizationPurgeRemovesSchedulesAndRuns(t *testing.T) {
	eachSyncCluster(t, func(t *testing.T, h *syncHarness) {
		source := h.withCredential(t, h.b1, h.actorB, "Archives", h.keyring)
		removed := h.withCredential(t, h.b1, h.actorB, "Removed", h.keyring)
		worker, store := h.worker(t, newPagedConnector(10), &recordingIndex{})
		worker.Process(t.Context(), h.claim(t, store))
		worker.Process(t.Context(), h.claim(t, store))
		if err := h.store.Delete(t.Context(), h.b1, h.actorB, removed.ID); err != nil {
			t.Fatal(err)
		}
		if err := h.purgeDue(t, "tenant", sourceTenantB, sourceTenantB); err != nil {
			t.Fatalf("tenant purge: %v", err)
		}
		if row := h.schedule(t, source.ID); row.Present {
			t.Fatal("the purge kept a schedule")
		}
		if row := h.schedule(t, removed.ID); row.Present {
			t.Fatal("the purge kept a cleanup")
		}
		var runs int
		asTenant(t, h.owner, sourceTenantB, func(tx pgx.Tx) error {
			return tx.QueryRow(context.Background(), `SELECT count(*) FROM source_runs WHERE tenant_id = $1`, sourceTenantB).Scan(&runs)
		})
		if runs != 0 {
			t.Fatalf("the purge kept %d runs", runs)
		}
	})
}

func TestSynchronizationMigrationRollback(t *testing.T) {
	for _, variable := range indexClusterVariables {
		t.Run(variable, func(t *testing.T) {
			databaseURL := os.Getenv(variable)
			if databaseURL == "" {
				t.Skip(variable + " is not set")
			}
			ctx := context.Background()
			engine, owner, err := newMigrationEngine(ctx, databaseURL)
			if err != nil {
				t.Fatal(err)
			}
			if err := engine.Down(); err != nil && !errors.Is(err, migrate.ErrNoChange) && !errors.Is(err, migrate.ErrNilVersion) {
				t.Fatalf("clear database: %v", err)
			}
			t.Cleanup(func() {
				_, _ = owner.Exec(`UPDATE schema_migrations SET version=26, dirty=false WHERE dirty AND version=25`)
				_, _ = owner.Exec(`UPDATE schema_migrations SET version=28, dirty=false WHERE dirty AND version=27`)
				_, _ = owner.Exec(`DELETE FROM source_schedules`)
				for _, table := range []string{"source_runs", "catalog_entries", "source_credentials", "sources"} {
					_, _ = owner.Exec(`ALTER TABLE ` + table + ` NO FORCE ROW LEVEL SECURITY`)
					_, _ = owner.Exec(`DELETE FROM ` + table)
				}
				dropIndexSchemas(owner)
				cleanupTenantData(owner)
				if err := engine.Down(); err != nil && !errors.Is(err, migrate.ErrNoChange) && !errors.Is(err, migrate.ErrNilVersion) {
					t.Errorf("cleanup migrations: %v", err)
				}
				_, _ = engine.Close()
				_ = owner.Close()
			})
			hook := func() string {
				t.Helper()
				var body string
				if err := owner.QueryRow(`SELECT prosrc FROM pg_proc WHERE oid = 'public.purge_product_resources(text,uuid,uuid)'::regprocedure`).Scan(&body); err != nil {
					t.Fatal(err)
				}
				return body
			}
			if err := engine.Steps(25); err != nil {
				t.Fatalf("migrate to 25: %v", err)
			}
			before := hook()
			const tenant, organization, source = "96000000-0000-4000-8000-0000000000e1", "96000000-0000-4000-8000-0000000000e2", "96000000-0000-4000-8000-0000000000e3"
			for _, statement := range []string{
				`INSERT INTO tenants (id, slug, name) VALUES ('` + tenant + `', 'sync', 'Sync')`,
				`SELECT set_config('app.tenant_id', '` + tenant + `', false)`,
				`INSERT INTO organizations (id, tenant_id, slug, name) VALUES ('` + organization + `', '` + tenant + `', 'main', 'Main')`,
				`INSERT INTO sources (id, tenant_id, organization_id, provider, name, location) VALUES ('` + source + `', '` + tenant + `', '` + organization + `', 's3', 'Kept', '{}')`,
				`SELECT set_config('app.tenant_id', '', false)`,
			} {
				if _, err := owner.Exec(statement); err != nil {
					t.Fatalf("%s: %v", statement, err)
				}
			}
			if err := engine.Steps(1); err != nil {
				t.Fatalf("migrate to 26: %v", err)
			}
			var due bool
			if err := owner.QueryRow(`SELECT next_due_at <= now() AND removed_at IS NULL AND lease_token IS NULL FROM source_schedules WHERE source_id = $1`, source).Scan(&due); err != nil || !due {
				t.Fatalf("existing source scheduled due=%t: %v", due, err)
			}
			var forced bool
			if err := owner.QueryRow(`SELECT relforcerowsecurity FROM pg_class WHERE oid = 'public.sources'::regclass`).Scan(&forced); err != nil || !forced {
				t.Fatalf("sources forced row security after the backfill = %t, %v", forced, err)
			}
			if body := hook(); !strings.Contains(body, "DELETE FROM public.source_runs") || !strings.Contains(body, "DELETE FROM public.source_schedules") ||
				!strings.Contains(body, "public.purge_index_resources(kind, scope, target)") {
				t.Fatalf("hook after 000026 = %q", body)
			}

			// A pending cleanup is refused; the schedule of a live source is not.
			if _, err := owner.Exec(`UPDATE source_schedules SET removed_at = now() WHERE source_id = $1`, source); err != nil {
				t.Fatal(err)
			}
			if err := engine.Steps(-1); err == nil || !strings.Contains(err.Error(), "source cleanups are pending; migration 000026 cannot be rolled back") {
				t.Fatalf("rollback over a cleanup = %v", err)
			}
			if _, err := owner.Exec(`UPDATE schema_migrations SET version=26, dirty=false WHERE dirty AND version=25`); err != nil {
				t.Fatal(err)
			}
			if _, err := owner.Exec(`UPDATE source_schedules SET removed_at = NULL WHERE source_id = $1`, source); err != nil {
				t.Fatal(err)
			}
			if err := engine.Steps(-1); err != nil {
				t.Fatalf("roll back 000026: %v", err)
			}
			var table bool
			if err := owner.QueryRow(`SELECT to_regclass('public.source_schedules') IS NOT NULL OR to_regclass('public.source_runs') IS NOT NULL`).Scan(&table); err != nil || table {
				t.Fatalf("synchronization tables after rollback=%t %v", table, err)
			}
			if body := hook(); strings.TrimSpace(body) != strings.TrimSpace(before) {
				t.Fatalf("hook after rollback = %q, want the 000025 hook %q", body, before)
			}
			if err := engine.Steps(1); err != nil {
				t.Fatalf("migrate to 26 again: %v", err)
			}
			discovered := func() bool {
				t.Helper()
				var present bool
				if err := owner.QueryRow(`SELECT EXISTS (SELECT 1 FROM pg_attribute WHERE attrelid = 'public.source_runs'::regclass AND attname = 'discovered' AND NOT attisdropped)`).Scan(&present); err != nil {
					t.Fatal(err)
				}
				return present
			}
			if err := engine.Steps(1); err != nil || !discovered() {
				t.Fatalf("migrate to 27: %v, discovered column %t", err, discovered())
			}
			if err := engine.Steps(-1); err != nil || discovered() {
				t.Fatalf("roll back 000027: %v, discovered column %t", err, discovered())
			}
			if err := engine.Steps(1); err != nil {
				t.Fatalf("migrate to 27 again: %v", err)
			}
			extraction := func() bool {
				t.Helper()
				var present bool
				if err := owner.QueryRow(`SELECT EXISTS (SELECT 1 FROM pg_attribute WHERE attrelid = 'public.catalog_entries'::regclass AND attname = 'extraction_state' AND NOT attisdropped)`).Scan(&present); err != nil {
					t.Fatal(err)
				}
				return present
			}
			if err := engine.Steps(1); err != nil || !extraction() {
				t.Fatalf("migrate to 28: %v, extraction columns %t", err, extraction())
			}
			if err := engine.Steps(-1); err != nil || extraction() {
				t.Fatalf("roll back 000028: %v, extraction columns %t", err, extraction())
			}
			if err := engine.Steps(1); err != nil {
				t.Fatalf("migrate to 28 again: %v", err)
			}
		})
	}
}

func TestRunHistoryPagesTheLatestRunFirst(t *testing.T) {
	eachSyncCluster(t, func(t *testing.T, h *syncHarness) {
		source := h.withCredential(t, h.a1, h.actorA, "Archives", h.keyring)
		connector := newPagedConnector(5)
		worker, store := h.worker(t, connector, &recordingIndex{})
		worker.Process(t.Context(), h.claim(t, store))
		connector.fail[""] = unreachable{}
		h.due(t, source.ID)
		worker.Process(t.Context(), h.claim(t, store))
		delete(connector.fail, "")
		h.due(t, source.ID)
		worker.Process(t.Context(), h.claim(t, store))
		stored := h.runs(t, h.a1, source.ID)
		if len(stored) != 3 {
			t.Fatalf("runs = %+v", stored)
		}

		first, err := store.ListRuns(t.Context(), h.a1, source.ID, synchronization.RunListRequest{Limit: 2})
		if err != nil || len(first.Runs) != 2 || first.Next != first.Runs[1].ID || first.Runs[0].ID != stored[2].ID || first.Runs[1].ID != stored[1].ID {
			t.Fatalf("first page = %+v, %v", first, err)
		}
		failed := first.Runs[1]
		if failed.State != synchronization.RunFailed || failed.Reason != synchronization.ReasonUnreachable || failed.EndedAt.IsZero() || failed.Trigger != synchronization.TriggerScheduled {
			t.Fatalf("failed run = %+v", failed)
		}
		second, err := store.ListRuns(t.Context(), h.a1, source.ID, synchronization.RunListRequest{Limit: 2, After: first.Next})
		if err != nil || len(second.Runs) != 1 || second.Next != "" || second.Runs[0].ID != stored[0].ID || second.Runs[0].Counters.New != 5 {
			t.Fatalf("second page = %+v, %v", second, err)
		}
		run, err := store.Run(t.Context(), h.a1, source.ID, stored[0].ID)
		if err != nil || run.State != synchronization.RunSucceeded || run.Counters.Seen != 5 || run.Duration() < 0 {
			t.Fatalf("run = %+v, %v", run, err)
		}

		// Another organization or tenant sees neither the runs nor the source.
		for _, scope := range []sources.Scope{h.a2, h.b1} {
			if _, err := store.ListRuns(t.Context(), scope, source.ID, synchronization.RunListRequest{Limit: 2}); !errors.Is(err, sources.ErrNotFound) {
				t.Errorf("list from another scope = %v", err)
			}
			if _, err := store.Run(t.Context(), scope, source.ID, stored[0].ID); !errors.Is(err, sources.ErrNotFound) {
				t.Errorf("run from another scope = %v", err)
			}
		}
		if _, err := store.Run(t.Context(), h.a1, source.ID, "94000000-0000-4000-8000-0000000000ff"); !errors.Is(err, sources.ErrNotFound) {
			t.Errorf("unknown run = %v", err)
		}

		// A cursor whose run was pruned is refused rather than skipping runs.
		asTenant(t, h.owner, sourceTenantA, func(tx pgx.Tx) error {
			_, err := tx.Exec(context.Background(), `DELETE FROM source_runs WHERE id = $1`, first.Next)
			return err
		})
		if _, err := store.ListRuns(t.Context(), h.a1, source.ID, synchronization.RunListRequest{Limit: 2, After: first.Next}); !errors.Is(err, catalog.ErrStaleCursor) {
			t.Fatalf("stale cursor = %v", err)
		}
	})
}
