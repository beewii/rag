// Package search is the bounded context of search in RAG: the catalog
// search by metadata, and later the keyword search with its snippets (#47).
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
// Errors and logs carry identifiers only, never a filter text, a name or a
// path. See docs/implementation/07-search.md.
package search
