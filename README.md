# RAG

RAG is the document knowledge service of the BeeWii ecosystem.
Organizations connect external document sources, keep a document catalog in
sync, index content, and group documents into collections that carry access.
People find documents with a catalog and keyword search. Chat performs
retrieval-augmented generation: when a prompt is linked to a collection, it
asks RAG, through its retrieval API and with the member's delegated token,
for the passages that member may read. RAG never generates an answer.
Embeddings come from indecis-serve, and Console provisions tenants, members,
and teams. Source files stay where they are: RAG keeps only metadata and
derived indexes. See [Product vision](docs/concepts/product-vision.md).

## Features

- S3-compatible and SMB sources, with credentials sealed under an operator
  key and connectors restricted to the networks the operator allows.
- A document catalog kept in sync by periodic discovery, which never deletes
  a document from an unreachable source.
- Transient extraction of text, Markdown, CSV, DOCX, ODT, PDF and images,
  with OCR, in memory and without temporary files.
- Indexing through versioned profiles, with embeddings from indecis-serve and
  reindexing beside the served profile.
- Collections granted to members and teams, enforced by one effective access
  service before any ranking.
- Catalog and keyword search with snippets, and hybrid retrieval through a
  REST API authenticated by the member's delegated access token.
- Tenants, organizations, flat teams and members, isolated by PostgreSQL
  row-level security, with an append-only audit trail.
- Sign-in through OAuth and OpenID Connect providers, with hostname-bound
  sessions and OIDC back-channel logout.
- An App Covenant provisioning API over mTLS, with a change feed and signed
  webhooks, for a managed control plane.
- Scheduled deletion with retention and export receipts before any purge.
- Out-of-process plugins built on an Apache-2.0 SDK.
- Server-rendered interface in English, French and Spanish.

## Quick start

With Go 1.27, Node.js 24, Docker with Compose, Bash and Make:

```sh
make setup
make dev
```

`make dev` starts PostgreSQL, Mailpit, development S3 and SMB servers with
sample documents and indecis-serve, applies migrations and serves the
application on <http://localhost:8080>, with mail on <http://localhost:8025>.
Set `RAG_DEV_PLATFORM_ADMIN_EMAIL` in `.env` to the verified email of a local
identity provider, sign in, then create the first tenant. See
[Getting started](docs/development/getting-started.md).

## Documentation

| Section | For |
|---|---|
| [Concepts](docs/README.md#concepts) | product vision, architecture, host routing and localization |
| [Operations](docs/README.md#operations) | deployment, configuration, upgrades and maintenance |
| [Reference](docs/README.md#reference) | command line, retrieval API, provisioning API, webhooks and authentication |
| [Development](docs/README.md#development) | local stack, tests, releases and extension guides |

The [documentation index](docs/README.md) lists every page. To contribute,
read [CONTRIBUTING.md](CONTRIBUTING.md); to report a vulnerability, see
[SECURITY.md](SECURITY.md).

## Built with

Go, PostgreSQL 17 or later with pgvector, Cobra, templ, HTMX, Tailwind CSS,
[shadcn-templ](https://github.com/axadrn/shadcn-templ), amoxtli, indecis-serve
and indecis-ocr.

## License

The RAG core is distributed under the [AGPL-3.0-only](LICENSE.md) license,
with the additional permission granted by [LICENSE-EXCEPTION](LICENSE-EXCEPTION):
a plugin may be distributed under any license when it

1. runs as its own executable, outside RAG;
2. communicates with it only through the plugin SDK gRPC services and, for a
   plugin that serves a user interface, the HTTP requests the host forwards
   under the SDK contract;
3. reaches the database, if at all, only under its own role
   `rag_plugin_<name>`, to manage its own schema `plugin_<name>` and to read
   the published `plugin_api_*` views;
4. incorporates no source code of the core other than the SDK.

The permission does not cover changes to the core, dynamic loading, any other
database access (a core table, a tenant index schema, another plugin's schema
or another role), undocumented internal interfaces, or forks; see the LIMITS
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
