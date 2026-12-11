// Package synchronization keeps the catalog of each source up to date: a
// worker claims a due source under a lease, walks its discovery page by page,
// and commits each page with the cursor after it, so a run that stops resumes
// from its last committed page and repeating a page changes nothing. The
// last page ends the run in the same transaction, so a completed discovery is
// never walked again.
//
// A run is one synchronization of one source, and a source has at most one
// run in progress. The lease fences every write of a run: a worker whose
// lease expired or was taken back commits nothing more, and the worker that
// claims the source next resumes the same run. A cursor the provider refuses
// restarts the discovery from its first page within the same run; a run whose
// source changed since its discovery started restarts the same way.
//
// A disabled source, or a suspended tenant or organization, is not
// synchronized and keeps its catalog: a run in progress for it ends cancelled
// at its next page. A failed run, whatever page it reached, leaves the
// catalog as its committed pages made it and makes its source due again after
// an exponential backoff. A manual trigger makes a source due at once and
// never starts a second run.
//
// Decide gives the content state of each item a page reports: new when the
// catalog does not know it, changed when its version, its size, or a
// fingerprint the connector declares differs, and the stored state
// otherwise, so a pending change is never lost. A rename alone changes no
// content.
//
// A run that walked every page of its discovery without an error ends with
// its sweep: it deletes the index content, then the entry, of what the
// previous complete discovery missed and this one did not see, then marks
// missed what this one did not see, and ends the run. A failed, cancelled or
// partial run never sweeps. A sweep that stops resumes as a sweep, without
// walking the source again.
//
// A connector that lists changes reports a change token with the last page
// of a discovery, which the run keeps once it succeeded. The next runs of the
// source are then runs of changes: they walk nothing, read the pages of
// changes after the token, and commit each page with the token after it, the
// last page ending the run. An item a page reports is decided as a
// discovered one; an item it reports removed leaves the catalog at once, its
// index content first, without waiting for two discoveries. A run of changes
// never sweeps and marks nothing missed. A token the connector refuses turns
// the run into a discovery, as a changed source does, and a run walks a
// complete discovery anyway once the last one is older than the full
// interval, which bounds how long a change the listing missed stays unseen.
// A failed run of changes keeps the token after its last committed page; a
// failed or cancelled discovery keeps none.
//
// Removing a source leaves a cleanup to the worker: it deletes the index
// content of the entries of the source, then the entries, a page at a time,
// and retries with the same backoff until none is left.
//
// Runs hold identifiers, times, counters and a classified reason, the cursor
// of a run in progress only, and the change token the next run starts from.
// Logs carry source and run identifiers,
// counters and reasons: never a name, a path, a cursor, a change token, a provider message or
// a credential. The credential of a source is opened for each connector call
// only. Console serves the Catalog and Sync runs screens: the catalog of a
// source, its run history without cursors or change tokens, and the manual trigger.
package synchronization
