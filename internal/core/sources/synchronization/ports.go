package synchronization

import (
	"context"
	"time"

	"github.com/beewii/rag/internal/core/sources/catalog"
	"github.com/beewii/rag/internal/core/sources/credential"
	"github.com/beewii/rag/internal/core/sources/domain"
)

// Claim is the lease of one worker on one source.
type Claim struct {
	Scope    domain.Scope
	SourceID string
	// Token identifies the lease: every write of the claim requires it.
	Token string
	Lease time.Duration
	// Failures counts the consecutive failed attempts before this claim.
	Failures int
	// Removed is a source removed since: the claim is its cleanup.
	Removed bool
}

// Run is the run of a claimed source.
type Run struct {
	ID      string
	Trigger Trigger
	Mode    Mode
	// Cursor is where the discovery resumes; empty starts it.
	Cursor string
	// ChangeToken is where the changes of a ModeChanges run resume.
	ChangeToken string
	// Discovered is a run that walked every page of its discovery: it
	// resumes with its sweep.
	Discovered bool
	Counters   Counters
}

// Start is a run ready to walk its source.
type Start struct {
	Run    Run
	Source domain.Source
}

// Page is one committed page of a run.
type Page struct {
	RunID string
	// SourceVersion is the version of the source the page was discovered
	// with.
	SourceVersion time.Time
	Entries       []catalog.Entry
	// Next is the cursor after the page; empty ends the discovery.
	Next string
	// ChangeToken is the change token the last page reported, if any: the
	// run keeps it once it succeeds, for the next one to read changes from.
	ChangeToken string
	// Changed holds the provider identifiers of the known entries whose
	// content changed: their extraction is pending again.
	Changed  []string
	Counters Counters
}

// Changes is one committed page of a ModeChanges run.
type Changes struct {
	RunID string
	// SourceVersion is the version of the source the changes were read
	// with.
	SourceVersion time.Time
	// Entries are the items that appeared or changed, and Changed the
	// provider identifiers of the known ones whose content changed.
	Entries []catalog.Entry
	Changed []string
	// Removed are the entries Vanished returned, whose index content is
	// deleted.
	Removed []string
	// Token is the change token after the page.
	Token string
	// Last ends the run: no other page follows now. Interval is then when
	// the source is due again; a pending manual trigger makes it due at
	// once.
	Last     bool
	Interval time.Duration
	// Counters count the entries; the store counts the removals itself.
	Counters Counters
}

// Sweep is the end of a run that walked every page of its discovery.
type Sweep struct {
	RunID string
	// SourceVersion is the version of the source the discovery walked.
	SourceVersion time.Time
	// Interval is when the source is due again; a pending manual trigger
	// makes it due at once.
	Interval time.Duration
}

// Failure is how a run failed.
type Failure struct {
	RunID  string
	Reason Reason
	// Delay is when the source is due again; a pending manual trigger makes
	// it due at once.
	Delay time.Duration
	// Interval is when an inactive source is due again.
	Interval time.Duration
}

// Store persists the schedule of sources, their runs and the cleanup of the
// removed ones. Every write of a claim checks its lease, takes the lifecycle
// write barrier, and fails with ErrLeaseLost, committing nothing, once the
// lease is gone.
type Store interface {
	// Claim leases a due source for lease, skipping the tenants that already
	// hold tenantLimit unexpired leases. Nothing due is ErrNothingDue.
	Claim(ctx context.Context, lease time.Duration, tenantLimit int) (Claim, error)
	// Begin resumes the run in progress of the claimed source, or starts one
	// with the trigger the schedule holds, and renews the lease. A new run
	// reads changes when the latest ended run of the source left a change
	// token for the same version of the source and followed a complete
	// discovery that ended less than full ago; it walks a discovery
	// otherwise. A run whose source changed since it started restarts as a
	// discovery. A disabled
	// source or a suspended owner is ErrInactive: Begin then ends its run in
	// progress cancelled, makes the source due after interval and releases
	// the lease. An absent source is domain.ErrNotFound and a deleted owner
	// domain.ErrOwnerDeleted.
	Begin(ctx context.Context, claim Claim, interval, full time.Duration) (Start, error)
	// Commit writes the entries of a page, moves the cursor of the run and
	// adds to its counters in one transaction, and renews the lease. The
	// last page, without Next, also records that the run walked its whole
	// discovery, so that a resumed run goes to its sweep. A disabled source
	// or a suspended owner is ErrInactive, and a source changed since
	// SourceVersion ErrSourceChanged: neither commits anything, here as in
	// Remove and Complete.
	Commit(ctx context.Context, claim Claim, page Page) error
	// Removable returns up to limit entries the source holds that an
	// earlier complete discovery missed and the run did not see. It makes
	// the checks of Commit, before any index content is deleted, and marks
	// them for reprocessing, so that an entry whose removal stops halfway
	// and whose document comes back unchanged is still indexed again.
	Removable(ctx context.Context, claim Claim, sweep Sweep, limit int) ([]string, error)
	// Remove deletes those of the entries that are still removable and adds
	// their count to the removed counter of the run, returning it. Their
	// index content is gone: it completes the removal of a source disabled
	// or edited since Removable.
	Remove(ctx context.Context, claim Claim, sweep Sweep, entryIDs []string) (int, error)
	// Complete marks missed every entry the run did not see, counts them as
	// newly missed, ends the run succeeded, clears the failures and releases
	// the lease, in one transaction. It returns the newly missed count, and
	// refuses while a removable entry remains.
	Complete(ctx context.Context, claim Claim, sweep Sweep) (int, error)
	// Restart clears the cursor and the counters of a run, and makes it a
	// discovery: the change token of a ModeChanges run is forgotten.
	Restart(ctx context.Context, claim Claim, runID string) error
	// Vanished returns the entries the source holds for the provider
	// identifiers a page of changes reports removed. Like Removable, it
	// makes the checks of Commit before any index content is deleted, and
	// marks them for reprocessing.
	Vanished(ctx context.Context, claim Claim, changes Changes, providerIDs []string) ([]string, error)
	// CommitChanges writes the entries of a page of changes, deletes its
	// Removed entries, moves the change token of the run and adds to its
	// counters in one transaction. The last page also ends the run
	// succeeded, clears the failures and releases the lease; any other
	// renews the lease. It returns the count of entries deleted, and
	// refuses as Commit does.
	CommitChanges(ctx context.Context, claim Claim, changes Changes) (int, error)
	// Fail ends a run failed, clears its cursor, and the change token of a
	// discovery, which never swept, counts one more failure,
	// makes the source due after Delay and releases the lease. A source that
	// is disabled, or whose owner is suspended, ends its run cancelled
	// instead, without a failure, due after Interval: Fail then returns
	// ErrInactive.
	Fail(ctx context.Context, claim Claim, failure Failure) error
	// Release gives the lease back and makes the source due after delay,
	// counting one more failure when failed. The run in progress stays
	// resumable.
	Release(ctx context.Context, claim Claim, delay time.Duration, failed bool) error
	// Leftovers returns up to limit identifiers of the entries a removed
	// source left.
	Leftovers(ctx context.Context, claim Claim, limit int) ([]string, error)
	// Forget deletes entries a removed source left.
	Forget(ctx context.Context, claim Claim, entryIDs []string) error
	// Close ends the cleanup of a removed source and drops its schedule.
	Close(ctx context.Context, claim Claim) error
	// Prune deletes the ended runs that ended before endedBefore.
	Prune(ctx context.Context, endedBefore time.Time) (int, error)
}

// Triggers makes a source due at once.
type Triggers interface {
	// Trigger makes the source of the scope due now, and its next run
	// manual. A source of another scope is domain.ErrNotFound, a deleted
	// owner domain.ErrOwnerDeleted, and a disabled source or a suspended
	// owner ErrInactive.
	Trigger(ctx context.Context, scope domain.Scope, sourceID string) error
}

// Catalog reads the entries a page already knows.
type Catalog interface {
	Lookup(ctx context.Context, scope domain.Scope, sourceID string, providerIDs []string) (map[string]catalog.Entry, error)
}

// Credentials loads the sealed credential of a source.
type Credentials interface {
	LoadCredential(ctx context.Context, scope domain.Scope, id string) (credential.Sealed, error)
}

// Index deletes the index content of a catalog entry, in the scope of its
// organization. Deleting absent content succeeds.
type Index interface {
	Delete(ctx context.Context, scope domain.Scope, entryID string) error
}
