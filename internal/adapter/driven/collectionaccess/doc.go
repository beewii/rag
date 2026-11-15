// Package collectionaccess wires the access port of the indexing context to
// the effective access service of the collections context, so that each core
// context keeps its own types and imports neither the other. A search asks
// it for the documents a member may read: the catalog entries of the
// collections granted to the member, which are the identifiers the index
// holds documents under. It translates the errors of one context into the
// other and adds nothing to the answer.
package collectionaccess
