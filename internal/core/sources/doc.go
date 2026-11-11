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
// This context holds no credential yet; their encrypted storage lands with
// issue #14. See docs/implementation/02-sources-and-connectors.md.
package sources
