package synchronization

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/beewii/rag/internal/core/sources/catalog"
	"github.com/beewii/rag/internal/core/sources/credential"
	"github.com/beewii/rag/internal/core/sources/domain"
	"github.com/beewii/rag/internal/core/sources/port/driven"
)

const (
	// PageLength is the number of items a run asks for per page. S3 reads
	// the metadata of each item, so a page stays well inside the lease.
	PageLength = 100
	// CleanupPageLength is the number of entries a cleanup deletes per page.
	CleanupPageLength = 100
	pruneEvery        = time.Hour
	// releaseTimeout bounds giving a lease back after the worker stopped.
	releaseTimeout = 5 * time.Second
)

// Options are the limits of a worker.
type Options struct {
	// Interval is the time between two runs of a source.
	Interval time.Duration
	// Concurrency bounds the sources this worker runs at once, and
	// TenantConcurrency the sources of one tenant all workers run at once.
	Concurrency, TenantConcurrency int
	// Lease is how long a claim lasts without a committed page.
	Lease time.Duration
	// MaxBackoff caps the delay after a failure.
	MaxBackoff time.Duration
	// RunRetention is how long an ended run is kept.
	RunRetention time.Duration
	// Poll is the wait before looking again when nothing is due.
	Poll time.Duration
}

// Worker synchronizes the due sources and cleans up the removed ones.
type Worker struct {
	store       Store
	catalog     Catalog
	credentials Credentials
	keyring     *credential.Keyring
	connectors  map[domain.Provider]driven.Connector
	index       Index
	logger      *slog.Logger
	options     Options
	now         func() time.Time
	jitter      func() float64
}

// NewWorker builds a worker. A nil keyring is a deployment without a
// credential key: every run then fails with ReasonCredentialUnavailable.
func NewWorker(store Store, catalog Catalog, credentials Credentials, keyring *credential.Keyring, connectors map[domain.Provider]driven.Connector, index Index, logger *slog.Logger, options Options) (*Worker, error) {
	if store == nil || catalog == nil || credentials == nil || index == nil {
		return nil, errors.New("synchronization needs a store, a catalog, credentials and an index")
	}
	if options.Interval <= 0 || options.Lease <= 0 || options.MaxBackoff <= 0 || options.RunRetention <= 0 || options.Poll <= 0 {
		return nil, errors.New("synchronization durations must be positive")
	}
	if options.Concurrency < 1 || options.TenantConcurrency < 1 || options.TenantConcurrency > options.Concurrency {
		return nil, errors.New("synchronization concurrency must be positive and bound the tenant concurrency")
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &Worker{
		store: store, catalog: catalog, credentials: credentials, keyring: keyring, connectors: connectors,
		index: index, logger: logger, options: options, now: time.Now, jitter: rand.Float64,
	}, nil
}

// Run claims due sources until ctx ends, running at most Concurrency of them
// at once, and prunes the run history every hour. It then waits for the runs
// in flight, which give their lease back and stay resumable.
func (w *Worker) Run(ctx context.Context) error {
	slots := make(chan struct{}, w.options.Concurrency)
	var running sync.WaitGroup
	defer running.Wait()
	nextPrune := w.now()
	for {
		if !w.now().Before(nextPrune) {
			w.prune(ctx)
			nextPrune = w.now().Add(pruneEvery)
		}
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			return nil
		}
		claim, err := w.store.Claim(ctx, w.options.Lease, w.options.TenantConcurrency)
		if err != nil {
			<-slots
			if ctx.Err() != nil {
				return nil
			}
			if !errors.Is(err, ErrNothingDue) {
				w.logger.ErrorContext(ctx, "source claim failed", "error", err)
			}
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(w.options.Poll):
			}
			continue
		}
		running.Go(func() {
			defer func() { <-slots }()
			w.Process(ctx, claim)
		})
	}
}

func (w *Worker) prune(ctx context.Context) {
	count, err := w.store.Prune(ctx, w.now().Add(-w.options.RunRetention))
	switch {
	case err != nil && ctx.Err() == nil:
		w.logger.ErrorContext(ctx, "synchronization run pruning failed", "error", err)
	case count > 0:
		w.logger.InfoContext(ctx, "synchronization runs pruned", "count", count)
	}
}

// Process runs one claim to its end: the synchronization of a source, or the
// cleanup of a removed one.
func (w *Worker) Process(ctx context.Context, claim Claim) {
	if claim.Removed {
		w.cleanup(ctx, claim)
		return
	}
	w.synchronize(ctx, claim)
}

func (w *Worker) synchronize(ctx context.Context, claim Claim) {
	log := w.logger.With("source_id", claim.SourceID)
	start, err := w.begin(ctx, claim, log)
	if err != nil {
		return
	}
	log = log.With("run_id", start.Run.ID)
	run, source := start.Run, start.Source
	for {
		if run.Discovered {
			err := w.sweep(ctx, claim, &run, source)
			if errors.Is(err, ErrInactive) || errors.Is(err, ErrSourceChanged) {
				if start, err = w.begin(ctx, claim, log); err != nil {
					return
				}
				run, source = start.Run, start.Source
				continue
			}
			if err != nil {
				w.abandon(ctx, claim, err, log)
				return
			}
			log.InfoContext(ctx, "source synchronized", "seen", run.Counters.Seen, "new", run.Counters.New, "changed", run.Counters.Changed,
				"unchanged", run.Counters.Unchanged, "newly_missed", run.Counters.NewlyMissed, "removed", run.Counters.Removed)
			return
		}
		page, err := w.discover(ctx, claim, source, run.Cursor)
		if ctx.Err() != nil {
			w.release(ctx, claim, 0, false, log)
			return
		}
		if errors.Is(err, domain.ErrCursorRefused) && run.Cursor != "" {
			if err := w.store.Restart(ctx, claim, run.ID); err != nil {
				w.abandon(ctx, claim, err, log)
				return
			}
			log.InfoContext(ctx, "synchronization restarted from the first page")
			run.Cursor, run.Counters = "", Counters{}
			continue
		}
		if err == nil && len(page.Next) > MaxCursorBytes {
			err = errors.New("discovery cursor too long")
		}
		if err != nil {
			w.fail(ctx, claim, Failure{RunID: run.ID, Reason: ReasonOf(err), Delay: Backoff(claim.Failures+1, w.options.MaxBackoff, w.jitter()), Interval: w.options.Interval}, run.Counters, log)
			return
		}
		commit, err := w.page(ctx, claim, run.ID, source, page)
		if err == nil {
			err = w.store.Commit(ctx, claim, commit)
		}
		if errors.Is(err, ErrInactive) || errors.Is(err, ErrSourceChanged) {
			// Begin cancels the run of an inactive source, and restarts the
			// discovery of a changed one.
			if start, err = w.begin(ctx, claim, log); err != nil {
				return
			}
			run, source = start.Run, start.Source
			continue
		}
		if err != nil {
			w.abandon(ctx, claim, err, log)
			return
		}
		run.Counters = run.Counters.Add(commit.Counters)
		run.Cursor, run.Discovered = page.Next, page.Next == ""
	}
}

// begin starts or resumes the run of a claim. It returns an error when there
// is no run to walk, after handling it.
func (w *Worker) begin(ctx context.Context, claim Claim, log *slog.Logger) (Start, error) {
	start, err := w.store.Begin(ctx, claim, w.options.Interval)
	switch {
	case err == nil:
		return start, nil
	case errors.Is(err, ErrInactive):
		log.InfoContext(ctx, "source not synchronized: disabled or suspended")
	case errors.Is(err, domain.ErrNotFound), errors.Is(err, domain.ErrOwnerDeleted):
		// A removal turned the claim into a cleanup, and a deletion leaves
		// the owner to its purge.
		w.release(ctx, claim, w.options.Interval, false, log)
	case errors.Is(err, ErrLeaseLost):
	default:
		w.abandon(ctx, claim, err, log)
	}
	return Start{}, err
}

// discover reads one page with the credential of the source, opened for that
// call only, within half the lease.
func (w *Worker) discover(ctx context.Context, claim Claim, source domain.Source, cursor string) (domain.Page, error) {
	connector, ok := w.connectors[source.Provider]
	if !ok {
		return domain.Page{}, domain.ErrProviderUnavailable
	}
	if w.keyring == nil {
		return domain.Page{}, domain.ErrCredentialUnavailable
	}
	sealed, err := w.credentials.LoadCredential(ctx, claim.Scope, source.ID)
	if err != nil {
		return domain.Page{}, err
	}
	secret, err := w.keyring.Open(claim.Scope, source.ID, sealed)
	if err != nil {
		return domain.Page{}, err
	}
	if _, err := domain.NormalizeCredential(source.Provider, secret); err != nil {
		return domain.Page{}, domain.ErrCredentialUnreadable
	}
	pageCtx, cancel := context.WithTimeout(ctx, claim.Lease/2)
	defer cancel()
	return connector.Discover(pageCtx, source, secret, cursor, PageLength)
}

// page turns a discovery page into catalog entries, whose content state
// Decide gives. An item the catalog cannot hold is left out, and so is a
// repeated identifier.
func (w *Worker) page(ctx context.Context, claim Claim, runID string, source domain.Source, page domain.Page) (Page, error) {
	commit := Page{RunID: runID, SourceVersion: source.UpdatedAt, Next: page.Next}
	seen := make(map[string]bool, len(page.Items))
	for _, item := range page.Items {
		entry := catalog.Entry{
			ProviderID: item.ID, Name: item.Name, Path: item.Path, Size: item.Size, ContentType: item.ContentType,
			ModifiedAt: item.ModifiedAt, Version: item.Version, Fingerprint: item.Fingerprint, State: catalog.ContentNew,
		}
		if seen[entry.ProviderID] || entry.Validate() != nil {
			continue
		}
		seen[entry.ProviderID] = true
		commit.Entries = append(commit.Entries, entry)
	}
	if skipped := len(page.Items) - len(commit.Entries); skipped > 0 {
		w.logger.WarnContext(ctx, "discovery items left out of the catalog", "source_id", claim.SourceID, "run_id", runID, "count", skipped)
	}
	if len(commit.Entries) == 0 {
		return commit, nil
	}
	ids := make([]string, len(commit.Entries))
	for i, entry := range commit.Entries {
		ids[i] = entry.ProviderID
	}
	known, err := w.catalog.Lookup(ctx, claim.Scope, claim.SourceID, ids)
	if err != nil {
		return Page{}, fmt.Errorf("look up catalog entries: %w", err)
	}
	capabilities := w.connectors[source.Provider].Capabilities()
	for i, entry := range commit.Entries {
		var stored *catalog.Entry
		if found, ok := known[entry.ProviderID]; ok {
			stored = &found
		}
		state, changed := Decide(entry, stored, capabilities)
		commit.Entries[i].State = state
		switch {
		case stored == nil:
			commit.Counters.New++
		case changed:
			commit.Counters.Changed++
		default:
			commit.Counters.Unchanged++
		}
	}
	commit.Counters.Seen = int64(len(commit.Entries))
	return commit, nil
}

// sweep ends a run that walked every page of its discovery: it deletes the
// index content, then the entries, of what the previous complete discovery
// missed and this one did not see, then marks missed what this one did not
// see and ends the run. Removing first means that an entry this run marks
// missed is never removed by it, even when the sweep is retried.
func (w *Worker) sweep(ctx context.Context, claim Claim, run *Run, source domain.Source) error {
	sweep := Sweep{RunID: run.ID, SourceVersion: source.UpdatedAt, Interval: w.options.Interval}
	for {
		ids, err := w.store.Removable(ctx, claim, run.ID, CleanupPageLength)
		if err != nil {
			return err
		}
		if len(ids) == 0 {
			break
		}
		for _, id := range ids {
			if err := w.index.Delete(ctx, claim.Scope, id); err != nil {
				return fmt.Errorf("delete index content: %w", err)
			}
		}
		removed, err := w.store.Remove(ctx, claim, sweep, ids)
		if err != nil {
			return err
		}
		run.Counters.Removed += int64(removed)
	}
	missed, err := w.store.Complete(ctx, claim, sweep)
	if err != nil {
		return err
	}
	run.Counters.NewlyMissed = int64(missed)
	return nil
}

func (w *Worker) fail(ctx context.Context, claim Claim, failure Failure, counters Counters, log *slog.Logger) {
	err := w.store.Fail(ctx, claim, failure)
	switch {
	case errors.Is(err, ErrInactive):
		log.InfoContext(ctx, "source not synchronized: disabled or suspended")
	case err != nil:
		w.abandon(ctx, claim, err, log)
	default:
		log.WarnContext(ctx, "source synchronization failed", "reason", failure.Reason, "seen", counters.Seen, "new", counters.New)
	}
}

// abandon handles a write that failed: a lost lease belongs to another
// worker now, and any other failure gives the lease back after a backoff,
// keeping the run resumable.
func (w *Worker) abandon(ctx context.Context, claim Claim, err error, log *slog.Logger) {
	if errors.Is(err, ErrLeaseLost) {
		log.InfoContext(ctx, "synchronization lease lost")
		return
	}
	if ctx.Err() != nil {
		w.release(ctx, claim, 0, false, log)
		return
	}
	log.ErrorContext(ctx, "synchronization write failed", "error", err)
	w.release(ctx, claim, Backoff(claim.Failures+1, w.options.MaxBackoff, w.jitter()), true, log)
}

// release gives a lease back, also once ctx ended, so that another worker
// can resume at once rather than after the lease.
func (w *Worker) release(ctx context.Context, claim Claim, delay time.Duration, failed bool, log *slog.Logger) {
	releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), releaseTimeout)
	defer cancel()
	if err := w.store.Release(releaseCtx, claim, delay, failed); err != nil && !errors.Is(err, ErrLeaseLost) {
		log.ErrorContext(ctx, "synchronization lease release failed", "error", err)
	}
}

// cleanup deletes the index content of the entries a removed source left,
// then the entries, a page at a time, and drops the schedule of the source
// once none is left.
func (w *Worker) cleanup(ctx context.Context, claim Claim) {
	log := w.logger.With("source_id", claim.SourceID)
	removed := 0
	for {
		ids, err := w.store.Leftovers(ctx, claim, CleanupPageLength)
		if err != nil {
			w.abandon(ctx, claim, err, log)
			return
		}
		if len(ids) == 0 {
			if err := w.store.Close(ctx, claim); err != nil {
				w.abandon(ctx, claim, err, log)
				return
			}
			log.InfoContext(ctx, "removed source cleaned up", "count", removed)
			return
		}
		for _, id := range ids {
			if err := w.index.Delete(ctx, claim.Scope, id); err != nil {
				w.abandon(ctx, claim, fmt.Errorf("delete index content: %w", err), log.With("entry_id", id))
				return
			}
		}
		if err := w.store.Forget(ctx, claim, ids); err != nil {
			w.abandon(ctx, claim, err, log)
			return
		}
		removed += len(ids)
	}
}

// RequestRun makes a source due at once; its next run records a manual
// trigger. A run in progress is never doubled: the source is due again as
// soon as it ends.
func RequestRun(ctx context.Context, triggers Triggers, scope domain.Scope, sourceID string) error {
	if err := scope.Validate(); err != nil {
		return err
	}
	if err := domain.ValidateID(sourceID); err != nil {
		return err
	}
	if err := triggers.Trigger(ctx, scope, sourceID); err != nil {
		return fmt.Errorf("trigger synchronization: %w", err)
	}
	return nil
}
