// Package sources is the bounded context for sources: connections to external
// document systems, owned by one organization, and the contract a provider
// adapter implements to reach them.
//
// A source is always a remote reference to a provider location. RAG never
// accepts a file upload as a source, and a connector never writes a document
// to a local file. Sources are local to RAG: the control plane never
// provisions them, in managed mode either.
//
// Every operation is scoped to one tenant and one organization, and a write
// for a deleted owner is refused. The context checks no permission and never
// imports tenancy: the driving adapter proves that the actor holds the
// manage_sources permission of the organization before it calls a use case.
//
// The connector port in port/driven declares three capabilities every
// provider offers, a connection test, a paginated discovery, and a streamed
// read, and the optional ones a provider declares, never emulates. Each
// provider gets its own driven adapter, behind no generic file protocol, and
// dials through the guarded dialer of the composition root. A connection test
// keeps a classified outcome only, never a provider message.
//
// A credential is write-only. The credential package seals it for its source
// with AES-256-GCM under the operator's key, the store keeps the sealed record
// only, and the use cases open it for the connector of a live source when it
// dials. No read of a source returns it, and the credential types format, log
// and encode as a fixed marker. See
// docs/implementation/02-sources-and-connectors.md.
//
// The catalog package holds the document catalog of a source: the metadata
// of each document its discovery reports, never the content, and the content
// state later epics read. Its store, in port/driven, locks the source row on
// every write so that no entry lands after a removal. The synchronization
// package is the worker that keeps it up to date, page by page and resumable,
// and cleans up the catalog of removed sources. See
// docs/implementation/03-synchronization-and-catalog.md.
//
// The extraction package obtains the text of a catalog entry: it streams the
// document from its connector, in memory and within bounds, routes it to the
// extractor of its format, records the outcome on the entry, and hands the
// text on without keeping it. See docs/implementation/04-extraction.md.
package sources
