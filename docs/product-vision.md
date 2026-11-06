# Product vision

## Purpose

Corpus is a multi-tenant SaaS application for retrieval-augmented document
search. It works on documents that stay in external storage systems and
document applications. It is not a document management system and never
becomes a new file repository.

An organization connects its sources, keeps a document catalog up to date,
indexes the content that semantic search needs, organizes documents into
collections, and queries that knowledge securely through an authenticated API
and an MCP server.

## Guiding principles

- External sources remain the reference for files.
- Corpus keeps only the metadata and derived indexes that retrieval needs.
- Every result is controlled within the tenant, the organization, and the
  access actually granted.

## Capabilities targeted by the MVP

### Source connections and synchronization

- Declare and administer connections to external document sources.
- Initial connectors are S3-compatible object storage and SMB file shares. The
  architecture admits later connectors for hosted drives and workspace
  applications that expose an API.
- Discover documents and synchronize their metadata: the stable identifier in
  the source when one exists, name, location or reference, size, type,
  modification time, version or change indicator, and a content fingerprint
  when the source provides a reliable one.
- Run periodic synchronization without reprocessing unchanged content.
  Recognize creations, modifications, and deletions, as well as failed or
  unavailable states.
- Never treat an entity tag as a content hash by default. Use each provider's
  own capabilities: inventories, version information, incremental change
  feeds, or cursors when available.

### Indexing and search

- Extract usable content, including through OCR when needed, then produce and
  store embeddings and search indexes inside Corpus.
- Provide semantic document search, ideally combined with full-text search,
  with references to the relevant documents and passages.
- Reindex independently of any source change when the extraction pipeline, the
  chunking, or the embedding model changes.
- Support one or more interchangeable embedding providers without coupling the
  domain to a technology or model. Identify and version indexing profiles, and
  let indexes coexist when needed.

### Collections and access

- A collection is a logical grouping of documents and the unit of access. It is
  distinct from a source and from a technical index.
- Access to a collection is granted to members and teams within their
  organization.
- Every search, content retrieval, and API or MCP response enforces tenant
  isolation and effective access.
- In the MVP, collection access lists are the business access control.
  Inheriting native permissions from sources can come later; the architecture
  must not prevent it.

### Exposure

- An authenticated API queries indexed knowledge and returns results traceable
  to their source documents.
- An MCP server exposes the same retrieval capabilities.
- Both go through the same core services and authorization checks. No access
  protocol can bypass collection access lists.

## Document handling constraint

Corpus never keeps a durable local copy of source files. Documents stay in
their original storage or application; Corpus never imports them into a file
store of its own.

Extraction, OCR, and embedding still need the bytes or text of a document. The
architecture favors streamed reads and transient processing, without
persisting originals. Any temporary file, and any persistence of extracted text
or chunks, is an explicit decision reviewed against this constraint, never a
default inherited from a library.

Open decision: "never download" can mean "never keep a file on disk" or "never
transfer its bytes to the server". The second reading requires moving
extraction and indexing next to the sources. The MVP targets no durable storage
of originals; any stricter guarantee must be confirmed before it becomes a
contractual commitment.

## Architecture orientations

- A modular monolith that keeps the core and adapter separation of this
  repository, with asynchronous synchronization and indexing where needed. No
  microservices for the MVP.
- Connector contracts belong to the consuming core context; each provider gets
  a dedicated adapter. Discovery and reading are separate from synchronization
  and indexing decisions. Advanced capabilities, such as incremental changes or
  source permissions, are optional per provider. Providers are not hidden
  behind a generic file-protocol abstraction.
- Embedding provider, model profile, indexing strategy, and search backend are
  decoupled. A model change may require a new index and a reindex; vectors from
  different spaces are never mixed naively.
- Metadata and indexes stay in the application's own infrastructure, with a
  simple operational stack for the MVP.
- Third-party document or search engines are reused by composition. Their
  storage structures, temporary files, migrations, and filtering never dictate
  the product's security or retention policy.
- Synchronization and indexing are resumable, idempotent, and observable. An
  unreachable source never deletes its catalog; a deletion is confirmed by a
  reliable discovery.
- Tenant and organization isolation covers metadata, tasks, indexes, and
  results, including tables created or used by third-party libraries. The
  existing row-level security does not protect new tables automatically.
- Source credentials and API credentials follow the existing secret practices
  and never appear in logs or responses.

## Fit with the existing foundation

- Sources, catalog entries, indexes, and collections are organization data:
  they carry `tenant_id` and `organization_id` and run under forced RLS. A
  tenant role never opens them, as for any organization content.
- Teams grant no access by themselves. A collection grant that names a team is
  what opens access to its members.
- Product resources take part in the [resource lifecycle](resource-lifecycle.md):
  write barrier, export coverage, and transactional purge.
- New product behavior follows [Add a vertical slice](adding-a-vertical-slice.md)
  and the [security and GDPR checklist](security-privacy-checklist.md).

## MVP boundaries

Included: S3 and SMB sources, inventory and periodic incremental
synchronization, extraction and OCR for the retained formats, persisted
embeddings, collections, member and team access, retrieval search, a secured
API, and MCP.

Planned extensions, not required to validate the MVP: further connectors, full
synchronization of each provider's native permissions, several search
infrastructures, an advanced chat interface, and complex distributed
orchestration.

The supported document formats, model providers, and retention policies for
derived text are established from the actual capabilities of the chosen
components and real constraints, without assuming that one dependency covers
every case.

## MVP outcome

The MVP is reached when an organization can connect an S3 or SMB source, see
its document catalog stay up to date, find information in indexed documents
through secure search, administer access through collections, members, and
teams, and use that capability through the authenticated API or MCP, without
durable retention of original files.

## Current state

The foundation provides tenants, organizations, members, teams,
authentication, provisioning, audit, and resource lifecycle. None of the
document capabilities above exists yet; they are built one slice at a time.
