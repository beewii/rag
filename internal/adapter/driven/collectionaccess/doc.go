// Package collectionaccess wires the access ports of the indexing and the
// search contexts to the effective access service of the collections
// context, so that each core context keeps its own types and imports none of
// the others. Search answers the readable entries and collections of a
// member for the catalog search. A search asks
// it for the documents a member may read: the catalog entries of the
// collections granted to the member, which are the identifiers the index
// holds documents under. It translates the errors of one context into the
// other and adds nothing to the answer.
package collectionaccess
