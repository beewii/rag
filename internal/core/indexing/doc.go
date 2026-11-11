// Package indexing is the bounded context for the search index: the passages
// derived from documents, and the search over them.
//
// An index is reachable only within a tenant and an organization. Every
// operation of the port takes a Scope, and there is no search without one:
// the engine applies no organization filter unless it is given.
//
// The index holds derived passages, never source files. It keeps the text of
// each passage, as decided in docs/implementation/01-indexing-foundation.md,
// and that text never appears in logs or errors. The context returns passages
// and never generates an answer.
//
// Index data follows the lifecycle of its owners: a write is refused once the
// tenant or the organization of its scope is deleted, and their purge removes
// their passages.
//
// The engine and its storage stay behind the port in port/driven. Indexing
// profiles and embeddings join this context with the indexing epic; until
// then the index is full-text only.
package indexing
