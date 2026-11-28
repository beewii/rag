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
// Removing a source leaves a cleanup to the worker: it deletes the index
// content of the entries of the source, then the entries, a page at a time,
// and retries with the same backoff until none is left.
//
// Runs hold identifiers, times, counters and a classified reason, and the
// cursor of a run in progress only. Logs carry source and run identifiers,
// counters and reasons: never a name, a path, a cursor, a provider message or
// a credential. The credential of a source is opened for each connector call
// only. Console serves the Catalog and Sync runs screens: the catalog of a
// source, its run history without cursors, and the manual trigger. See docs/implementation/03-synchronization-and-catalog.md.
package synchronization
