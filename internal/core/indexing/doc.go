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
// unavailable or a misconfigured service never does.
//
// An indexing profile, domain.Profile, fixes the extraction version, the
// chunking, the embedding model with its dimension, and the options of the
// index. Profiles are defined here, never changed in place, and registered
// by a migration under a storage number. Every index operation names its
// profile, each profile has its own storage, and a passage carries its
// vector, refused before any write when its dimension is not the profile's,
// so a search never mixes vectors of two profiles. The keyword search stays
// lexical; retrieval is hybrid, its query embedded here with the model of the
// profile it searches, so the index calls no model.
//
// The pipeline subpackage indexes the catalog: it claims the tasks of the
// queue, extracts, chunks, embeds and writes each document, fenced by its
// task, through Index.Apply. The reindex subpackage follows the target
// profile: it builds it beside the served one for each organization,
// switches once the build is final, and its Searcher is the one read path:
// it searches the served profile only, among the documents the effective
// access of the member allows, which it reads through the Access port of
// port/driven on every search. A search never runs unfiltered: a member who
// reads nothing gets nothing without the index being asked. The keyword
// search of the search context asks it through SearchAmong with the readable
// documents it already holds, and reads back passage text through the
// Passages method of the port.
//
// The retrieval subpackage serves the retrieval API and the MCP server: the
// Searcher validates a retrieval query with bounds of its own, reads the
// readable documents of one collection, embeds the query through the
// Embedder port and runs Index.HybridSearch among them, and the service names
// the documents, sources and collection of the passages. See
// docs/implementation/05-indexing.md,
// docs/implementation/06-collections-and-access.md and
// docs/implementation/08-exposure.md.
package indexing
