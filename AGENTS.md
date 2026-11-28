# Repository guidance

## Project and source routing

RAG is the document knowledge service of the BeeWii ecosystem, built on a server-first foundation: Console provisions it, Chat queries it for retrieval-augmented generation, and indecis-serve computes its embeddings. It uses Go 1.27.3, PostgreSQL, Cobra, templ, HTMX, and Tailwind CSS.

- Read `docs/product-vision.md` before adding product behavior; it defines the goal, the product invariants, and the MVP boundaries.
- Read `README.md` for setup, commands, structure, and runtime behavior.
- Before changing a package, read its `doc.go`; package documentation is normative.
- Use `docs/adding-a-vertical-slice.md` for product slices, `docs/authentication.md` before touching authentication or an identity provider, `docs/security-privacy-checklist.md` before introducing personal data, and `docs/background-jobs.md` before adding deferred work. `docs/recipes.md` records other extension decisions.

## Product invariants

- Never persist source files durably; stream and process them transiently, in memory: no temporary file, and never persist extracted text, which goes in memory from extraction to indexing (`docs/implementation/04-extraction.md`). A temporary file would be a new, explicit decision. The index keeps the text of indexed passages (`docs/implementation/01-indexing-foundation.md`); a search snippet is cut from it at query time, for readable passages only, and is never persisted, cached, or logged (`docs/implementation/07-search.md`). Never accept a file upload as a source.
- Store only metadata and derived indexes; the external source stays the reference.
- Never generate answers: RAG returns documents and passages, and Chat performs retrieval-augmented generation. Serve retrieval only within the access of the member who carries the request's token.
- Collections are the unit of access, distinct from sources and indexes, and never amoxtli collections, which stay the organization boundary. Every search, retrieval, and API or MCP response enforces tenant isolation and collection grants through the one effective access service, read on every request, and the index filters by it before ranking and the limit; an empty readable set never becomes an unfiltered search (`docs/implementation/06-collections-and-access.md`).
- Scope metadata, tasks, indexes, and results by tenant and organization, including tables owned by third-party libraries; existing RLS does not cover new tables. Index storage is one PostgreSQL schema per tenant, and per indexing profile from #35, without RLS: the index adapter enforces the organization scope on every write and every search.
- Keep connector, embedding, and search contracts in the consuming core context; never mix vectors from different model profiles. An indexing profile never changes in place: a change is a new version, indexed in its own schema beside the old one (`docs/implementation/05-indexing.md`).
- Make synchronization and indexing resumable, idempotent, and observable; an unreachable source never deletes its catalog, and a document leaves it only after two complete discoveries omit it (`docs/implementation/03-synchronization-and-catalog.md`).
- Store source credentials only encrypted, under a key held outside the database, and keep them out of logs, responses, and audit facts (`docs/implementation/02-sources-and-connectors.md`). Keep access tokens out of storage, logs, and responses; verify tokens received from Chat without persisting them.

## Change rules

- Read a file before modifying it; never edit blind. Do not add documentation comments to code that is outside the task.
- Make the simplest cohesive change that satisfies the task. Do not create single-use abstractions or speculative error handling for impossible cases. Do not add placeholder users, tenants, roles, generic repositories, job abstractions, or production dependencies not justified by the task.
- Keep core packages dependent on the standard library and packages from the same bounded context only. Move code to an adapter instead of weakening this boundary to make a change compile.
- Keep CLI dependencies injected through `cli.Options`; do not introduce hidden globals.
- Treat the member `locale` as the only member field the application writes itself while the control plane owns `member` (App Covenant `0.1.0-draft.3`): `POST /locale` writes only that column, its audit fact, and one `member.updated.v1` with an application request ID in one transaction, and a repeated value is a no-op. Keep every other member field refused locally, and resolve the interface language from the account locale, then the cookie, `Accept-Language`, and `RAG_DEFAULT_LOCALE`.
- Read configuration only from `RAG_*` variables. Give each field a default and an explicit validation rule.
- Change the database only through numbered up/down migration pairs embedded from `internal/adapter/driven/persistence/migrations`. The single exception is the tables amoxtli creates at first use inside a tenant index schema, owned by the application role; treat an amoxtli upgrade as a schema change.
- Keep the web interface server-rendered. The retrieval API and the MCP server are separate driving adapters that reuse the same core services and authorization checks, and authenticate the member with the delegated access token whose audience contains `RAG_API_AUDIENCE` (default `rag`), refusing any other; the MVP issues no local API key (`docs/implementation/08-exposure.md`). Keep every existing middleware protection active for every route.
- Write idiomatic Go: define narrow interfaces at the consumer, propagate `context.Context`, wrap errors with `%w`, add focused tests, and comment only non-obvious logic.
- Keep code, comments, documentation, logs, and validation messages in English. Use plain ASCII punctuation.
- Never write UI copy in templates or handlers: add a key to `internal/i18n/locales/en.json`, translate it in every other catalog, and render it with `t(ctx, key)`. Translated catalogs may use the accented letters their language requires.
- After a structural change, update `README.md` and the affected package `doc.go` files in the same change.
- Preserve unrelated user changes. After generators or formatters run, inspect the diff and revert none of the user's work.

## Generated files

Do not manually edit templ-generated `*_templ.go` files, the plugin SDK `pkg/pluginsdk/pluginv1/*.pb.go` files (`make proto`), built plugins in `bin/plugins` (`make plugins`), compiled `assets/css/output.css`, vendored `assets/vendor/htmx.min.js`, or vendored `assets/css/templui/`. Edit the source and regenerate with repository commands.

## Plugin SDK

`pkg/pluginsdk` is a nested Go module under Apache-2.0 and the only public surface of a plugin. It imports no package of the root module. Every hand-written `.go` and `.proto` file in it starts with `// SPDX-License-Identifier: Apache-2.0`; no file outside it carries an SPDX header. Keep product identity out of `plugin.proto` (no file option such as `go_package`): `buf.gen.yaml` maps the import path. `make architecture` enforces these rules.

Bundled plugins live in `plugins/<name>/` as AGPL `package main` programs of the root module and may import `internal/`. `internal/adapter/driven/pluginhost` runs them from `serve` only: never pass the host environment to a plugin, and never give a plugin direct database access; it reaches its settings through the Host service only. See `docs/plugins.md`.

- A plugin's UI copy lives in the host catalogs under `plugin.<name>.*`, translated in every catalog, and each bundled plugin defines `plugin.<name>.title` and `plugin.<name>.description`. The only UI text not taken from a catalog is the console fallback to the display name and description a plugin without those keys describes itself with.
- Plugin pages answer a full document, or the fragment of an `HX-Request`, with the host assets and no inline script or style: the host Content Security Policy applies unchanged.
- The plugin proxy never forwards the client's `Cookie` or `Authorization`, never relays a plugin's `Set-Cookie` or security headers, and keeps redirects under `/plugins/<name>/`.

## shadcn-templ components

- Prefer a shadcn-templ primitive from `github.com/axadrn/shadcn-templ/v2/components/...` before creating an equivalent application component.
- shadcn-templ v2 tracks the latest stable release. The module moved from `github.com/templui/templui/v2` to `github.com/axadrn/shadcn-templ/v2` at `v2.0.0-beta.2`; never import the legacy path. Upgrade with `go get github.com/axadrn/shadcn-templ/v2@latest`. Its generated code is tied to a templ version, so bump `github.com/a-h/templ` in the same change: Dependabot groups both modules in one pull request, and CI warns through `make shadcn-templ-latest` when `go.mod` is behind.
- Keep theme changes in the Tailwind sources (`assets/css/globals.css` and the Apps BeeWii v2 theme `assets/css/beewii.css` it imports). The `<body>` carries the active style class (`style-nova`).
- Primitives render `cn-*` classes, not plain utilities: `make assets` runs `scripts/vendor-templui-assets.sh` to copy the module stylesheets and component templates into `assets/css/templui/` (build-time only), which `globals.css` imports and scans. Re-run it after a module bump.
- The module does not ship its component JS bundle: the same script builds it with `go tool shadcn-templ bundle` into `assets/js/` under the name `bundleSrc` renders, and the binary embeds and serves it from `/assets/js/`. Render `@components.Scripts()` exactly once, from the shared layout.
- Put application-owned components in a dedicated subpackage of the driving adapter and compose shadcn-templ primitives rather than copying them.
- The content security policy refuses inline style attributes: a value a primitive sets in a `style` attribute belongs in the theme, as the sidebar widths do.

## Development and verification

- Run `make setup` once to install pinned Go and Node dependencies. Use `make dev` for the local stack: it starts PostgreSQL and Mailpit, applies pending migrations on server startup, regenerates templ output, builds and watches Tailwind CSS, and rebuilds/restarts the server on Go or CSS changes.
- During development, run focused tests such as `go test ./internal/adapter/driving/http -run TestName`.
- Add tests for changed behavior, including error paths and boundaries. For web behavior, cover the full HTML document and HTMX fragment where applicable.
- Run `make verify` before completion.
- Also run `make docker-build` for Docker, dependency, asset-pipeline, or release changes. If Docker is unavailable, report that explicitly.

Keep detailed formatting policy in the repository tooling and CI rather than duplicating it here.

## Review checklist

Review changes for bypassed HTTP protections, drift from the `RAG_*` prefix, unsafe or incomplete migrations, manual generated-file edits, unjustified dependencies, product scaffolding beyond the current slice, and any breach of the product invariants. For plugins, also review that no credential, host environment or database access reaches a plugin, that plugin pages stay behind `manage_plugins`, and that the SDK boundary holds. Confirm tests cover the behavior and relevant failure boundaries.
