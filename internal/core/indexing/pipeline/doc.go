// Package pipeline indexes the catalog: it claims indexing tasks, one per
// catalog entry and profile, and for each extracts the revision of its
// entry, chunks the text into passages, embeds them and writes them to the
// index of the profile.
//
// Text lives in the memory of one task, from extraction to the index write:
// it is never persisted, logged or quoted in an error. A retry reads the
// source again.
//
// Chunk follows the chunking of the profile: passages within its word and
// byte bounds, a heading path on their first line, identified by position
// and first page. Each distinct text is embedded once, before any write and
// outside every transaction; the write is fenced by the task, so a stale
// worker or a removal is never undone. A document with no passage is
// deleted from the index, and indexed with none.
//
// A failure of the document fails its task at once when it cannot change on
// its own, and after MaxAttempts attempts with backoff otherwise. An outage
// or a misconfiguration of the embedding service never fails a document: the
// task is given back and the worker stops claiming for a delay that doubles
// with each outage in a row. A failure of the deployment is retried after
// the lease. An inactive source or owner gives the task back for later.
// The store decides which profile each organization serves: a task of that
// profile sets the content state of its entry, a build task leaves it to the
// switch. Logs carry identifiers, profiles, reasons, counts and durations
// only. See
// docs/implementation/05-indexing.md.
package pipeline
