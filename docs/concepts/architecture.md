# Architecture

## Overview

RAG is a modular monolith: one binary runs the web interface, the retrieval
API, the provisioning listener and the worker, over one PostgreSQL database.
See [Product vision](product-vision.md) for its purpose and scope.

A tenant is the customer, configuration, and isolation boundary. An
organization is a workspace inside one tenant. Accounts, organizations, and
memberships are tenant-scoped. Provider identities belong to a minimal global
principal, and browser sessions are global records bound to one exact hostname.
Authorization has two orthogonal axes: a tenant role (`owner`, `member`)
supervises the tenant without reading any organization's contents, and an
organization role (`owner`, `admin`, `member`) applies inside one organization.
Every tenancy change is recorded in an append-only audit trail. Scheduled
resource deletion requires retention and an explicit export receipt before the
worker purges data; see [Resource lifecycle](../operations/resource-lifecycle.md).

Sources, their document catalog, collections and their grants are
organization data, local to RAG in both deployment modes. The external source
stays the reference: RAG keeps only metadata and derived indexes.

## Source layout

```text
cmd/rag/                                      entry point
internal/core/auth/                           tenant accounts, provider flows, handoffs, sessions
internal/core/platform/                       standalone tenant lifecycle
internal/core/accessmail/                     bounded access-email delivery
internal/core/tenancy/                        tenants, domains, organizations, memberships, teams
internal/core/indexing/                       search index port, scoped by tenant and organization, and hybrid retrieval
internal/core/sources/                        organization sources, their document catalog, its synchronization and extraction, and the connector contract
internal/core/collections/                    organization collections, their documents and grants, and effective access
internal/core/search/                         catalog search within effective access
internal/core/webhook/                        webhook subscriptions and bounded delivery
internal/core/plugins/                        tenant plugin offers, activations and lifecycle hooks
internal/adapter/driven/persistence/          pgx stores, tenant transactions, embedded migrations
internal/adapter/driven/github/               direct GitHub OAuth adapter
internal/adapter/driven/oidc/                 Google and generic OIDC adapter
internal/adapter/driven/smtp/                 informational access email
internal/adapter/driven/amoxtli/              passage index on amoxtli, one schema and pool per tenant and profile
internal/adapter/driven/netguard/             network policy and guarded dialer of source connectors
internal/adapter/driven/s3/                   S3-compatible object storage connector
internal/adapter/driven/smb/                  SMB file share connector
internal/adapter/driven/pluginconnector/      connector of plugin sources, over the connector plugins
internal/adapter/driven/extractors/           text, Markdown, CSV, DOCX and ODT extractors, in pure Go
internal/adapter/driven/indecisocr/           PDF and image extraction with indecis-ocr and pdftoppm
internal/adapter/driven/indecisserve/         embeddings through the OpenAI-compatible API of indecis-serve
internal/adapter/driven/collectionaccess/     the indexing access port, served by the collections access service
internal/adapter/driven/indexsearch/          the keyword port of search, served by the one index read path
internal/adapter/driven/webhook/              signed Standard Webhooks delivery
internal/adapter/driven/pluginhost/           plugin processes started by serve and the worker
internal/architecture/                        tests of cross-package rules, such as the read path guard
internal/adapter/driving/http/                public host routing and server-rendered pages
internal/adapter/driving/retrievalapi/        retrieval REST API under /api/v1 on tenant hosts
internal/adapter/driving/provisioning/        mTLS JSON control plane
internal/cli/                                 commands, composition, and coordinated lifecycle
internal/config/                              RAG_* configuration
internal/i18n/                                embedded message catalogs and language negotiation
pkg/pluginsdk/                                plugin SDK, a nested Apache-2.0 module
plugins/                                      bundled plugins, AGPL package main
assets/                                       embedded CSS, fonts, HTMX, and the shadcn-templ bundle
docs/                                         documentation
```

Core contexts do not import each other. HTTP, CLI, and persistence compose them
through narrow consumer-owned contracts. `make architecture` enforces that
core code imports only the standard library and packages from its own bounded
context. `internal/architecture` fails the build of any caller of effective
access, of the index search or of retrieval other than the one read path.

## Document pipeline

### Sources and connectors

`internal/core/sources` holds the sources of organizations and the connector
contract each provider adapter implements. `internal/adapter/driven/s3` and
`internal/adapter/driven/smb` are the connectors, and
`internal/adapter/driven/netguard` is the dialer every connector uses: it
reaches only the private networks `RAG_SOURCE_ALLOWED_NETWORKS` lists, and
never a link-local or cloud metadata address.
`internal/adapter/driven/pluginconnector` is the connector of plugin sources:
it hands each call to the [connector plugin](../development/plugins.md#connector-plugins)
the source names, which dials the external system itself and keeps its
credential. A source is always a remote
reference; RAG never accepts a file upload. Source credentials are sealed with
AES-256-GCM under `RAG_SOURCE_CREDENTIAL_KEY`, which never enters the
database, and stay out of logs, responses and audit facts. `serve` composes
the connectors with the source store and the credential keyring, and the HTTP
adapter serves the Sources screens, with the Catalog and Sync runs screens of
each source.

### Catalog and synchronization

`internal/core/sources/catalog` holds the catalog entry, the metadata of one
document of a source and never its content, with its content states.
`internal/core/sources/synchronization` is the worker loop that keeps it up to
date: it claims a due source under a lease, walks its discovery page by page,
commits each page with its cursor, and cleans up the catalog and the index
content of removed sources. It decides the content state of each entry from
the change indicators of its connector, and applies the removal rule: an
unreachable source never deletes its catalog, and an entry leaves the catalog,
with its index content, after two complete discoveries omit it. A run records
that it walked its whole discovery, so a run interrupted during its sweep
resumes with the sweep.

A connector may also list the changes of its source since a token, which the
last page of a discovery reports. The runs that follow then read those
changes instead of walking the source: an item the listing reports is decided
as a discovered one, and an item it reports removed leaves the catalog at
once, its index content first. A complete discovery still runs when the
connector refuses the token, when the source changed, and at least every
`RAG_SYNC_FULL_INTERVAL`, so a change the listing missed is caught. The plugin
connector is the only one that lists changes, when its plugin does.

### Extraction

`internal/core/sources/extraction` streams a document from its connector, in
memory and within bounds, routes it to the extractor of its format, records the
outcome on the catalog entry, and returns the text without storing it: no
source file and no extracted text is ever persisted, and no temporary file is
written. `internal/adapter/driven/extractors` extracts plain text, Markdown,
CSV, DOCX and ODT, and `internal/adapter/driven/indecisocr` PDF files, from
their text layer or by OCR, and PNG and JPEG images. The Catalog screen shows
the extraction outcome of each document, its reason and its OCR flag.

### Indexing

The embedding port of `internal/core/indexing` turns texts into the vectors
of a model of an exact dimension, and `internal/adapter/driven/indecisserve`
implements it over the OpenAI-compatible API of indecis-serve, with batching,
a shared concurrency bound, and retries of the failures that can clear on
their own. `internal/core/indexing/pipeline` is the indexing loop of the
worker: it claims a task under a lease, extracts the revision of its entry,
chunks the text by headings within the bounds of the profile, embeds each
distinct passage once, writes the passages fenced by the task, and records the
task indexed or failed, with the content state of the entry. Each committed
catalog page queues, in its transaction, a task per entry and profile at the
current revision, and a removal deletes the tasks before the index content.
Without `RAG_EMBEDDING_URL` the loop claims nothing and the tasks wait.

Indexing profiles are defined in `internal/core/indexing/domain` and
registered by the migrations: every index operation names its profile, and
passages carry their vectors, refused when their dimension is not the
profile's. A profile never changes in place: a change is a new profile,
indexed in its own schema beside the old one, and vectors of different
profiles never mix. `internal/core/indexing/reindex` follows
`RAG_INDEX_PROFILE` for every organization, independently of any source
change: the worker reconciles each minute, builds the target beside the
served profile while content changes go to both, switches an organization in
one transaction once its build is final, and cancels a build when the served
profile is named again. Its search reads the served profile only.
`rag index retire-profile` drops the index of a profile no organization serves
or builds. The worker checks `RAG_INDEX_PROFILE` and the registered profiles
against the definitions of the binary at startup, and deletes the index
content of a removed document under every profile in use.

`internal/adapter/driven/amoxtli` implements the index port on the amoxtli
search engine: it indexes, deletes, and searches passages within a tenant and
an organization. The index keeps the text of indexed passages. The Indexing
screen of an organization shows the totals of its served profile, the progress
of a profile being built and the failed documents with their reason,
refreshed in place while work runs, and offers, after a confirmation, to retry
the failed documents or to reindex the organization under its served profile.

### Collections and access

A collection holds catalog entries by explicit link, and a grant gives it for
reading to a member or a team of its organization. Collections are the unit of
access, distinct from sources and indexes. `internal/core/collections` holds
the collections, their document links, their grants and the one effective
access service, read on every request, and the HTTP adapter serves the
Collections, Collection documents and Collection access screens.
`reindex.Searcher` is the one read path into the index: it reads the documents
a member may read through the indexing access port, which
`internal/adapter/driven/collectionaccess` wires to that service, and searches
only among them, filtering before ranking and the limit. An empty readable set
never becomes an unfiltered search.

### Search

Every member searches the catalog metadata and the passage text of the
collections they may read. Filters combine in the database with the readable
set, keywords are plain terms matched without case or accents, under the
language amoxtli detects unioned with `simple`, and snippets are cut at query
time from the passage text the index keeps; a snippet is never persisted,
cached or logged. `internal/core/search` holds the catalog search: it reads
the readable entries and collections of the member on every request through
its access port, the entries alone deciding the results, which
`internal/adapter/driven/collectionaccess` serves from the effective access
service, and `persistence.SearchStore` applies it in one tenant query with the
filters, ordered by path and paged by a cursor of 50. With keywords, it narrows
the readable set by the filters in the catalog, then asks
`reindex.Searcher.SearchAmong` through `internal/adapter/driven/indexsearch`
for the best 20 documents among them, reads back the text of their best 3
matched passages from the index schema, and cuts a snippet of at most 200
characters from each. The Search screen, `GET /o/{slug}/search`, is open to
every member of the organization with no permission and is its only caller:
`serve` composes it with an index adapter of its own, which it uses for
searches and passage reads only. Without keywords it pages the catalog
results; with keywords it shows the best 20 documents, unpaged, each with its
snippets, escaped and with their matches in `<mark>`. Date filters are whole
days in UTC.

### Retrieval

`internal/core/indexing/retrieval` returns, for a member, a query and one
collection, the best passages of that collection the member may read, through
the same read path. The [retrieval API](../reference/retrieval-api.md) serves
it to Chat and other clients acting for a member.

## Document data

Sources, catalog entries, synchronization runs, collections, collection
documents and collection grants carry `tenant_id` and `organization_id` and
run under forced RLS, with composite foreign keys and no cascade: removing a
collection, a source or a catalog entry removes its links first, and removing
a collection, a membership or a team removes its grants in the same
transaction. A grant names an organization membership or a team, never both.
A pending deletion of their owner freezes collections, and the purge hook
deletes grants, links, collections, entries, runs and tasks, for a member
purge too.

A few operational tables hold identifiers, times and states only, without RLS,
for `rag_app` alone: the synchronization schedule of sources, the indexing
queue `indexing_tasks` (one task per catalog entry and profile, with its
revision, state, classified reason, attempts and lease, never text), the
registered profiles `index_profiles`, the profile each organization serves
and builds `organization_index_profiles`, and `index_target`, the target the
worker records from `RAG_INDEX_PROFILE`. Removing a source turns its schedule
into the cleanup of the catalog it leaves. Each catalog entry records the
revision of its content and the outcome of its last extraction, never
extracted text.

Index storage is one PostgreSQL schema per tenant and indexing profile,
`idx_<tenant>_p<n>`, without RLS. Its tables belong to the search engine and
carry no scope column: the index adapter scopes every passage and every
search to an organization, which is its amoxtli collection, filters searches
by the `_rag_entry` metadata each document carries, and refuses a write for a
deleted tenant or organization. A tenant
purge drops its index schemas and an organization purge deletes its passages.

## Tenant transactions

Every tenant-scoped store operation begins a pgx transaction, calls
`set_config('app.tenant_id', tenantID, true)`, performs its reads or writes,
then commits or rolls back. The value is transaction-local and cannot leak to
a reused pooled connection. PostgreSQL enables and forces RLS on accounts,
organizations, memberships, teams, team memberships, and tenant audit events. Missing context denies
access. Global identity tables are reached through narrow principal-scoped
functions and never expose organization data.

## Boundaries

A tenant is the customer, configuration, and PostgreSQL RLS boundary. An
organization is a workspace inside one tenant. A `users` row is an account in
one tenant; an `organization_memberships` row grants that account access to one
organization. A `teams` row groups members of one organization; a
`team_memberships` row requires the account's organization membership and
grants no access by itself. Teams are flat and carry no roles.

Authentication has a deliberately smaller global layer. A `principals` row
represents one provider-backed person and an `external_identities` row maps the
globally unique `(issuer, subject)`. A verified provider email attaches that
principal to matching pre-provisioned accounts. This allows tenant selection
without granting any cross-tenant business-data read.

The authorization axes remain independent:

- `tenant:owner` supervises accounts, organizations, and tenant audit metadata;
- `org:owner`, `org:admin`, and `org:member` control one organization; owners
  and admins hold `manage_teams` for its teams, `manage_sources` for its
  sources, and `manage_collections` for its collections;
- `admin:platform` is a global opaque permission used by local
  `/platform` routes.

A platform administrator is not implicitly a tenant account. The actor may name
their own verified email as the first owner; the new tenant account is then
linked to that principal in the same transaction, so the tenant is available to
the current session without another provider authentication. `admin:platform`
itself still grants no tenant or organization access, and managed provisioning
does not use this bootstrap behavior.

## Host and session rules

`RAG_BASE_URL`, such as `https://monapp.fr`, is both the shared application
origin and the only production OIDC callback origin. Active rows in
`tenant_domains` identify additional tenant hosts. Unknown, malformed,
suspended-domain, and suspended-tenant hosts return the same 404.

Every sign-in starts on its target host, continues through `/oidc/continue` on
the base origin, and returns through a browser-bound one-time handoff to
`/auth/complete` on the target host. The continuation is an invisible GET that
atomically consumes its single-use start, sets the base-origin binding, and
redirects to the configured provider without rendering a page. The base origin
uses the same handoff.

The session cookie carries only an opaque token. Its server row stores the
principal, exact hostname, optional active tenant, provider, and expiry. The
base origin uses `active_tenant_id`; a tenant host uses its resolved tenant and
ignores the selection. A token copied to any other hostname fails lookup.

## RLS and global tables

RLS is enabled and forced on:

- `users`;
- `organizations`;
- `organization_memberships`;
- `teams`;
- `team_memberships`;
- `tenancy_events`.

Every operation on those tables runs in a transaction with transaction-local
`app.tenant_id`. Organization-owned foreign keys include the tenant ID so a
cross-tenant relationship cannot be stored.

The global tables are `principals`, `external_identities`, `auth_requests`,
`session_handoffs`, `sessions`, `platform_events`, and the operational
`access_email_outbox`, plus `provisioning_cursor_key`, `change_publication`, and
`change_publication_state`. Publication is populated only by restricted audit
triggers; the public role has no direct read/write grant. The provisioner reads
it behind the safe publication horizon. Both audit journals share one sequence. Tenant audit retains
exactly one account or URI actor. The principal account functions (listing,
resolution, verified-email attachment and orphan-principal deletion) are
`SECURITY DEFINER`, have `pg_catalog` search paths, are revoked from `PUBLIC`,
and touch account metadata for one supplied principal only. They return no
organization rows. They run without a tenant context, where owner-only
policies let the migration owner read and relink accounts across tenants
under forced RLS; with a tenant context the owner stays scoped to it.

## Deployment ownership

`RAG_DEPLOYMENT_MODE` supplies ownership defaults: standalone is local,
managed is control-plane owned. `RAG_RESOURCE_OWNERSHIP` overrides each
resource type. Standalone can open the mTLS listener for reads before adoption;
managed and any explicit control-plane ownership require it. Public mutations
accept only local ownership, provisioning mutations only control-plane ownership.
Reads remain available. `/platform` is mounted for local administration; tenant
bootstrap requires all five participating families to be local. Team and
webhook ownership never enable platform administration.

Workers drain access emails in both modes, including previously queued work.
Provisioning PUTs never enqueue onboarding email. Webhook delivery runs only
when subscriptions are control-plane owned. Ownership changes require stopping
all writers and restarting with one policy; SQL grants are not a mode boundary.
See [adoption and detachment](../operations/provisioning-adoption.md).

Application and control-plane user authentication may share an IdP, but they
must use separate OIDC clients, secrets, and audiences. Browser OIDC sessions
never authorize the provisioning listener, which accepts only TLS 1.3 client
certificates with one allowed URI SAN.

## Standalone lifecycle

The platform administrator creates a tenant, optional domain, and first
`tenant:owner` account atomically. The transaction also appends a global audit
event and queues `access_email.send.v1` with only tenant and account IDs. The
owner signs in with the verified invited email, creates organizations in
`/admin`, then pre-provisions more accounts through `POST /admin/accounts`.
Organization roles can be assigned before first login.

The email is informational and contains only a link to
`RAG_BASE_URL/sign-in`; there is no invitation token. `first_login_at`
distinguishes invited from accepted accounts.

## Privacy consequence

The global principal creates intentional cross-tenant correlation and the
identifier-only outbox remains transient personal data. Purge and transparency
requirements are specified in
[the security and GDPR checklist](../development/security-privacy-checklist.md); they must be
validated for the concrete controller, purpose, and jurisdiction before
production.
