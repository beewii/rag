# RAG

RAG is the document knowledge service of the BeeWii ecosystem.
Organizations connect external document sources, keep a document catalog in
sync, index content, and group documents into collections that carry access.
People find documents with a catalog and keyword search. Chat performs
retrieval-augmented generation: when a prompt is linked to a collection, it
asks RAG, through its retrieval API and with the member's delegated token,
for the passages that member may read. An MCP server exposes the same
capabilities. Embeddings come from indecis-serve, and Console provisions
tenants, members, and teams. Source files stay where they are: RAG keeps
only metadata and derived indexes. See
[Product vision](docs/product-vision.md) for the goal, invariants, and MVP
boundaries.

The current code is the foundation those capabilities build on: a Cobra CLI,
PostgreSQL row-level security, tenant and organization provisioning, direct
OAuth/OpenID Connect authentication, templ and HTMX pages, Tailwind CSS, HTTP
safety middleware, and one explicit CI pipeline. On top of it, the code
implements S3 and SMB sources with their synchronized catalog, transient
extraction with OCR, indexing through versioned profiles, collections with
member and team grants, catalog and keyword search with snippets, the hybrid
retrieval service and its REST API. The MCP server and the Chat integration
are decided in the [epic 8 review](docs/implementation/08-exposure.md) and
not built yet.

A tenant is the customer, configuration, and isolation boundary. An
organization is a workspace inside one tenant. Accounts, organizations, and
memberships are tenant-scoped. Provider identities belong to a minimal global
principal, and browser sessions are global records bound to one exact hostname.
Authorization has two orthogonal axes: a tenant role (`owner`, `member`)
supervises the tenant without reading any organization's contents, and an
organization role (`owner`, `admin`, `member`) applies inside one organization.
Every tenancy change is recorded in an append-only audit trail. No billing,
tenant-specific identity provider or background-job abstraction is included.
Scheduled resource deletion requires retention and an explicit export receipt
before the worker purges data; see [Resource lifecycle](docs/resource-lifecycle.md).

## Local development

Requirements are Go 1.27.3, Node.js 24, Docker with Compose, Bash, and Make.

```sh
make setup
make dev
```

`make dev` recreates generated assets, starts PostgreSQL, Mailpit, the
development S3 and SMB servers and indecis-serve, ensures
the four development database roles, applies migrations, and starts the HTTP
server, Tailwind watcher, and access-email worker. It deliberately provisions
no tenant: the first standalone journey uses the platform console. Set
`RAG_DEV_PLATFORM_ADMIN_EMAIL` to the verified email returned by a local
provider, sign in at the base URL, then create the first tenant and owner. Each
new standalone tenant starts with one active `home` organization named `Home`;
the first owner receives `tenant:owner` and an active `org:owner` membership.
When the platform administrator uses their own verified email as that owner,
the account is linked to the current principal immediately and the tenant is
available from the existing selector without another authentication. This
does not derive tenant permissions from `admin:platform`; the roles remain
independent. The access email is queued in both the self-owned and invited-owner
flows.
`.localhost` and all its descendants resolve to the loopback address in modern
browsers and operating systems.

| Service | URL |
|---|---|
| Shared application and OIDC callbacks | <http://localhost:8080> |
| Mailpit | <http://localhost:8025> |

The Sources screens can connect the two development servers, which start with
sample files. RAG dials them on loopback, which `.env.dist` lists in
`RAG_SOURCE_ALLOWED_NETWORKS`, and a credential needs a key: set
`RAG_SOURCE_CREDENTIAL_KEY` in `.env` to the output of
`printf 'dev:%s\n' "$(openssl rand -base64 32)"`. The values below are
development-only.

| Source | Location | Credential |
|---|---|---|
| S3-compatible (versitygw) | endpoint `http://127.0.0.1:7070`, bucket `documents` | `rag-dev-access` / `rag-dev-secret` |
| SMB file share (Samba) | server `127.0.0.1`, port `1445`, share `documents` | `rag-dev` / `rag-dev-password` |

Both start with fictional sample documents, from `scripts/samples/s3` and
`scripts/samples/smb`: HR files, interviews, minutes, invoices, procedures and
care protocols, as text, Markdown, CSV, DOCX, ODT, PDF (with a text layer, or
scanned without one), PNG, JPEG, and a few unsupported formats (DOC, XLSX).
Several hold personal data, some of special categories (health, union
membership, political opinions), to exercise extraction and its privacy
rules; every person, company and identifier in them is invented, emails use
`example.com` and `example.org`, and phone numbers the ranges reserved for
fiction. `scripts/samples/generate.py` rebuilds them with LibreOffice, poppler
and ImageMagick. Their files live in the `s3_data` and `smb_data` volumes:
each version of the samples is copied once, without replacing a file already
there, and `docker compose down -v` resets them.

For GitHub development, register exactly
`http://localhost:8080/oauth/github/callback`. Google uses
`/oidc/google/callback`; generic OIDC uses `/oidc/callback`. Direct GitHub and
Google providers are rejected in production. See
[Authentication](docs/authentication.md).

The indexing worker embeds through the indecis-serve of the stack, at
`http://127.0.0.1:8089` with the development key `rag-dev-embedding-key`, as
`.env.dist` sets `RAG_EMBEDDING_URL` and `RAG_EMBEDDING_API_KEY`; without
them indexing is off and the Indexing screen only shows queued work. Its
image is built at the first `make dev` from indecis `v0.10.0` and the
`bekko-embedding-v1-a25m` model at a pinned Hugging Face revision, each
checked against its SHA-256 (`scripts/indecis`): the build downloads about
500 MB once.

OCR needs the models of the indecis-ocr release, which RAG does not ship:
`make ocr-models` downloads them with `gh`, from an account that reads
`beewii/indecis-ocr`, checks them against the release `SHA256SUMS`, unpacks
them into `.tmp/indecis-ocr-models`, and sets `RAG_OCR_MODELS` in `.env`
when it is empty. Without them, a scanned page or an image fails with
`ocr_unavailable`.

`make dev` reads `.env` again each time it restarts the server and the
worker, so a change of `.env` applies at once; a variable removed from it
keeps its earlier value until `make dev` is restarted.

`make setup` and `make dev` create `.env` from `.env.dist` only when it is
missing. The Go process never reads `.env`; outside Make, inject `RAG_*`
variables with the shell, orchestrator, or secret manager.

## Commands and verification

```sh
go run ./cmd/rag serve
go run ./cmd/rag worker
go run ./cmd/rag migrate up
go run ./cmd/rag migrate down
go run ./cmd/rag migrate down --all
go run ./cmd/rag migrate version

go run ./cmd/rag provision ensure \
  --tenant-id 00000000-0000-0000-0000-000000000101 \
  --tenant-slug demo --tenant-name "Demo tenant" \
  --domain demo.localhost \
  --organization-id 00000000-0000-0000-0000-000000000102 \
  --organization-slug main --organization-name "Main organization"

go run ./cmd/rag source-credentials rotate
go run ./cmd/rag index retire-profile <profile>
go run ./cmd/rag version
```

The optional member group requires `--member-id`, `--member-email`, and
`--member-display-name` together. `--member-tenant-role` and
`--member-organization-role` both default to `owner`: nothing else can appoint
the first tenant owner, and without one the tenant console has no reachable
route. The command uses `RAG_PROVISIONING_DATABASE_URL`, composes the same
ensure use cases as the JSON API, and never prints email or display name.

Common Make targets:

```sh
make tools
make up
make roles
make down
make generate
make proto
make proto-check
make plugins
make plugin-example
make assets
make fmt
make vet
make lint
make architecture
make test
make test-integration
make test-contract COVENANT_DIR=../app-covenant
make build
make docker-build
make verify
make release RELEASE=patch
```

`make proto` regenerates the plugin SDK gRPC code in `pkg/pluginsdk/pluginv1`
with buf and the pinned protoc plugins; no system `protoc` is needed.
`make proto-check`, part of `make verify`, fails when the committed code is
stale. The SDK is a nested module, so `fmt`, `vet`, `lint`, `vuln` and `test`
run in it too, and `make architecture` also runs `scripts/check-pluginsdk.sh`:
the SDK depends on no root package, shares the root Go version and plugin
stack, carries the Apache-2.0 SPDX header on every hand-written source, its
proto declares no option such as `go_package`, and its generated code names
no module path.

`make plugins` builds every bundled plugin under `plugins/` into
`bin/plugins/`; `make build` and `make verify` run it, and `make dev` rebuilds
the plugins and restarts `serve` after any Go, module or `pkg/pluginsdk/`
change, since bundled plugins may import `internal/`. `make plugins` also
removes every other file from `bin/plugins`, which holds bundled plugins only.
`.env.dist` points `RAG_PLUGINS_DIR` at `bin/plugins`; an existing `.env`
needs `RAG_PLUGINS_DIR=./bin/plugins` added by hand. A Dependabot update of
the protobuf generators needs `make proto` committed on its branch. The image
builds the same plugins into `/plugins`, owned by root and read-only
(`0555`), and sets `RAG_PLUGINS_DIR=/plugins`: the `nonroot` user runs them
but cannot change them. Set `RAG_PLUGINS_DIR` to an empty value to disable
them. Only `serve` starts plugins; the worker starts none. The tenant console
lists the loaded plugins at `/admin/plugins`, and a plugin with pages opens at
`/plugins/<name>/` for the tenant owner; the bundled `example` shows a greeting
setting and a write-only token, which needs `RAG_PLUGINS_SECRET_KEY`. See
[Plugins](docs/plugins.md).

`make test-integration` owns four isolated Compose services with tmpfs data
directories and fixed test-only credentials, and always removes them. In
`postgres-test`, `rag` is the bootstrap superuser, which the main suite
uses for owner fixtures. In `postgres-restricted-test`, `rag` owns the
database as a `NOSUPERUSER NOBYPASSRLS` role, as in production, and focused
tests check principal resolution and orphan purge under forced RLS, and the
provisioning of tenant index schemas. `s3-test` is a versitygw S3-compatible
server on loopback, with versioning, which the S3 connector tests reach
through `RAG_TEST_S3_ENDPOINT`. `smb-test` is a Samba server on loopback,
configured by `scripts/smb/`, which the SMB connector tests reach through
`RAG_TEST_SMB_ADDRESS`. The same target runs the plugin manager tests against
real plugin processes, and a `serve` end-to-end test that reads the
environment of its plugin from `/proc` (Linux only).
`make verify` includes this gate, so Docker is an explicit verification
dependency. The GitHub Actions jobs call the same repository targets, except
that the `image` job builds the same Dockerfile through Buildx to use its cache.

CI keeps one cache per job for the Go modules, `.tmp/go-build` and
`.tmp/staticcheck`, keyed on the Go version and both `go.sum` files, and the BuildKit
layers of the image in the GitHub Actions cache. Tests that depend on something
outside the Go test cache, such as a database, must pass `-count=1` to keep
running against a restored cache.

## Release

`make release RELEASE=patch` (or `minor`, `major`, or an explicit
`vX.Y.Z[-prerelease]`) runs `scripts/release.sh`. On a `main` without
uncommitted changes and equal to `origin/main`, it computes the next version
from the latest stable `vX.Y.Z` tag, refuses a version that is not greater or
already exists, asks for confirmation (`RELEASE_YES=1` skips it), then pushes
two annotated tags on the same commit atomically: `vX.Y.Z` for the
application and `pkg/pluginsdk/vX.Y.Z`, so that third-party plugins can
`go get` the SDK at that version. A v2 or later release needs the SDK module
path to end in `/v2` first.

The `vX.Y.Z` tag starts the [release workflow](.github/workflows/release.yaml).
It checks that the tag points to a commit of `main`, builds the image with the
version, commit and date of the tag, scans it like the `image` CI job, and
only then pushes it to `ghcr.io/beewii/rag` with provenance and SBOM
attestations, and with a GitHub build attestation that anyone can check with
`gh attestation verify oci://ghcr.io/beewii/rag:1.4.2 -R beewii/rag`. The
CycloneDX SBOM is also uploaded as a workflow artifact. A release `v1.4.2` is
tagged `1.4.2`, `1.4`, `1` and `latest`; a `v0` release gets no major tag, and
a prerelease only its exact version. The image is public:
`docker pull ghcr.io/beewii/rag:1.4.2`. GHCR creates a new package as
private, so set its visibility to public once, in the package settings, after
the first release. Deploy it with `RAG_SOURCE_URL` set to the source of the tag, such as
`https://github.com/beewii/rag/tree/v1.4.2`.

## Architecture

```text
cmd/rag/                                  entry point
internal/core/auth/                           tenant accounts, provider flows, handoffs, sessions
internal/core/platform/                       standalone tenant lifecycle
internal/core/accessmail/                     bounded access-email delivery
internal/core/tenancy/                        tenants, domains, organizations, memberships, teams
internal/core/indexing/                       search index port, scoped by tenant and organization, and hybrid retrieval
internal/core/sources/                        organization sources, their document catalog, its synchronization and extraction, and the connector contract
internal/core/collections/                    organization collections, their documents and grants, and effective access
internal/core/search/                         catalog search within effective access
internal/adapter/driven/persistence/          pgx stores, tenant transactions, embedded migrations
internal/adapter/driven/github/               direct GitHub OAuth adapter
internal/adapter/driven/oidc/                 Google and generic OIDC adapter
internal/adapter/driven/smtp/                 informational access email
internal/adapter/driven/amoxtli/              passage index on amoxtli, one schema and pool per tenant and profile
internal/adapter/driven/netguard/             network policy and guarded dialer of source connectors
internal/adapter/driven/s3/                   S3-compatible object storage connector
internal/adapter/driven/smb/                  SMB file share connector
internal/adapter/driven/extractors/           text, Markdown, CSV, DOCX and ODT extractors, in pure Go
internal/adapter/driven/indecisocr/           PDF and image extraction with indecis-ocr and pdftoppm
internal/adapter/driven/indecisserve/         embeddings through the OpenAI-compatible API of indecis-serve
internal/adapter/driven/collectionaccess/     the indexing access port, served by the collections access service
internal/adapter/driven/pluginhost/           plugin processes started by serve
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
docs/                                         extension and operational guidance
```

Core contexts do not import each other. HTTP, CLI, and persistence compose them
through narrow consumer-owned contracts. `make architecture` enforces that
core code imports only the standard library and packages from its own bounded
context. Product contexts for source connections, the document catalog,
indexing, collections, and retrieval join `internal/core` one slice at a time
under the same rules. The first one is `internal/core/indexing`: its port
indexes, deletes, and searches passages within a tenant and an organization,
and `internal/adapter/driven/amoxtli` implements it. Nothing calls it yet, so
it has no command-line wiring; see
[the epic 1 review](docs/implementation/01-indexing-foundation.md).
`internal/core/sources` holds the sources of organizations and the connector
contract each provider adapter implements, as
[the epic 2 review](docs/implementation/02-sources-and-connectors.md) decided;
`internal/adapter/driven/netguard` is the dialer every connector uses, and
`internal/adapter/driven/s3` and `internal/adapter/driven/smb` are the
connectors of the first batch. `serve` composes them with the source store
and the credential keyring, and the HTTP adapter serves the Sources screens,
with the Catalog and Sync runs screens of each source. The Catalog screen
shows the extraction outcome of each document, its reason and its OCR flag.
The Indexing screen of an organization, under the same permission, shows
the totals of its served profile, the progress of a profile being built
and the failed documents with their reason, refreshed in place while work
runs, and offers, after a confirmation, to retry the failed documents or
to reindex the organization under its served profile.
The document catalog and its synchronization by the worker follow
[the epic 3 review](docs/implementation/03-synchronization-and-catalog.md).
`internal/core/sources/catalog` holds the catalog entry and its content
states, and the persistence adapter stores it.
`internal/core/sources/synchronization` is the worker loop that keeps it up to
date: it claims a due source under a lease, walks its discovery page by page,
commits each page with its cursor, and cleans up the catalog and the index
content of removed sources. It decides the content state of each entry from
the change indicators of its connector, and applies the removal rule: an
entry leaves the catalog, with its index content, after two complete
discoveries omit it.
`internal/core/sources/extraction` is the extraction step that
[the epic 4 review](docs/implementation/04-extraction.md) settles: it streams
a document from its connector, in memory and within bounds, routes it to the
extractor of its format, records the outcome on the catalog entry, and
returns the text without storing it. `internal/adapter/driven/extractors`
extracts plain text, Markdown, CSV, DOCX and ODT, and
`internal/adapter/driven/indecisocr` PDF files, from their text layer or by
OCR, and PNG and JPEG images; the indexing pipeline calls it.
Indexing follows [the epic 5 review](docs/implementation/05-indexing.md).
The embedding port of `internal/core/indexing` turns texts into the vectors
of a model of an exact dimension, and `internal/adapter/driven/indecisserve`
implements it over the OpenAI-compatible API of indecis-serve, with
batching, a shared concurrency bound, and retries of the failures that can
clear on their own. `internal/core/indexing/pipeline` is the indexing loop
of the worker: it claims a task under a lease, extracts the revision of its
entry, chunks the text by headings within the bounds of the profile, embeds
each distinct passage once, writes the passages fenced by the task, and
records the task indexed or failed, with the content state of the entry.
Each committed catalog page queues, in its transaction, a task per entry
and profile at the current revision, and a removal deletes the tasks before
the index content. Without `RAG_EMBEDDING_URL` the loop claims nothing and
the tasks wait. `internal/core/indexing/reindex` follows
`RAG_INDEX_PROFILE` for every organization, independently of any source
change: the worker reconciles each minute, builds the target beside the
served profile while content changes go to both, switches an organization
in one transaction once its build is final, and cancels a build when the
served profile is named again. Its search reads the served profile only.
`rag index retire-profile` drops the index of a profile no organization
serves or builds. Indexing profiles
are defined in `internal/core/indexing/domain` and registered by migration
`000029`: every index operation names its profile, and passages carry their
vectors, refused when their dimension is not the profile's. The worker
checks `RAG_INDEX_PROFILE` and the registered profiles against the
definitions of the binary at startup, and deletes the index content of a
removed document under every profile in use.
Collections and their access follow
[the epic 6 review](docs/implementation/06-collections-and-access.md): a
collection holds catalog entries by explicit link, a grant gives it for
reading to a member or a team of its organization, and one effective access
service, read on every request, filters every search before ranking.
`internal/core/collections` holds the collections, their document links,
their grants and the effective access service, and the HTTP adapter serves
the Collections, Collection documents and Collection access screens.
`reindex.Searcher` is the one read path into the index: it reads the
documents a member may read through the indexing access port, which
`internal/adapter/driven/collectionaccess` wires to that service, and
searches only among them. `internal/architecture` fails the build of any
other caller of effective access, of the index search or of retrieval.

Retrieval follows [the epic 8 review](docs/implementation/08-exposure.md):
`internal/core/indexing/retrieval` returns, for a member, a query and one
collection, the best passages of that collection the member may read, each
with its text, fused score, document, source and collection.
`reindex.Searcher.RetrievePassages` validates the query (1 to 2000 code
points, no word bound), reads the readable documents of the collection on
every call, embeds the query with the model of the served profile through
indecis-serve, and runs `HybridSearch` of the amoxtli adapter: the
full-text and the vector rankings, both filtered by the readable documents
before their fusion by reciprocal rank and the limit of 6 passages, 8 at
most. `persistence.RetrievalStore` names the documents, sources and
collection. A collection the member may not read is not found, and one with
no readable document returns nothing without calling indecis-serve or the
index. The retrieval API calls it, and the MCP server (#53) will.

The retrieval API, `internal/adapter/driving/retrievalapi`, serves it to a
client acting for a member, under `/api/v1` on tenant hosts only: the base
origin answers 404.

| Route | Answer |
|---|---|
| `GET /api/v1/organizations/{organization_id}/collections` | `{"collections": [{"id", "name"}]}`, the collections the member may read, by name |
| `POST /api/v1/organizations/{organization_id}/retrieve` | for `{"query", "collection_id", "limit"}`, `{"passages": [{"text", "score", "document": {"id", "name", "path"}, "source": {"id", "name"}, "collection": {"id", "name"}}]}`, best first; no match is `{"passages": []}` |

A request carries the member's delegated access token as `Authorization:
Bearer`. Only the generic OpenID Connect provider verifies it: a signed JWT of
`RAG_AUTH_OIDC_ISSUER_URL`, not expired, with a subject and an audience that
contains `RAG_API_AUDIENCE`; without that provider every request is
`unauthorized`. The member is resolved on every request with the identity
rules of the sign-in callback, attaching a provisioned account on the first
request, but never touches the platform role, records no sign-in, creates no
session, and writes nothing when it refuses. Requests count against
`RAG_API_RATE_LIMIT_PER_MEMBER` per `RAG_API_RATE_LIMIT_WINDOW` in each
process, before the member is resolved. Errors are
`application/problem+json` with `status`, `title` and a `code`:
`unauthorized` (401), `forbidden` (403), `collection_not_found` (404),
`invalid_query` (400), `too_many_documents` (422), `rate_limited` (429),
`unavailable` (503) and `internal` (500), plus `not_found` and
`method_not_allowed` for what the API does not serve. Every response carries
`Cache-Control: no-store`, and no error or log line carries a query, a
passage, a name, a path or a token. `serve` embeds queries through
indecis-serve when `RAG_EMBEDDING_URL` is set; otherwise retrieval answers
`unavailable`. `internal/adapter/driving/retrievalapi/testdata/contract.json`
fixes the JSON shapes, and `go test ./internal/adapter/driving/retrievalapi
-run Contract` checks them.
Search in RAG follows [the epic 7 review](docs/implementation/07-search.md):
every member searches the catalog metadata and the passage text of the
collections they may read, filters combine in the
database with the readable set, keywords are plain terms matched without
case or accents, under the language amoxtli detects unioned with `simple`,
and snippets are cut at query time from the passage text the index keeps.
`internal/core/search` holds the catalog search: it reads the readable
entries and collections of the member on every request through its access
port, the entries alone deciding the results, which
`internal/adapter/driven/collectionaccess` serves from the effective access
service, and `persistence.SearchStore` applies it in one tenant query with
the filters, ordered by path and paged by a cursor of 50. With keywords, it
narrows the readable set by the filters in the catalog, then asks
`reindex.Searcher.SearchAmong` through `internal/adapter/driven/indexsearch`
for the best 20 documents among them, reads back the text of their best 3
matched passages from the index schema, and cuts a snippet of at most 200
characters from each. The Search screen, `GET /o/{slug}/search`, is open
to every member of the organization with no permission and is its only
caller: `serve` composes it with an index adapter of its own, which it uses
for searches and passage reads only. Without keywords it pages the catalog results;
with keywords it shows the best 20 documents, unpaged, each with its
snippets, escaped and with their matches in `<mark>`. Date filters are
whole days in UTC.

Every tenant-scoped store operation begins a pgx transaction, calls
`set_config('app.tenant_id', tenantID, true)`, performs its reads or writes,
then commits or rolls back. The value is transaction-local and cannot leak to
a reused pooled connection. PostgreSQL enables and forces RLS on accounts,
organizations, memberships, teams, team memberships, and tenant audit events. Missing context denies
access. Global identity tables are reached through narrow principal-scoped
functions and never expose organization data.

## Localization

The web interface and the access email are available in English, French, and
Spanish. Each request resolves its language once, in this order: the
signed-in member's account locale, the locale cookie set by the language
selector (`POST /locale`), the `Accept-Language` header, then
`RAG_DEFAULT_LOCALE`. An account locale the interface does not offer
(`pt-BR`) is kept and served in the closest supported language, or in
`RAG_DEFAULT_LOCALE` without a close one. Responses carry
`Content-Language` and `Vary: Accept-Language, Cookie`.

Signed out, `POST /locale` sets the cookie only. Signed in, it also writes the
account locale (`users.locale`), whoever owns the `member` family: it is the
one member field a person changes locally, and every other account write stays
refused under control-plane ownership. The write, its `account.updated` audit
fact, and the `member.updated.v1` publication, which carries the browser
request's own request ID, commit together; choosing the stored value again
changes nothing. In a managed deployment the control plane sends the member
`locale` with each member PUT (App Covenant `0.1.0-draft.3`), reads a local
choice back from the event feed and adopts it, then forwards it to the other
applications; its next PUT replaces the value like any member field. A
standalone deployment behaves the same without the control plane.

The access email uses `RAG_DEFAULT_LOCALE`. The provisioning API, logs,
and CLI stay in English.

Templates and handlers reference stable message keys, never literal copy.
English (`internal/i18n/locales/en.json`) is the source catalog. To add a
language, copy it to `internal/i18n/locales/<tag>.json`, named after the
canonical BCP 47 tag, and translate every value. It is discovered, offered in
the selector, and negotiated without code changes; tests fail on a missing
key or a changed formatting verb.

## Public host routing

Host dispatch happens before session authentication:

- the hostname in `RAG_BASE_URL` is the shared application and callback origin;
- an active `tenant_domains` row identifies a tenant host;
- malformed, unknown, suspended-tenant, and suspended-domain hosts receive the
  same 404 response;
- health and assets remain globally reachable.

Resolutions are memoized for `RAG_TENANT_CACHE_TTL`, unknown hostnames
included, so a request flood cannot turn into one query per request. A
provisioning change becomes visible after at most that window.

Tenant routes:

| Route | Purpose |
|---|---|
| `GET /` | redirect to sign-in or the zero/one/many organization outcome |
| `GET /sign-in` | list configured instance-wide providers |
| `POST /sign-in/{provider}` | create a hostname-bound sign-in start |
| `GET /auth/complete` | consume a one-minute browser-bound handoff |
| `POST /sign-out` | delete the tenant session and optionally end the provider session |
| `POST /theme` | store the light or dark theme of the browser, or clear it for the system setting |
| `GET /organizations` | choose from active accessible organizations |
| `GET /o/{organizationSlug}/` | organization home: overview for a manager, search and readable collections for a reader |
| `GET` and `POST /o/{organizationSlug}/members` | organization member list and changes, for `org:owner` and `org:admin` |
| `GET` and `POST /o/{organizationSlug}/teams`, `/teams/{teamSlug}`, plus `POST .../status`, `.../delete`, `.../members` and `.../members/{userID}/delete` | flat teams of organization members, for `org:owner` and `org:admin` |
| `GET` and `POST /o/{organizationSlug}/sources`, `GET .../sources/new`, `GET` and `POST .../sources/{sourceID}`, plus `POST .../credential`, `.../test`, `.../status`, and `GET` and `POST .../delete` | sources of the organization: declare, test, edit, replace the credential, disable, remove, for `org:owner` and `org:admin` |
| `GET /admin` | tenant console: organizations, for `tenant:owner` |
| `GET` and `POST /admin/organizations` and `/admin/organizations/{organizationSlug}/status` | create and suspend organizations |
| `GET` and `POST /admin/organizations/{organizationSlug}/members` | supervise one organization's memberships |
| `GET` and `POST /admin/accounts`, plus `POST /admin/accounts/{userID}/status` and `/role` | pre-provision accounts, lifecycle, and tenant role |
| `GET /admin/audit` | append-only tenancy audit trail |

The tenant console never reads an organization's contents. `GET /o/{slug}/`
requires an active membership, so a `tenant:owner` without one gets the same
404 as anybody else; granting itself a membership is how it gains access, and
that grant appears in the audit trail. The standalone bootstrap grants only the
first owner access to `Home`; because it is then the account's sole accessible
organization, `GET /` redirects directly to `/o/home/`. Standalone enables
console writes by default; managed defaults to control-plane writes and never
creates an implicit organization or membership. `RAG_RESOURCE_OWNERSHIP`
overrides ownership by resource type; reads and the audit trail remain available.

Teams group members of one organization. They are flat, carry no roles and
grant no access by themselves; `manage_teams` (held by `org:owner` and
`org:admin`) manages them. A team membership requires the account's
organization membership in the same organization, whatever its status, and
removing that membership removes the account from its teams with one
`team_membership.deleted` fact per team. Suspension never cascades. A team can
be deleted only once it has no members. The `team` and `team_membership`
ownership keys are independent; neither enables platform administration.

Sources connect an organization to external document systems. They are local
to RAG in both modes, and `manage_sources` (held by `org:owner` and
`org:admin`) manages them; a member sees no source configuration. The sources
context checks no permission itself: the HTTP adapter does, before any use
case. No source route takes the console write gate, so `RAG_RESOURCE_OWNERSHIP`
never makes them read-only. Adding a source validates the location and the
credential before any write, then declares the source and attaches the
credential in two transactions, and tests the connection when asked: a
credential that fails to attach leaves a saved source whose page asks for it.
A credential is entered, replaced, never shown again, and no form accepts a
file. A connection test runs within the request, bounded by
`RAG_SOURCE_TEST_TIMEOUT`. Without `RAG_SOURCE_CREDENTIAL_KEY` the screens say
so and refuse to save or use a credential.

Collections group the documents of an organization and are its unit of
access. Like sources they are local to RAG in both modes, and
`manage_collections` (held by `org:owner` and `org:admin`) manages them from
the Collections screens: create, rename, describe and, after a confirmation,
remove. The permission opens no content. No collection route takes the
console write gate. A name is unique within its organization without case;
an edit carries the version it was based on, so a stale form is a conflict.
The Collection documents screen lists the catalog entries a collection
holds and adds or removes up to 100 at a time, chosen among the entries of
the organization filtered by source or by a text its name or path contains.
A document leaves a collection when it is removed from it, when the
collection or its source is removed, or when it leaves the catalog; none of
these reindexes anything.
The Collection access screen grants a collection, for reading, to a member
or a team of its organization, and revokes it. A team grants nothing by
itself; a member reads a collection granted to them or to a team they
belong to, while the account, the membership, the organization and, for a
team grant, the team and the team membership are active. A suspension keeps
the grant, and removing the membership, the team or the collection removes
it. Every change takes effect on the next request. A search is filtered by
at most 20,000 readable documents, and a larger set is an error.

An `admin:platform` may supply their own verified principal email as the first
owner during standalone tenant creation. That exact account is linked at
creation and appears immediately in `GET /tenants`; a different owner email
stays unlinked until a provider returns that verified email. Platform authority
alone still grants no tenant or organization access.

The base origin also serves `GET /tenants`, tenant selection, the invisible
`GET /oidc/continue` bridge, generic `GET /oidc/callback`, and the
development-only Google and GitHub callbacks. The bridge atomically consumes
the sign-in start, sets the base-origin browser binding, and immediately
redirects to the configured provider. When local administration is enabled, the base origin serves
`/platform` for tenant creation, domain/tenant suspension, and initial-email
status. Every initiating host, including the base origin, consumes its own
handoff and creates its own hostname-bound session. Redirect origins use
configuration, never raw `Host`.

The interface follows the Apps BeeWii v2 design system: the theme in
`assets/css/beewii.css` comes from the same lineage as the one of beewii/console,
with self-hosted fonts and their SIL Open Font License texts in
`assets/fonts/`, and its light or dark roles follow the operating system
setting unless the viewer chooses a theme (`POST /theme`, kept in a cookie and
rendered as `data-theme`). Organization pages and the tenant console render
inside the application shell shared with Console and Chat
(`components/appshell`): the application switcher at the top of the side
navigation (RAG, then Chat and Console when `RAG_CHAT_URL` and
`RAG_CONSOLE_URL` name them, then the organizations), the navigation groups
the viewer may open with a lock on what the control plane owns, the account
menu at the bottom (appearance, language, organizations, tenant console,
sign-out), and a top bar with the breadcrumb, the search, and the source code
link. The organization
home shows a manager the figures of its sources, indexing and collections with
what needs an action, and a reader the search and the readable collections.
Sign-in and the tenant and organization choosers keep a centered layout.
Every page links to `RAG_SOURCE_URL`, the AGPLv3 section 13 source offer: the
shell in its top bar, the pages outside it (centered screens, platform,
notices, not found, authentication failure) in their own content, since an
HTMX fragment carries no layout.
Without JavaScript, a fallback navigation keeps every navigation destination,
the organization chooser, the switches, and the sign-out reachable. The content security policy refuses inline style
attributes, so the theme supplies the widths the sidebar primitive would set
in one.

Views compose shadcn-templ primitives imported from
`github.com/axadrn/shadcn-templ/v2`, which tracks the latest release: upgrade
it together with `github.com/a-h/templ` through
`go get github.com/axadrn/shadcn-templ/v2@latest`, and CI warns through
`make shadcn-templ-latest` when a newer release exists. Edit `.templ`,
`assets/css/globals.css`, and `assets/css/beewii.css`, then use repository
generation targets; do not edit generated templ or compiled CSS. `make assets`
copies HTMX from the pinned npm package into `assets/vendor/` and builds the
component JavaScript bundle of the module into `assets/js/`, neither of which is
committed. The layout loads both.

## Database roles and configuration

The PostgreSQL role names are fixed:

- `rag` owns the database and runs every migration. It may be
  `NOSUPERUSER NOBYPASSRLS`; no runtime role may be a member of it, because
  its owner-only account policies would then apply to that role. It is a
  member of `rag_app`, the other way around, to purge the index tables that
  role owns;
- `rag_app` runs the public data plane and is `NOBYPASSRLS`;
- `rag_provisioner` runs the control plane and CLI and is `NOBYPASSRLS`;
- `rag_webhook` runs managed delivery and is `NOBYPASSRLS`, without access
  to accounts, sessions or public application data.

Roles are a deployment prerequisite, not a migration step. Migration `000004`
aborts when any of the three roles is missing, so create them and their
credentials before running migrations, in every environment including a fresh
install. The migration grants minimum table/function privileges; it does not
create credentials. Migration `000011` additionally requires the fourth role;
create it with CONNECT on the database and USAGE on public before upgrading.
Production configuration requires four distinct PostgreSQL usernames and
`sslmode=verify-full` on all four URLs. Principal account resolution uses hardened,
fixed-search-path functions that are not executable by `PUBLIC`.

`scripts/postgres/ensure-roles.dev.sql` covers local development only: it sets
well-known passwords published in this repository and resets them on every run.
`make dev` applies it through Compose. Production creates the roles with real
credentials by another means.

Extensions are a deployment prerequisite as well. Migration `000020` aborts
unless `vector` (pgvector) and `unaccent` are installed in schema `public`. It
does not create them: pgvector is not a trusted extension, and the migration
owner is not a superuser. Install pgvector on the PostgreSQL 18 server, then
run as a superuser in the application database:

```sql
CREATE EXTENSION IF NOT EXISTS vector WITH SCHEMA public;
CREATE EXTENSION IF NOT EXISTS unaccent WITH SCHEMA public;
```

Migration `000021` creates one index schema per tenant, where `rag_app`
creates and owns the index tables. It needs one more administrator statement,
run with the role creation, and aborts without it:

```sql
GRANT rag_app TO rag WITH INHERIT TRUE, SET FALSE;
```

The same migration revokes `CREATE` on schema `public` and on the database
from `PUBLIC` and `rag_app`, and aborts if `rag_app` still holds it through
another role. Its rollback is refused while an index schema holds a table.
The index opens one pool of two connections at most per tenant in use, on top
of `RAG_DATABASE_MAX_CONNS`; see
[the connection budget](docs/implementation/01-indexing-foundation.md#connection-budget).

Migration `000022` makes index storage follow the purge: a tenant purge drops
its index schema and an organization purge deletes its passages, as
[Resource lifecycle](docs/resource-lifecycle.md) describes. The index adapter
refuses a write for a deleted tenant or organization.

Migration `000023` adds the sources of organizations. Source connectors dial
only the private networks `RAG_SOURCE_ALLOWED_NETWORKS` lists, and never a
link-local or cloud metadata address; see
[the epic 2 review](docs/implementation/02-sources-and-connectors.md#network-access).

Migration `000024` stores source credentials sealed with AES-256-GCM under
`RAG_SOURCE_CREDENTIAL_KEY`, which never enters the database.
`rag source-credentials rotate` moves them under a new key; follow
[the key runbook](docs/security-maintenance.md#source-credential-keys).

Migration `000025` adds the document catalog: the metadata of the documents of
each source, never their content. A purge of its tenant or organization
removes it; see
[the epic 3 review](docs/implementation/03-synchronization-and-catalog.md#catalog).

Migration `000026` adds the synchronization schedule of sources, without
row-level security and holding identifiers and times only, and their runs,
under forced row-level security. Every existing source is due at once. Removing
a source turns its schedule into the cleanup of the catalog it leaves. A purge
removes schedules and runs. Rolling back discards run history and refuses
while a cleanup is pending; see
[the epic 3 review](docs/implementation/03-synchronization-and-catalog.md#scheduling).

Migration `000027` records on a run that it walked its whole discovery, so
that a run interrupted during its sweep resumes with the sweep; see
[the removal rule](docs/implementation/03-synchronization-and-catalog.md#removal-rule).

Migration `000028` adds to each catalog entry the revision of its content
and the outcome of its last extraction, never extracted text; rolling back
drops the outcomes. See
[the extraction outcome](docs/implementation/04-extraction.md#extraction-outcome).

Migration `000029` registers the indexing profiles in `index_profiles` and
gives each tenant one index schema per profile, `idx_<tenant>_p<n>`, in
place of the profile-less schema of `000021`, which it drops only when it
holds no passage and no table amoxtli does not create, and aborts otherwise. Stop every server and worker before
it runs: older binaries look for the profile-less schema. A worker refuses to
start while a migration registered a profile its binary does not define, so
the release that defines a profile ships with, or before, the migration that
registers it. Each tenant and
profile in use opens its own pool of two connections at most. See
[index storage per profile](docs/implementation/05-indexing.md#index-storage-per-profile).

Migration `000030` adds `indexing_tasks`, the indexing queue: one task per
catalog entry and profile, with its revision, state, classified reason,
attempts and lease, never text. It has no row-level security, like the
schedule of sources, and rag_app alone reads and writes it. The purge hook
deletes the tasks of its owner, and no entry is deleted before its tasks.
Rolling it back discards the tasks, which the next synchronization queues
again.

Migration `000031` adds `organization_index_profiles`, the profile each
organization serves and the one being built for it, and `index_target`, the
target the indexing worker records from `RAG_INDEX_PROFILE`. Both hold
identifiers only, without row-level security, for rag_app. Every
organization with a source, removed ones included, serves the first
profile, the only one a release registered before it. Rolling it back is
refused while an organization serves or builds another profile.

Migration `000032` adds `collections` under forced RLS, with a composite
foreign key on the organization and no cascade, a trigger that freezes the
collections of an owner pending deletion, and their deletion in the purge
hook. Rolling it back is refused while a collection exists.

Migration `000033` adds `collection_documents`, the links between catalog
entries and collections, under forced RLS, with composite foreign keys on
both sides and no cascade: every removal of a collection, a source or a
catalog entry removes its links first, and the purge hook deletes them
before collections and entries. Rolling it back is refused while a link
exists.

Migration `000034` adds `collection_grants` under forced RLS: a grant names
an organization membership or a team, never both, with composite foreign
keys and no cascade. Removing a collection, a membership or a team removes
its grants in the same transaction, and the purge hook deletes them first,
for a member purge too. Rolling it back is refused while a grant exists.

Migration `000035` queues again the task of every indexed document:
searches filter by the `_rag_entry` metadata each document now carries, and
a document indexed before it is unreachable until the worker writes it
again. Stop the
indexing workers before migrating; access to documents returns as the
queue drains. Its rollback changes nothing.

The local stack runs the `pgvector/pgvector` image, and
`scripts/postgres/extensions.sql` creates both extensions when a cluster is
initialized. Init scripts run only on an empty data directory, so on a
development volume created before this change `make dev` stops at migration
`000020` with `extension ... must be installed in schema public`. Recreate that
volume with `docker compose down --volumes`, then run `make dev`. Creating the
extensions by hand is not enough there: the image base moved from Alpine to
Debian, and a data directory initialized under another C library can order
text differently than its indexes expect.

Important variables:

| Variable | Default |
|---|---|
| `RAG_HTTP_ADDRESS` | `:8080` |
| `RAG_DATABASE_URL` | local `rag_app` URL |
| `RAG_DATABASE_MIGRATION_URL` | local `rag` owner URL |
| `RAG_PROVISIONING_DATABASE_URL` | local `rag_provisioner` URL |
| `RAG_DATABASE_MAX_CONNS` | `0` (pgx default) |
| `RAG_DATABASE_AUTO_MIGRATE` | `true` |
| `RAG_DELETION_RETENTION` | `720h`; one second through 3650 days, fixed at deletion |
| `RAG_PURGE_POLL_INTERVAL` | `1m`; one second through one hour |
| `RAG_DEPLOYMENT_MODE` | `standalone` (`standalone` or `managed`) |
| `RAG_RESOURCE_OWNERSHIP` | empty; comma-separated `resource:local` or `resource:control_plane` overrides |
| `RAG_BASE_URL` | `http://localhost:8080` |
| `RAG_SESSION_TTL` | `336h` |
| `RAG_TENANT_CACHE_TTL` | `5s` (`0` disables, maximum `1m`) |
| `RAG_DEFAULT_LOCALE` | `en`; must name a catalog in `internal/i18n/locales` |
| `RAG_PLUGINS_DIR` | empty (plugins disabled); `./bin/plugins` in `.env.dist`, `/plugins` in the image |
| `RAG_PLUGINS_START_TIMEOUT` | `10s`; one second through two minutes |
| `RAG_PLUGINS_RESTART_COOLDOWN` | `30s`; one second through one hour |
| `RAG_PLUGINS_MEM_LIMIT` | empty, or a `GOMEMLIMIT` size such as `512MiB` |
| `RAG_PLUGINS_SECRET_KEY` | empty (plugin secrets refused), or standard base64 of 32 bytes |
| `RAG_CONSOLE_URL` | empty (Console absent from the application switcher); absolute URL without credentials, query or fragment, at most 2048 characters, `https` in production |
| `RAG_CHAT_URL` | empty (Chat absent from the application switcher); same rules as `RAG_CONSOLE_URL` |
| `RAG_SOURCE_URL` | empty; development only, otherwise an absolute https URL of at most 2048 characters, without credentials or fragment |
| `RAG_AUTH_OIDC_PLATFORM_PERMISSIONS_CLAIM` | `permissions` |
| `RAG_DEV_PLATFORM_ADMIN_EMAIL` | empty; development only |
| `RAG_AUTH_REQUEST_TTL` | `10m` |
| `RAG_AUTH_HANDOFF_TTL` | `1m` (maximum one minute) |
| `RAG_AUTH_DISCOVERY_TIMEOUT` | `10s` |
| `RAG_AUTH_PROVIDER_TIMEOUT` | `15s` |
| `RAG_AUTH_RATE_LIMIT_PER_CLIENT` | `30` per tenant, client, and minute |
| `RAG_AUTH_RATE_LIMIT_GLOBAL` | `6000` per tenant and minute |
| `RAG_API_AUDIENCE` | `rag`; one audience of 1 to 255 bytes, no whitespace or comma, that a retrieval API token must contain |
| `RAG_API_RATE_LIMIT_PER_MEMBER` | `60` retrieval API requests per member and window, in each process |
| `RAG_API_RATE_LIMIT_WINDOW` | `1m`; between `1s` and `1m` |
| `RAG_API_MAX_BODY_BYTES` | `64KiB`; between `1KiB` and `1MiB` |
| `RAG_TRUSTED_PROXIES` | empty (direct exposure, forwarding headers ignored) |
| `RAG_SOURCE_ALLOWED_NETWORKS` | empty (connectors reach public addresses only; loopback may be listed outside production) |
| `RAG_SOURCE_TEST_TIMEOUT` | `10s`; positive, at most `20s`, so a connection test fits the 30-second write timeout of the server |
| `RAG_SOURCE_DIAL_TIMEOUT` | `5s`; positive, at most `RAG_SOURCE_TEST_TIMEOUT` |
| `RAG_SOURCE_CREDENTIAL_KEY` | empty (credentials can be neither saved nor used); `id:base64` of 32 bytes |
| `RAG_SOURCE_CREDENTIAL_RETIRED_KEYS` | empty; comma-separated `id:base64` keys that only open credentials during a rotation |
| `RAG_SYNC_INTERVAL` | `1h`; 5 minutes to 24 hours between two runs of a source |
| `RAG_SYNC_CONCURRENCY` | `4`; 1 to 64 sources one worker runs at once |
| `RAG_SYNC_TENANT_CONCURRENCY` | `2`; 1 to `RAG_SYNC_CONCURRENCY` sources of one tenant all workers run at once |
| `RAG_SYNC_LEASE` | `5m`; 1 to 30 minutes, longer than `RAG_SOURCE_DIAL_TIMEOUT` |
| `RAG_SYNC_MAX_BACKOFF` | `6h`; 1 minute to 24 hours, the cap of the delay after a failed run |
| `RAG_SYNC_RUN_RETENTION` | `720h`; 1 hour to 10 years of run history |
| `RAG_EXTRACTION_MAX_BYTES` | `64MiB`; 1 MiB to 1 GiB read from one document, in memory |
| `RAG_EXTRACTION_MAX_EXPANDED` | `256MiB`; `RAG_EXTRACTION_MAX_BYTES` to 4 GiB a document may expand to |
| `RAG_EXTRACTION_TIMEOUT` | `10m`; 1 minute to 1 hour for one document |
| `RAG_EXTRACTION_CONCURRENCY` | `4`; 1 to 64 documents extracted at once by one worker |
| `RAG_OCR_MODELS` | empty (OCR unavailable); absolute path of the indecis-ocr models |
| `RAG_OCR_MAX_PAGES` | `500`; 1 to 5000 pages of one PDF |
| `RAG_OCR_MAX_PIXELS` | `40000000`; 1 to 200 million pixels of one image or rendered page |
| `RAG_OCR_CONCURRENCY` | `2`, or `RAG_EXTRACTION_CONCURRENCY` when lower; 1 to `RAG_EXTRACTION_CONCURRENCY` documents read by OCR at once |
| `RAG_EMBEDDING_URL` | empty (indexing off); base URL of indecis-serve, without userinfo, query or fragment, `https` except for a loopback host or in development |
| `RAG_EMBEDDING_API_KEY` | empty; the bearer key of indecis-serve, at most 1 KiB of visible ASCII, never logged; requires `RAG_EMBEDDING_URL` |
| `RAG_EMBEDDING_TIMEOUT` | `60s`; 1 second to 10 minutes for one request |
| `RAG_EMBEDDING_BATCH_SIZE` | `32`; 1 to 2048 texts in one request |
| `RAG_EMBEDDING_CONCURRENCY` | `2`; 1 to 64 requests one worker sends at once |
| `RAG_INDEX_PROFILE` | `bekko-a25m-384-v1`; a profile the binary defines and the migrations registered, not retired |
| `RAG_INDEXING_CONCURRENCY` | `2`, or `RAG_EXTRACTION_CONCURRENCY` when lower; 1 to `RAG_EXTRACTION_CONCURRENCY` tasks one worker runs at once |
| `RAG_INDEXING_TENANT_CONCURRENCY` | `1`; 1 to `RAG_INDEXING_CONCURRENCY` tasks of one tenant all workers run at once |
| `RAG_INDEXING_LEASE` | `5m`; 1 to 30 minutes, renewed every third of its length |
| `RAG_INDEXING_MAX_ATTEMPTS` | `5`; 1 to 20 attempts of a task whose failure can change |
| `RAG_INDEXING_MAX_BACKOFF` | `1h`; 1 minute to 24 hours, the cap of the delay after a failure or an embedding outage |
| `RAG_INDEXING_MAX_PASSAGES` | `10000`; 100 to 100,000 passages of one document |
| `RAG_PROVISIONING_HTTP_ADDRESS` | empty (listener disabled) |
| `RAG_SMTP_ADDRESS` | `localhost:1025` |
| `RAG_WORKER_MAX_ATTEMPTS` | `5` |
| `RAG_ACCESS_EMAIL_RETENTION` | `720h` |
| `RAG_ORPHAN_PRINCIPAL_RETENTION` | `720h` |

The `RAG_EXTRACTION_*` settings take effect with the processing of epic 5
(#36), which calls the extraction step. A worker needs up to
`RAG_EXTRACTION_CONCURRENCY` times the bytes and the expansion of one document
for it; see [transient processing](docs/implementation/04-extraction.md#transient-processing).

OCR reads the models of an indecis-ocr release, which RAG does not ship.
Download them from the public release, check them, and set `RAG_OCR_MODELS`:

```sh
mkdir -p /srv/indecis-ocr && cd /srv/indecis-ocr
for file in indecis-ocr-models-v0.1.0.tar.gz lm.bin SHA256SUMS; do
  curl -fsSLO "https://github.com/beewii/indecis-ocr/releases/download/v0.1.0/$file"
done
sha256sum -c SHA256SUMS && tar xzf indecis-ocr-models-v0.1.0.tar.gz
```

`indecis-ocr` is a public Go module, fetched through the Go module proxy and
checked against the checksum database like every other dependency.

The OCR tests that need the models run
when `RAG_TEST_OCR_MODELS` names their directory, with `pdftoppm` and
`pdfinfo` installed. The Checks job installs Poppler, downloads and checks the
models of the pinned release with `scripts/dev/ocr-models.sh`, caches them per
version and runs them. Without the variable, they are skipped.

Provider variables are listed in `.env.dist`. Empty complete credential sets
disable providers; partial sets fail startup. Production requires HTTPS for
the base URL and OIDC issuer, permits only generic OIDC, requires four distinct
PostgreSQL usernames, requires `sslmode=verify-full` on all database URLs, and
requires `RAG_SMTP_STARTTLS=true` when SMTP credentials are set.

## Provisioning API and mTLS

The common provisioning contract and independent harness now live in
[App Covenant](https://github.com/beewii/app-covenant), a public repository in
the Beewii organization. The local sibling directory is `../app-covenant`.
Its `0.1.0-draft.3` contract remains a draft; supported capabilities are verified
by the applicable conformance profile.

`make test-contract COVENANT_DIR=../app-covenant` builds that directory's harness
and starts a real managed instance with temporary mTLS certificates and a
separate Compose project using an ephemeral PostgreSQL port. It requires
Docker Compose, OpenSSL, curl, and setsid. Readiness is bounded; exit, error,
and interruption clean up the process, certificates, and Compose resources.
The technical integration test verifies the five tenancy writes, durable values,
unchanged timestamps on retries, conflicts, and tenant isolation. Separately,
it runs the `provisioning` profile scenarios S-01-S-13 with all certificate
variants and a second authorized URI for rate-limit checks. Every applicable
provisioning assertion
must pass and the harness must exit with code 0. Nonconformance, blocked
coverage, transport failures and invalid reports fail the target. The full
report is retained in `.tmp/contract-report.json`. Fixtures use disposable data
and are removed after the run.

Deferred assertions concern GET, ETag and event capabilities or observations
unavailable to the black-box runner. PostgreSQL tests additionally check rejected
writes without mutation, stable timestamps and owner protection across concurrent
provisioning and console writes. The `provisioning` profile verifies only the
runner's applicable assertions;
full contract behavior requires application tests. Application extensions do
not become part of the common contract through this integration.

The [CI workflow](.github/workflows/ci.yaml) runs four independent jobs in parallel:
`checks`, `integration`, `contract` and `image`, which builds and scans the production
image. One failure hides no other result. The jobs run on GitHub-hosted
`ubuntu-latest` runners: the repository is public, so a pull request from a fork
must never run on a self-hosted machine. The `contract` job checks out App Covenant at
immutable commit `c2296d73736f30b612cb2c3963cb50be16cda113` into `.tmp/app-covenant`
and runs `make test-contract COVENANT_DIR=.tmp/app-covenant`.
The JSON report is uploaded when available, including on test failure, and
retained for 30 days. Updating the contract requires an explicit revision change.
The pinned runner supports the `provisioning` profile. Publish App Covenant
changes before updating the SHA in this README and the workflow, then validate
the conformance check on pull requests and `main`. Verify local paired changes
with `make test-contract COVENANT_DIR=../app-covenant`.

App Covenant is checked out anonymously, without credentials, so pull requests
from forks run this check too.

The minimal manifest, request IDs and strict body validation are
implemented, as are per-URI rate limiting and concurrent last-owner protection.

The application provides the full discovery profile at
`GET /v1/manifest?profile=rag-v1`: build commit, registered resources,
event types and role/permission catalogues shared with authorization.
The default manifest stays compatible with the strict common draft. Product
adapters can register typed PUT/GET/list resources from the composition root;
migration `000014_resource_publication` lets their writes publish through the
existing transactional audit, feed and webhooks without importing tenancy into
the product core. The example resource exists only in tests. See
[Provisioning discovery and resource extensions](docs/provisioning-resources.md)
for the profile, registration contract, migration and rollback boundaries.
The application supports per-resource ownership, authenticated reads before
adoption,
`provision export --output <new-file>` and an explicit webhook detachment
command. Adoption preserves existing UUIDs and the database. Migration
`000015_leaf_resource_deletion` permits conditional deletion of domains and
organization memberships, preserving the last-owner guard and atomic facts.
See [Adopting and detaching an instance](docs/provisioning-adoption.md) for the
maintenance procedure, export format and remaining scope boundaries.

Resource lifecycle supports scheduled DELETE for tenants, organizations and
members, read-only `deleted` representations, an explicit version-bound export acknowledgement,
and atomic worker purge after retention. Migration `000016_resource_lifecycle`
requires a coordinated rollout. The worker uses narrow maintenance functions
without runtime table DELETE grants. Product cleanup runs in the same transaction;
failure preserves the scope for retry. See [Resource lifecycle](docs/resource-lifecycle.md)
for routes, defaults, product hooks, terminal events and backup limitations.
Migration `000017_teams` adds teams and team memberships under forced RLS; a
pending organization or member deletion freezes them, and purges remove them
with their parent. Its down migration refuses to run while teams exist.
Migration `000018_owner_account_resolution` lets a `NOBYPASSRLS` migration
owner read and relink accounts only without a tenant context, so the
owner-run principal resolution and orphan purge work under forced RLS.
Rolling it back requires a superuser or `BYPASSRLS` owner again.

The provisioning API implements unit GET, paginated resource lists, ETags,
the change feed, and conditional PUTs (`If-Match`).
`make test-contract` also exercises these application checks against PostgreSQL
and mTLS, including traversal of more than 1000 members, suspended resources,
isolation and representation/ETag consistency under concurrent writes. The
App Covenant runner checks the `provisioning` profile; deferred assertions do
not certify these capabilities. The application synchronization simulator
captures a cursor before enumeration, catches writes during pagination, replays
duplicate deliveries after interrupted reads, and rebuilds after retention
expiration. It compares the result with a complete settled enumeration, including
suspended resources. The change journal supplies transactional audit and
publication records for effective provisioning writes and local-console facts.
Webhooks provide subscriptions, signed delivery, managed maintenance and delivery
status. Application tests exercise a real managed worker and an HTTPS receiver;
the independent runner covers only the `provisioning` profile.

The change journal uses migration `000009_change_journal` and requires
PostgreSQL 18.
Each effective PUT appends one created/updated fact; identical normalized PUTs
append none. Resource, audit and publication commit or roll back together.
The audit records the authenticated URI SAN and selected request ID. The CLI
uses `urn:rag:cli:provision` with one generated ID per invocation; the
`urn:rag:` namespace cannot be authorized as a certificate identity.
`/admin/audit` displays both account and URI actors. Local console writes carry
the HTTP request ID and retain their per-fact semantics; a membership role and
status change emits two facts. Standalone bootstrap records all five created
resources, omitting the domain fact when no domain was supplied.

Restricted database triggers publish facts from `tenancy_events` and
`platform_events` into the global `change_publication` table. Its records
contain only resource keys, resulting ETags, event IDs/types, sequence, request
ID and timestamp. Internal `account.*` facts map to contract `member.*.v1`
types. Runtime roles cannot write publication directly; the provisioner and dedicated
webhook worker can read it. Historical audit rows are preserved but are not backfilled as
new changes or assigned reconstructed ETags.

A shared sequence and nonblocking horizon protect replay from transactions
that commit out of order. `refresh_change_horizon()` must run in a short,
separate read-committed transaction; subsequent feed reads must stay at or below
its result. An open writer keeps the previous horizon; commit or rollback lets
it advance. Sequence gaps are valid, and sequence order is not commit order.
The event reader releases the horizon lock before opening a read-only,
repeatable-read transaction for the floor, horizon and publication page. A
concurrent retention purge cannot produce a successful page with missing facts.

Stop old writers before applying migration 000009 and starting the new binary.
Its down migration destroys publication history and URI-attributed audit facts.
The managed webhook worker performs retention; standalone deployments schedule
owner maintenance. See
[change journal maintenance](docs/security-maintenance.md#change-journal-maintenance).
The App Covenant runner covers the `provisioning` profile; journal behavior is
covered by application PostgreSQL and mTLS integration tests.

The current API is described below.

Managed mode requires `RAG_PROVISIONING_HTTP_ADDRESS`; standalone mode
allows it for discovery and reads while locally owned resources reject writes.
Any explicit `control_plane` ownership also requires this listener. It
requires its database URL plus:

- `RAG_PROVISIONING_TLS_CERT_FILE`;
- `RAG_PROVISIONING_TLS_KEY_FILE`;
- `RAG_PROVISIONING_CLIENT_CA_FILE`;
- `RAG_PROVISIONING_ALLOWED_CLIENT_URI_SANS` (comma-separated allowlist).

The listener uses TLS 1.3 and `RequireAndVerifyClientCert`. A client certificate
must contain exactly one URI SAN and it must exactly match the allowlist.
Common Name and forwarded certificate headers are ignored.

Every authorized request on this listener, including discovery, health checks
and invalid requests, consumes the URI's budget before body decoding or service
calls. `RAG_PROVISIONING_RATE_LIMIT_PER_URI` defaults to 600 and must be
positive. `RAG_PROVISIONING_RATE_LIMIT_WINDOW` defaults to `1m` and must be
between `1s` and `1m`. Each URI has an independent fixed window starting with
its first request. Certificates sharing a URI share the same budget, regardless
of IP address or forwarded headers. Rejections return `429 rate_limited` and
`Retry-After` rounded up to positive seconds, without reading the body or
mutating state. The selected request ID is echoed and logged as usual.
Counters are in memory, local to each process/replica, and reset on restart;
they are not a fleet-wide quota. Clients should retry with jitter after the
supplied delay. The integration fixture uses 500 requests per 15 seconds for
each URI; its second URI exceeds that budget while the primary suite stays
below it. PostgreSQL checks verify that rejected PUTs preserve all five stored
representations and their timestamps.

The provisioning listener preserves a single incoming `X-Request-ID` containing
exactly 32 lowercase hexadecimal characters. Missing, multiple, uppercase or
malformed values are replaced with a random ID. The selected ID is echoed on
success and error responses and carried into service contexts and logs;
rejected header values are never logged.

`GET /v1/manifest` is available only on this provisioning listener,
behind the same certificate authorization and request middleware as the PUTs.
It returns exactly `name` (`rag`), `version` (the build's application version,
`dev` for local builds, `unknown` if unavailable), and `contract_version`
(`0.1.0-draft.3`), with `Cache-Control: no-store`. It has no database reads or
writes. The contract version identifies the target wire draft and permits the
harness to run; the manifest alone does not certify conformance.

| Method and route | Complete JSON representation |
|---|---|
| `PUT /v1/tenants/{tenantID}` | `slug`, `name`, `status` |
| `PUT /v1/tenants/{tenantID}/domains/{hostname}` | `status` |
| `PUT /v1/tenants/{tenantID}/organizations/{organizationID}` | `slug`, `name`, `status` |
| `PUT /v1/tenants/{tenantID}/members/{memberID}` | `email`, optional `display_name`, optional `locale`, `tenant_role`, `status` |
| `PUT /v1/tenants/{tenantID}/organizations/{organizationID}/members/{memberID}` | `role`, `status` |
| `PUT /v1/tenants/{tenantID}/organizations/{organizationID}/teams/{teamID}` | `slug`, `name`, `status` |
| `PUT /v1/tenants/{tenantID}/organizations/{organizationID}/teams/{teamID}/members/{memberID}` | `status` |

Team slugs are unique within an organization and team UUIDs never move to
another organization or tenant (`409 conflict`). A team membership whose team
or organization membership is missing returns `404 parent_not_found`. As a
RAG extension, `DELETE` removes a team membership, or a team without
memberships (`409 conflict` otherwise); both are idempotent when absent and
publish `team_membership.deleted.v1` or `team.deleted.v1`.

Each PUT path also supports GET, returning the same normalized representation
without IDs or timestamps in the body. Successful unit GET and PUT return
`ETag: W/"u-<unix-microseconds>"` from the same stored row as the representation.
No-op writes, sign-ins and identity attachment preserve the validator. The
microsecond timestamp collision limitation from the contract still applies.

Every PUT accepts optional `If-Match: *` or a comma-separated list of entity
tags. Without it, the write remains unconditional. A matching existing resource
is updated normally; a matching no-op returns 200 without a new audit fact.
A missing resource or stale validator returns `412 precondition_failed`, even
for an otherwise identical body. Malformed header syntax returns
`400 invalid_precondition`. A syntactically valid unknown tag simply does not
match. As specified by this contract, weak and strong forms compare by their
opaque value (`W/"u-42"` matches `"u-42"`); this intentionally differs from
standard HTTP strong comparison for If-Match. The condition is checked under
the write transaction's row/scope locks before last-owner enforcement, so a
failed condition changes neither the resource nor its journal. Treat validators
as opaque values, never as an ordering or a client-side timestamp.

Collection GET paths are:

- `/v1/tenants`;
- `/v1/tenants/{tenantID}/domains`;
- `/v1/tenants/{tenantID}/organizations`;
- `/v1/tenants/{tenantID}/members`;
- `/v1/tenants/{tenantID}/organizations/{organizationID}/members`.

Pass `limit` (1-1000, default 100) and then repeat that effective limit with
`cursor` from the previous page. Each page is
`{"items":[{"key":{...},"representation":{...},"etag":"..."}],"next_cursor":null}`;
a non-null `next_cursor` indicates continuation. Keys sort ascending by UUID or
bytewise hostname, independent of names, emails and statuses. Lists include
suspended resources. A missing unit returns `404 not_found`; a missing list
parent returns `404 parent_not_found`; an empty collection has `items: []`
and `next_cursor: null`.
Unsupported or repeated query parameters are rejected.

```sh
curl --cacert ca.pem --cert client.pem --key client.key \
  'https://localhost:8443/v1/tenants?limit=100'
```

List cursors are signed and bound to the database instance, collection, parent
scope and page size. They expire 24 hours after the first page; continuation
does not extend that lifetime. A malformed, modified or wrong-scope token
returns `400 invalid_cursor`; an expired recognized token returns
`410 cursor_expired`. Start a fresh traversal after expiration. Pages are not
one snapshot; use the change feed to reconcile writes during traversal.

Migration `000008_provisioning_reads` preserves account timestamps during
identity attachment and initializes a cursor key accessible only to the
provisioning role and migration owner. Apply migrations before running the new
binary. Replicas sharing the database can resume each other's cursors across
restarts. A rollback removes the key and invalidates existing cursors; a cloned
independent instance must receive a different key. Cursor keys and response
bodies must stay out of logs. GET responses use `Cache-Control: no-store`.

`GET /v1/events/cursor` accepts no query parameters and returns
`{"cursor":"..."}` at the safe publication horizon. Capture it before reading
any resource collection. `GET /v1/events?cursor=...&limit=100` requires that
cursor; `limit` defaults to 100 and accepts 1-1000. The response is
`{"items":[...],"next_cursor":"...","has_more":false}`. Follow `next_cursor`
until `has_more` is false, then retain it for the next poll. Empty pages still
return a usable cursor, including advancement through settled sequence gaps.
The feed has the same mTLS, URI rate limit, request ID and no-store protections
as resource reads. Unknown or repeated parameters are rejected.

Each item is a CloudEvents 1.0 envelope with `id`, `source`, `type`, `time`,
`datacontenttype: application/json`, `sequence` (a decimal JSON string),
`requestid`, and `data`. Data contains exactly `resource_type`, `key`, and
`etag`; it excludes actor identity and resource representations. Deduplicate
deliveries by `(source, id)`, not by resource key: multiple facts about the same
resource remain distinct. GET the resource's current representation when
processing a fact; replaying an old event must not overwrite newer state.

Migration `000010_change_feed_identity` persists the CloudEvents source as a
UUID URN, independent of hostnames and identical on replicas sharing the
database. Event cursors are signed with the persistent cursor key and bound to
this feed identity. They are distinct from list cursors and independent of page
size. They have no renewable wall-clock deadline: the durable retention floor
determines expiration. Malformed, modified or wrong-instance cursors return
`400 invalid_cursor`; a recognized position below that floor returns
`410 cursor_expired`, even after the publication table becomes empty.

Full reconstruction belongs to the consumer:

1. Capture `C0`, then start a new local generation and enumerate all tenants,
   domains, organizations, members, organization memberships, teams and team
   memberships, including suspended resources. Follow every collection cursor.
2. Replay events from `C0`, upserting current GET representations. For a newly
   discovered tenant, organization or team, also enumerate its child collections.
   Acknowledge a page only after all its reads and local writes succeed; retries
   may redeliver facts and must be idempotent.
3. Once caught up, publish the new local generation and continue polling from
   its durable checkpoint, including after downtime without a webhook notice.
4. On 410 from either a list or event traversal, abandon the whole in-progress
   generation and its deduplication state. Capture a fresh `C0` and restart all
   collections; retaining an old partial generation can retain stale resources.

No snapshot endpoint or server-side console cache is needed. Existing resources
without publication history are recovered by enumeration. Configure publication
retention longer than the required offline recovery and reconstruction windows.
Apply migration 000010 before starting the new binary, and stop older writers
before enabling conditional clients: old binaries ignore `If-Match`. Rolling
back 000010 preserves journal rows but reapplying it changes the feed identity
and invalidates old event cursors. An independent database clone must receive
both a new feed UUID and a new cursor signing key before accepting traffic;
replicas and ordinary restarts retain both.

Statuses are `active` or `suspended`. `tenant_role` is `owner` or `member`, and
a membership `role` is `owner`, `admin`, or `member`. Both are required: an
identical `PUT` converges every mutable field, so an omitted role would demote
an owner. JSON must use `application/json`, contain
one value, use no unknown fields, and stay below 1 MiB. An omitted or empty
`display_name` clears it and is omitted from the returned representation;
explicit `display_name: null` returns `400 invalid_representation` without a
write. `locale` follows the same omission and null rules; it is trimmed, then
must be empty or a canonical tag (2-3 lowercase letters, optional title-case
script, optional uppercase or 3-digit region, at most 12 bytes), otherwise
`400 invalid_representation`. Its case is never rewritten, and a valid tag the
interface does not offer is stored and returned unchanged. It takes part in
the identical PUT comparison, so repeating the same locale keeps the ETag and
publishes nothing. A `0.1.0-draft.2` writer that never sends `locale` keeps
working, but each of its PUTs clears a stored locale, as omission requires.
Incorrect JSON field types return `400 invalid_json`. Create, update, and
no-op requests all return `200 OK` with the normalized representation. Stable
error envelopes use 400, 404, 409, 410, 412, 415, or 500 without database details.

Demoting or suspending the last active tenant or organization owner returns
`409 last_owner`, without changing any fields, timestamps or audit events.
Bootstrap before the first owner remains valid, as do owner-preserving no-ops
and suspension of the tenant or organization itself. Tenant counts use active
owner accounts; organization counts use active owner memberships, independently
of account or ancestor status. An inactive owner or an owner of another scope
cannot satisfy the guard.

Provisioning and console mutations share transaction-scoped PostgreSQL advisory
locks keyed by tenant or organization. Counts and writes run in the same
read-committed transaction after acquiring the lock, so concurrent removals of
different owners cannot both succeed, even across replicas. The change needs
no schema migration. During rollout, suspend owner-changing writes until all
replicas run this version; older binaries do not participate in these locks.

The provisioning listener uses no CORS, browser sessions or HTMX. GET/list reads
and all lifecycle routes share its authentication and middleware.
Member PUTs support explicit provider identities or verified-email pre-provisioning and never enqueue
application email; the managed control plane owns onboarding communication.

Without an explicit identity, changing a member's normalized email detaches its
principal atomically with the update and audit event. Existing sessions and
pending sign-in handoffs lose access to that account; other tenant accounts
remain usable. The member keeps its ID, roles and memberships. The replacement
must sign in with a verified matching email before access is restored. Identical
normalized retries preserve the link and ETag. See
[Authentication](docs/authentication.md) for session and owner semantics.
This requires no migration. Pause email-changing provisioning writes until all
replicas run the fix. It prevents new stale bindings but cannot infer historical
reassignments: review previously changed accounts separately.

Member provisioning supports the optional field
`"identity":{"issuer":"https://issuer.example/","subject":"subject"}`.
The mTLS control plane asserts this exact provider identity; contact email is
not used to merge people. PUT, GET and lists return the declaration. Retain it
on replacement PUTs: omission removes the declaration and detaches the account;
explicit null is rejected. Retaining identity while changing contact email
preserves the link. Changes participate in ETags and the identifier-only feed.
Conflicts return `409 identity_conflict` for another principal already linked
to the account, or `409 principal_conflict` for a second account in one tenant.
No account or identity state is committed on failure.

Apply migration `000012_provisioned_identities` with provisioning and sign-ins
paused, then replace all replicas before resuming. It rejects duplicate legacy
principal bindings within a tenant. Rollback requires resolving principals
without verified emails, then discards declared identity metadata. See
[Authentication](docs/authentication.md#explicit-provisioned-identities) for
trust, validation, email fallback, conflicts and rollback semantics. This is an
application extension of the current contract draft; the independent harness
covers only the `provisioning` profile.

Authentication implements OIDC back-channel logout on
`POST /oidc/backchannel-logout` at the base origin, with principal-wide session
and handoff revocation, strict signed-token validation, durable replay guards
and worker purge. Migration `000013_backchannel_logout` is required. Deploy all
replicas before activating provider delivery; see
[authentication](docs/authentication.md#oidc-back-channel-logout) for registration,
the five-minute token profile, concurrency guarantees and rollback. The legacy
tenant-identity fallback is removed from production authentication.

## Privacy lifecycle

A global principal intentionally correlates one identity across tenants. The
outbox identifiers are transient personal data. The required purpose,
transparency, rights-search, purge, and retention decisions are documented in
[the security and GDPR checklist](docs/security-privacy-checklist.md), with
current EDPB and CNIL sources. Validate the 30-day operational defaults against
the deployed product's actual legal and backup requirements before production.

Certificates load at startup. Rotate a server certificate with a rolling
restart. Rotate a client CA by deploying an old+new bundle, rotating clients,
then deploying the new-only bundle. One replica may briefly lose provisioning
availability; retrying idempotent PUTs is safe.

## Upgrade and rollback boundary

`RAG_SOURCE_URL` is required outside development since the move to
AGPL-3.0-only. Every command that loads the configuration (`serve`, `worker`,
`migrate` and the others) fails validation without it. Set it to the public
https location of the source code of the deployed build, including your own
changes: every page links to it, as AGPLv3 section 13 requires. This change
ships in the same release as the plugin SDK (`pkg/pluginsdk`), which
`LICENSE-EXCEPTION` names. Before the release, check anonymously that the link
on the sign-in page serves the source of the released revision.

Migration `000006` is not compatible with old binaries. Stop replicas, back up
the database, apply it with the owner URL, deploy the new server and worker,
then verify every callback and hostname. The migration preserves accounts and
consolidates existing identity links; it explicitly aborts if one provider
subject maps to contradictory normalized emails. All old sessions and pending
browser flows are invalidated.

Migration `000007` is a forward-compatible repair required after `000006`. It
restores database-generated IDs for newly linked provider identities and grants
the application worker permission to delete expired outbox rows. Apply it
before accepting new sign-ins or running the standalone worker.

The standalone Home bootstrap is an application-only change and applies only
to tenants created after deployment. It requires no migration and does not
backfill existing tenants. During a multi-replica rollout, briefly suspend
standalone tenant creation until every replica runs the new binary, so an older
replica cannot create a tenant without `Home`.

Rolling back 000006 discards new sessions, platform audit, and outbox history
and expands global identity links back onto tenant accounts. Treat rollback as
a maintenance operation and prefer a forward fix after production writes.

See [Product vision](docs/product-vision.md),
[Security maintenance](docs/security-maintenance.md), the
[security and GDPR checklist](docs/security-privacy-checklist.md), and
[Add a vertical slice](docs/adding-a-vertical-slice.md) before adding product
behavior.


## Managed webhooks

Webhook management exposes `PUT` and
`GET /v1/webhook-subscriptions/{subscriptionID}`, plus
`GET /v1/webhook-subscriptions`. These routes share the provisioning listener's
mTLS authorization, URI budget and request logging. IDs are canonical UUIDs.
List pagination has the same 100/1000 limits, fixed 24-hour cursor lifetime,
immutable UUID ordering and key/representation/etag envelope as other lists.
These subscription endpoints are an application extension: App Covenant's
current draft specifies the delivery wire protocol, not subscription CRUD.

A full PUT body contains `url`, `status` (`active` or `suspended`) and `secrets`.
The URL must use HTTPS, have no credentials or fragment, and fit in 2048 bytes.
Supply one or two distinct secrets, each `whsec_` followed by canonical padded
base64 encoding of 32 cryptographically random bytes. Generate them outside the
application and provision over mTLS. Secrets are never returned: GET, PUT and
list representations contain only `url` and `status`. Do not copy a GET body
back to PUT without restoring the secrets from the console's secret store.
`If-Match` has the same optional semantics as other PUTs. Rotating or reordering
secrets preserves the public ETag; changing URL or status updates it. Secret-only
updates therefore require coordination by the authorized control plane and are
not protected against another secret-only update by the public ETag.

New subscriptions begin at the current safe publication horizon. They receive
future published facts, not a historical backfill. The console still captures
its own feed cursor before reconstruction and polls independently of webhooks.
Suspension pauses claims and preserves the checkpoint. Resuming catches up from
retained publication. The subscription applies to all seven resource families;
there are no filters or subscription deletion endpoint.

Run `rag worker` as a separate process. In every mode it processes access
emails using `RAG_DATABASE_URL`, including mail queued before adoption, and
synchronizes sources with the same connection, as `rag_app`. Synchronization
reads the source configuration `serve` uses: the credential keys, including
retired ones during a rotation, the allowed networks and the dial timeout.
When `webhook_subscription` is owned by `control_plane`, it also runs webhook
delivery using `RAG_WEBHOOK_DATABASE_URL`. Locally owned webhooks require an
empty subscription store; detach explicitly before restarting that worker.
The webhook loop copies one immutable CloudEvent
at a time per subscription from the safe publication prefix into
`webhook_deliveries`, advancing its enqueue checkpoint in the same transaction.
There is at most one pending/processing row per subscription, so a disconnected
receiver cannot create an unbounded pending queue. Delivery rows survive pruning
of the publication source. Terminal rows are retained for diagnostics.

Workers claim with `SKIP LOCKED` and an expiring, uniquely identified lease.
Network calls run after commit. Only the current lease and configuration
revision can acknowledge a row; an old worker cannot acknowledge a newer
attempt. Configuration changes take effect on the next claim. An HTTP request
already in flight can still reach the former destination or use the former
keys, so allow an overlap window during rotation.

Delivery uses HTTPS POST and `application/cloudevents+json`, with the event UUID
as `webhook-id`. Following
[Standard Webhooks 1.0.0](https://github.com/standard-webhooks/standard-webhooks/blob/main/spec/standard-webhooks.md),
HMAC-SHA256 signs the exact `id.timestamp.body` bytes. Retries preserve the body
and ID while refreshing the Unix-second attempt timestamp and signature. During
rotation supply both old and new keys, accept either signature at the receiver,
then PUT only the new key after cutover. Receivers verify before decoding, reject
attempt timestamps outside the contract's +/-300-second window, and deduplicate
by `(source, id)`. A 2xx must acknowledge durable acceptance.

The client verifies TLS using system roots, optionally extended by the PEM file
`RAG_WEBHOOK_CA_FILE`. It never follows redirects or ambient HTTP proxies;
responses are bounded to 64 KiB and headers to 16 KiB. Allow outbound HTTPS to the
trusted console in deployment network policy. Authorized mTLS operators control
the destination; do not expose subscription management to tenant users.

Transport failures, 408, 429 and 5xx retry with exponential delay from 5 seconds,
capped at 15 minutes plus 0-25% jitter. Other non-2xx responses fail permanently.
Retry-After does not override this bounded schedule. Default limits are:

| Setting (all prefixed `RAG_`) | Default | Validation |
| --- | --- | --- |
| `WEBHOOK_POLL_INTERVAL` | `1s` | positive, at most 1 minute |
| `WEBHOOK_TIMEOUT` | `10s` | positive, at most 1 minute |
| `WEBHOOK_LEASE` | `30s` | greater than timeout, at most 10 minutes |
| `WEBHOOK_MAX_ATTEMPTS` | `24` | 1-100 |
| `WEBHOOK_DELIVERY_LIFETIME` | `24h` | greater than lease |
| `WEBHOOK_DELIVERY_RETENTION` | `168h` | positive |
| `CHANGE_AUDIT_RETENTION` | `2160h` | positive |
| `CHANGE_PUBLICATION_RETENTION` | `168h` | positive |

Attempt and lifetime limits also cover abandoned leases. Cancellation stops
claims and interrupts HTTP; interrupted work becomes available after its lease.
A receiver offline for an hour remains within the default retry schedule. Its
correct recovery still depends on polling the feed, or rebuilding on 410.

`GET /v1/webhook-subscriptions/{subscriptionID}/delivery-status` exposes pending
and failed counts, unqueued retained event count, oldest pending and unqueued
fact times, last successful delivery time, enqueue sequence (a string), and
`history_lost_at`. It accepts no query parameters. The enqueue sequence is not
the console's replay checkpoint. If retention overtakes an idle subscription,
the worker records `history_lost_at` before advancing to the retained floor;
that sticky marker calls for consumer reconstruction. Monitor it, nonzero failed
counts and increasing oldest-event age. Status reads contain no signing secrets
or event bodies. Counts of terminal failures decrease when retention purges them.

Each attempt logs subscription/event IDs, attempt, fixed result code, duration,
queue age and event age. Aggregate successful `event_age_ms` values for a p95
latency measure; polling interval alone is not an end-to-end SLA under backlog,
retries or slow receivers. The status endpoint exposes lag even when no delivery
succeeds. No metrics dependency or generic job engine is introduced.

Apply migration `000011_webhooks` before deploying this server and worker.
In production, run migrations separately, set `RAG_DATABASE_AUTO_MIGRATE=false`
and keep owner credentials out of runtime processes.
Its rollback destroys subscriptions, secrets, queue rows and checkpoints;
stop workers first. It preserves the event feed and resource data. The managed
worker performs audit/publication, orphan-principal and terminal-delivery
maintenance at startup and hourly. Review retention values for the deployment
before first startup, and protect database backups containing signing secrets.

## License

The RAG core is distributed under the [AGPL-3.0-only](LICENSE.md) license,
with the additional permission granted by [LICENSE-EXCEPTION](LICENSE-EXCEPTION):
a plugin may be distributed under any license when it

1. runs as its own executable, outside RAG;
2. communicates with it only through the plugin SDK gRPC services and, for a
   plugin that serves a user interface, the HTTP requests the host forwards
   under the SDK contract;
3. incorporates no source code of the core other than the SDK.

The permission does not cover changes to the core, dynamic loading, direct
database access, undocumented internal interfaces, or forks; see the LIMITS
section of the exception.

- The plugin SDK (`pkg/pluginsdk`) is distributed under the Apache License 2.0.
- Bundled plugins under `plugins/` are part of the core and are AGPL-3.0-only.
- Section 13 of the AGPLv3 requires offering the corresponding source code to
  every user who interacts with RAG over a network: `RAG_SOURCE_URL` is that
  offer, linked from every page.
- The container image carries `LICENSE.md`, `LICENSE-EXCEPTION` and the SDK
  license (`pkg/pluginsdk/LICENSE`) in `/usr/share/doc/rag/`.
- Revisions committed before this change remain available under the MIT
  license they were committed with.
