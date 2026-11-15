// Package collections is the bounded context for collections: flat groupings
// of the documents of one organization, and the unit of access.
//
// A collection is distinct from a source and from an index. It is never an
// amoxtli collection, which the index adapter keeps as the organization
// boundary. Collections are local to RAG: the control plane never provisions
// them, in managed mode either.
//
// Every operation is scoped to one tenant and one organization, and a write
// for a deleted owner is refused. The context checks no permission and never
// imports tenancy: the driving adapter proves that the actor holds the
// manage_collections permission of the organization before it calls a use
// case. That permission opens no content.
//
// A collection holds catalog entries of its organization by explicit link.
// The context sees them as catalog metadata only, never their content, and
// never imports the sources context: the store reads the catalog itself. A
// change adds or removes a bounded selection, all or none, and takes effect
// on the next request without reindexing. The grants that open a collection
// to members and teams come with #43. See
// docs/implementation/06-collections-and-access.md.
package collections
