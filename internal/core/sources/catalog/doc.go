// Package catalog holds the document catalog of a source: one entry per
// document its discovery reports, with the metadata the provider gave and the
// content state later epics read.
//
// An entry holds metadata only, never content, extracted text or a provider
// message, and is identified by a UUID of its own, under which epic 5 indexes
// it: the provider identifier can hold characters the index refuses. An entry
// is unique per source and provider identifier, and keeps its UUID when a
// later discovery writes it again.
//
// Synchronization decides the content state; the store keeps the state it is
// given and never derives one. Being missed by a complete discovery is a
// marker, not a state: an entry seen again loses the marker and keeps its
// state, so a pending change is never lost.
//
// Entries carry no foreign key to their source. Every write locks the source
// row and refuses an absent source, and every read requires it, so the
// entries of a removed source are left to its cleanup. See
// docs/implementation/03-synchronization-and-catalog.md.
package catalog
