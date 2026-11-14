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
// The engine and its storage stay behind the port in port/driven, and so does
// the embedding service: Embedder turns texts into the vectors of a model,
// named with its exact dimension by domain.EmbeddingModel. A vector of
// another dimension is an error, never truncated. Its failures come in three
// classes: a batch refused for its content fails the document, while an
// unavailable or a misconfigured service never does. Indexing profiles join
// this context with #35; until the pipeline of #36 uses the embedder, the
// index is full-text only. See docs/implementation/05-indexing.md.
package indexing
