// Package reindex follows the target indexing profile of the deployment for
// every organization, independently of any source change.
//
// Each organization serves one profile and may build another. When the
// target names a profile an organization does not serve, a build starts:
// every entry of its catalog is queued under the target at reindex priority,
// while content changes are queued under both profiles, so the served index
// stays current. Once every build task of an enabled source is final at the
// current revision of its entry, the organization serves the new profile in
// one transaction; a build task whose source did not answer is queued again
// with fresh attempts and holds the switch until the source answers or is
// disabled. Naming the served profile again cancels a build, and a third
// target replaces it. Searcher reads the served profile only, so results come
// from exactly one profile before, during and after a switch. It asks the
// access port first for the documents the member may read, and searches only
// among them; an empty set returns nothing without asking the index.
// SearchAmong serves the keyword search of the search context, which already
// holds the readable documents, narrowed by the catalog filters: it reads no
// access, keeps the first 20 documents of a search of 100 passages, and reads
// back the text of their best 3 passages under the same profile. Its
// Matches.Truncated reports a search that found more documents or filled
// its passage limit, so that more may match.
//
// RetrievePassages serves the retrieval service: it validates the query with
// the retrieval bounds, requires a collection, and reads its readable
// documents on every call, so a collection the member may not read is not
// found and an empty one returns nothing without asking the embedding
// service or the index. It resolves the served profile once, embeds the
// trimmed query with the model of that profile through the Embedder port,
// runs the hybrid search of that profile and reads the passage texts under
// it too. The embedder is optional: a Searcher without one serves the
// keyword search and refuses a retrieval with ErrEmbeddingMisconfigured.
//
// A reindex under the served profile queues every document of an
// organization, or of one source, again. Retiring a profile is a separate,
// deliberate operator step.
//
// Console serves the Indexing screen from a store alone, without the index:
// the progress of an organization with the identifiers of its profiles, its
// failed documents paged by path, a retry that makes pending again the failed
// tasks of the served and the built profile and nothing else, and a reindex.
// It checks no permission. See docs/implementation/05-indexing.md.
package reindex
