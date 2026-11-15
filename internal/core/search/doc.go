// Package search is the bounded context of search in RAG: the catalog
// search by metadata, and the keyword search with its snippets.
//
// Every member of an organization may search, and finds only the catalog
// entries the effective access service of the collections context returns
// for them, which the Access port owned here answers on every request.
// Administration rights open no content, and a document in no collection
// appears in no search. A search passes the readable entries to the store,
// which applies them in the query before the filters, the ordering and the
// page, so no page is built from an entry the member may not read; an empty
// set queries nothing, a set above the bound is an error, and a collection
// the member may not read is not found. The choices pass the readable
// collections only, so they answer above the bound too, with the collections
// to narrow the search by.
//
// Results are ordered by path, then entry identifier, and paged by a cursor
// that names the last entry of a page. A cursor whose entry left the catalog
// starts again from the first page; one whose entry is no longer readable
// still positions the page, its path never returned. No total is counted.
// Keywords make the search a keyword search: the filters narrow the readable
// entries in the catalog, the Keywords port searches the index among the
// remaining ones, before ranking and the limit, and the best 20 documents
// come back unpaged, in the order of the index, each with a snippet per
// matched passage. Page.Truncated reports a keyword search that may have
// left matching documents out, because more than 20 matched or the search
// filled its passage limit. A snippet is raw text with the spans of its matches,
// marked approximately, for the page to escape and mark; it is never
// persisted, cached or logged.
//
// Errors and logs carry identifiers only, never keywords, a snippet, a
// filter text, a name or a path. See docs/implementation/07-search.md.
package search
