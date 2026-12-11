# Product vision

## Purpose

RAG is the document knowledge service of the BeeWii ecosystem. It works on
documents that stay in external storage systems and document applications. It
is not a document management system and never becomes a new file repository.

An organization connects its sources, keeps a document catalog up to date,
indexes the content that retrieval needs, and organizes documents into
collections that carry access. RAG finds and returns passages; it never
generates an answer. Retrieval-augmented generation happens in Chat: when a
prompt is linked to a collection, Chat asks RAG for the passages that
member may read, then sends the augmented prompt to a model.

## Guiding principles

- External sources remain the reference for files.
- RAG keeps only the metadata and derived indexes that search and retrieval
  need.
- Every result is controlled within the tenant, the organization, and the
  access actually granted to the person asking.

## Place in the ecosystem

RAG runs beside the other BeeWii applications:

- **Console** is the out-of-band control plane. Over App Covenant and mutual
  TLS, it provisions tenants, domains, organizations, members, memberships, and
  teams in RAG, and writes the service bindings that tell each application
  where a tenant reaches another one. It never sees a document or a passage.
  RAG keeps serving the state already provisioned while Console is down.
- **Chat** holds conversations. It reaches RAG through a chat-to-rag
  service binding and calls it with the signed-in member's delegated access
  token, issued by the shared identity provider for the `rag` audience.
  RAG applies that member's tenant, organization, and collection access.
- **Xolo** is the model gateway, through which Chat reaches its models. RAG
  does not call it for embeddings: they come from `indecis-serve`, which the
  operator runs beside RAG.

A binding is a link, never a credential. RAG still enforces its own tenant,
domain, member, and collection rules on every call.

## Capabilities

### Source connections and synchronization

- Declare and administer connections to external document sources.
- Initial connectors are S3-compatible object storage, first, and SMB file
  shares. The architecture admits later connectors for hosted drives and
  workspace applications that expose an API. A connector plugin adds one
  without a core change: it offers each organization the locations set up in
  its own pages, and a source names one of them. A source is always a remote
  reference: RAG never accepts a file upload as a source.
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
- A periodic full discovery is the detection path: the connectors push no
  change event. Between two of them, a connector that lists the changes of
  its source since a token is read from that listing instead. A document
  leaves the catalog, with its index content, only after two complete
  discoveries omit it, or when that listing reports its removal.

### Indexing

- Extract usable content, including through OCR when needed, then produce and
  store embeddings and search indexes inside RAG. Embeddings come from
  `indecis-serve`, over its OpenAI-compatible endpoint, behind a port that
  keeps the domain independent of the provider. Background calls carry the
  key of the deployment, never a member's token.
- Reindex independently of any source change when the extraction pipeline, the
  chunking, or the embedding model changes.
- Identify and version indexing profiles, and let indexes coexist when needed.
  A profile fixes the extraction pipeline, the chunking and the embedding
  model with its dimension; it never changes in place, and each profile has
  its own index storage. The deployment chooses the active profile, and an
  organization switches to a new one only once it is fully built.

### Search in RAG

- People search the catalog by name, path, type, source, collection, and
  dates, and by keywords in the extracted text, with snippets.
- This search is lexical. It is neither semantic nor generative.
- Every member searches only the collections they may read, through the
  effective access service; administration rights open no content, and a
  document in no collection appears in no search.
- A snippet is built at query time from the passage text the index already
  keeps, only for readable passages, and is never persisted, cached or
  logged. A result names its document, its path and its source, and links
  to no external address.

### Retrieval for Chat

- Hybrid retrieval, semantic and full-text, returns the relevant passages of
  one collection with references to their documents, sources, and
  collections.
- It only ever searches the collections the requesting member may read.
- Chat links a conversation to at most one collection, and a conversation
  without one never calls RAG. Chat writes the answer, cites the passages it
  used, and keeps their references, never their text.

### Collections and access

- A collection is a logical grouping of documents and the unit of access. It is
  distinct from a source and from a technical index.
- A document enters a collection by an explicit link, and may belong to
  several; a document in no collection is readable by no member.
- Access to a collection is granted to members and teams within their
  organization. A grant carries one right, read, and opens nothing to
  identity-provider groups or to the whole organization. Managing
  collections is an organization permission that opens no content.
- Effective access is resolved on every request by one core service, so a
  revoked grant or a suspension takes effect on the next request without
  reindexing.
- Every search, content retrieval, and API or MCP response enforces tenant
  isolation and effective access.
- Collection access lists are the business access control. The architecture
  does not prevent inheriting native permissions from sources.

### Exposure

- An authenticated API returns retrieval results traceable to their source
  documents.
- It authenticates the member with the delegated access token whose audience
  contains the configured RAG audience, `rag` by default. Chat is its
  consumer, RAG issues no API key of its own, and RAG has no identity toward
  Xolo.
- Every entry point, the web interface, the API and an MCP server, goes
  through the same core services and authorization checks. No access protocol
  can bypass collection access lists.

### Plugins

- Out-of-process programs extend RAG. A platform plugin serves the whole
  instance from the platform pages. A tenant plugin is offered by the
  platform and enabled by each tenant owner, and serves only the tenants that
  enabled it.
- Plugin pages render inside the RAG shell, with their own navigation, behind
  permissions granted to RAG roles. A plugin may also declare anonymous
  public routes, under every protection of the host. A plugin can keep its
  own data, receive RAG's change events, render blocks in RAG pages, and
  serve extension services that a core context consumes through a port of
  its own ([Plugins](../development/plugins.md)).
- No document, passage, extracted text, index content, collection grant,
  source credential or access token ever reaches a plugin. Events carry
  identifiers; views carry identifiers, names, slugs, roles and statuses.
- A connector plugin is the one way content crosses the boundary, and only
  towards RAG: it streams the documents of the locations it reaches, which
  RAG processes like those of any source. It receives identifiers only, and
  keeps the account and the credential of each location itself.
- A plugin never receives RAG's credentials, its environment, or access to a
  core table or a tenant index schema. It owns one database role and one
  schema, and reads the core only through the frozen views of
  `plugin_api_v1`, which expose no email, display name or locale.
- A plugin that needs credentials for an external system keeps them in its
  Host secrets, encrypted by RAG, never in its own schema.
- Plugin permissions and activation never open a collection: retrieval stays
  within the effective access service.
- Plugin processes are started by the server, which also delivers their
  events, by the worker, to notify a tenant purge and to reach connector
  plugins during synchronization and indexing, and by the uninstall command.
  No other job starts a plugin.

## Document handling constraint

RAG never keeps a durable local copy of source files. Documents stay in
their original storage or application; RAG never imports them into a file
store of its own.

Extraction, OCR, and embedding still need the bytes or text of a document. The
architecture favors streamed reads and transient processing, without
persisting originals. Any temporary file, and any persistence of extracted text
or chunks, is an explicit decision reviewed against this constraint, never a
default inherited from a library.

One such decision is taken: the index keeps the text of each indexed passage,
which full-text search and snippets need.

RAG guarantees that no source file is kept on durable storage: the bytes
of a document are streamed to the worker and processed in memory, with no
temporary file. Extracted text is never persisted: it goes in memory from
extraction to indexing, and a reindex reads the document again. The
retained formats are PDF, PNG and JPEG images, plain text, Markdown, CSV,
DOCX and ODT.

## Architecture orientations

- A modular monolith with a core and adapter separation, and asynchronous
  synchronization and indexing in the worker. No microservices.
- Connector contracts belong to the consuming core context; each provider gets
  a dedicated adapter. Discovery and reading are separate from synchronization
  and indexing decisions. Advanced capabilities, such as incremental changes or
  source permissions, are optional per provider. Providers are not hidden
  behind a generic file-protocol abstraction.
- Embedding provider, model profile, indexing strategy, and search backend are
  decoupled. A model change may require a new index and a reindex; vectors from
  different spaces are never mixed naively.
- Metadata and indexes stay in the application's own infrastructure, with a
  simple operational stack.
- Third-party document or search engines are reused by composition. Their
  storage structures, temporary files, migrations, and filtering never dictate
  the product's security or retention policy. The one accepted exception is the
  search engine creating its own tables inside a tenant index schema.
- Synchronization and indexing are resumable, idempotent, and observable. An
  unreachable source never deletes its catalog; a deletion is confirmed by a
  reliable discovery. Synchronization runs in the worker process as the data
  plane role, never as the database owner.
- Tenant and organization isolation covers metadata, tasks, indexes, and
  results, including tables created or used by third-party libraries. The
  existing row-level security does not protect new tables automatically. The
  index has none: its isolation comes from one schema per tenant and from the
  index adapter.
- Source credentials are stored only encrypted, under a key the operator holds
  outside the database. They are write-only and never appear in logs,
  responses, or audit facts. Connectors reach only the networks the operator
  allows.
  Access tokens received from Chat are verified, never stored, and never
  logged.

## Fit with tenancy

- Members, memberships, and teams come from Console; in managed mode they are
  read-only in RAG. Sources, collections, and their access grants are local
  to RAG.
- Sources, catalog entries, and collections are organization data: they carry
  `tenant_id` and `organization_id` and run under forced RLS. A tenant role
  never opens them, as for any organization content.
- Index storage is one PostgreSQL schema per tenant and indexing profile. Its
  tables belong to the search engine and carry no scope column: the index
  adapter scopes every passage and every search to an organization.
- Teams grant no access by themselves. A collection grant that names a team is
  what opens access to its members. Removing a membership or a team removes
  the grants that name it.
- A tenant plugin is off for a tenant until that tenant enables it. Its
  pages, settings, events and views reach the tenants that enabled it only.
  Its own schema sits outside the core tables and their RLS: the views of
  `plugin_api_v1` scope what it reads, and the plugin scopes its own data.
- Product resources take part in the [resource lifecycle](../operations/resource-lifecycle.md):
  write barrier, export coverage, and transactional purge.
- New product behavior follows [Add a vertical slice](../development/adding-a-vertical-slice.md)
  and the [security and GDPR checklist](../development/security-privacy-checklist.md).

## Scope

Included: S3 and SMB sources, inventory and periodic incremental
synchronization, extraction and OCR for the retained formats, persisted
embeddings obtained from indecis-serve, collections, member and team access,
catalog and keyword search, and retrieval for Chat through an API
authenticated by the member's delegated token.

Not RAG's role: generating answers, the conversation interface, and storing
conversations. Chat owns them.

Possible extensions: an MCP server on the same services, further connectors,
synchronization of each provider's native permissions, tokens for external
agents, several search infrastructures, and complex distributed orchestration.

"Never download" can also mean "never transfer its bytes to the server",
which would require moving extraction and indexing next to the sources. RAG
commits to no durable storage of originals only.
