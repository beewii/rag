# Getting started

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

## Development sources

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

## Authentication providers

For GitHub development, register exactly
`http://localhost:8080/oauth/github/callback`. Google uses
`/oidc/google/callback`; generic OIDC uses `/oidc/callback`. Direct GitHub and
Google providers are rejected in production. See
[Authentication](../reference/authentication.md).

## Embeddings and OCR

The indexing worker embeds through the indecis-serve of the stack, at
`http://127.0.0.1:8089` with the development key `rag-dev-embedding-key`, as
`.env.dist` sets `RAG_EMBEDDING_URL` and `RAG_EMBEDDING_API_KEY`; without
them indexing is off and the Indexing screen only shows queued work. Its
image is built at the first `make dev` from indecis `v0.10.0` and the
`bekko-embedding-v1-a25m` model at a pinned Hugging Face revision, each
checked against its SHA-256 (`scripts/indecis`): the build downloads about
500 MB once.

OCR needs the models of the indecis-ocr release, which RAG does not ship:
`make ocr-models` downloads them from the public release of the version
`go.mod` pins, checks them against its `SHA256SUMS`, unpacks them into
`.tmp/indecis-ocr-models`, and sets `RAG_OCR_MODELS` in `.env`
when it is empty. Without them, a scanned page or an image fails with
`ocr_unavailable`.

`make dev` reads `.env` again each time it restarts the server and the
worker, so a change of `.env` applies at once; a variable removed from it
keeps its earlier value until `make dev` is restarted.

## Make targets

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

## Plugin SDK and plugins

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
[Plugins](plugins.md).

## Interface components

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
