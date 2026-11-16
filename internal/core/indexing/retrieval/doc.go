// Package retrieval returns, for a member, a query and one collection, the
// most relevant passages of that collection the member may read, each with
// its text and a reference to its document, source and collection. The
// retrieval REST API (#52) and the MCP server (#53) call it; it generates no
// text.
//
// The passages come from reindex.Searcher, the one read path into the index,
// through the PassageReader port: the Searcher validates the query with the
// retrieval bounds, reads the readable documents of the collection from the
// effective access service on every call, embeds the query with the model of
// the profile the organization serves, and runs the hybrid search of that
// profile among them. The MetadataStore port then names the documents, their
// sources and the collection, within the scope, and only for documents still
// in the collection: a passage whose reference is gone is left out, never
// named from another collection.
//
// A request names exactly one collection: a collection the member may not
// read answers as an unknown one, and a readable collection with no readable
// document returns no passage without calling the embedding service or the
// index. An omitted limit is DefaultRetrievalLimit passages. Passages come
// best first by fused score, several of one document included, and a score
// ranks passages within one response only. The hybrid search has no
// relevance threshold: a collection with indexed passages always returns
// some. The full-text ranking reads the whole query, while the embedding
// service reads at most the token budget it is run with, 512 tokens in the
// development stack, so the vector of a longer query stands for its
// beginning.
//
// Errors keep their class for errors.Is (the indexing sentinels, such as
// ErrInvalidSearch, ErrUnknownCollection, ErrTooManyDocuments,
// ErrEmbeddingUnavailable or ErrStorageUnavailable) and never carry a query,
// a passage, a name, a path or a key: an error from below is wrapped behind a
// fixed message. The package logs nothing. See
// docs/implementation/08-exposure.md.
package retrieval
