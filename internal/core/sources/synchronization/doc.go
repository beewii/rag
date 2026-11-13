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
// The page writes new entries as new and keeps the content state of known
// ones: the change decision, the missed marker and the removal rule are not
// decided here yet.
//
// Removing a source leaves a cleanup to the worker: it deletes the index
// content of the entries of the source, then the entries, a page at a time,
// and retries with the same backoff until none is left.
//
// Runs hold identifiers, times, counters and a classified reason, and the
// cursor of a run in progress only. Logs carry source and run identifiers,
// counters and reasons: never a name, a path, a cursor, a provider message or
// a credential. The credential of a source is opened for each connector call
// only. See docs/implementation/03-synchronization-and-catalog.md.
package synchronization
