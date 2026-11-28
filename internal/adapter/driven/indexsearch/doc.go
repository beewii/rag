// Package indexsearch wires the keyword port of the search context to
// reindex.Searcher, the one read path into the index, so that neither core
// context imports the other. The search context calls it with the entries it
// already holds as readable for the member, narrowed by the catalog filters;
// the Searcher searches the profile the organization serves among them and
// reads back the text of the best matched passages. An error it returns
// keeps its classification but never the message of the index, which a log
// line would otherwise carry with a query or a passage.
package indexsearch
