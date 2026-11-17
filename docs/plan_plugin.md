# Plan: a plugin space for RAG, on the Xolo model

## Context

Today the only way to extend RAG is to change its core. A connector is an adapter under `internal/adapter/driven/<kind>`, and the set of providers is closed: `domain.Provider` is `s3` or `smb` (`internal/core/sources/domain/domain.go`), and `migrations/000023_sources.up.sql` holds `CHECK (provider IN ('s3', 'smb'))`.

The goal is a plugin space that extends RAG without touching the core. It is licensed under Apache-2.0, apart from the core, which will move to AGPL-3.0 later, outside this plan. The first extension point is the source connector.

The model is Xolo's (github.com/xolo-gateway/xolo):

- a plugin is a separate executable that RAG starts as a child process;
- the two talk gRPC through hashicorp/go-plugin;
- the SDK is a nested Go module under Apache-2.0;
- the core never imports a plugin.

There is one deliberate difference. Xolo's bundled plugins import core `internal/` packages, which puts them under AGPL. RAG's bundled plugins are under Apache-2.0, so they depend on the SDK only, and an architecture check enforces it.

## Target layout

```
pkg/pluginsdk/      module github.com/beewii/rag/pkg/pluginsdk   Apache-2.0
  proto/            plugin.proto + committed *.pb.go (public surface)
  handshake, Serve, Go types, netguard, connectortest
plugins/            module github.com/beewii/rag/plugins         Apache-2.0
  <name>/main.go    package main, imports pkg/pluginsdk only
internal/plugin/    host manager (core)
internal/adapter/driven/pluginconnector/  driven.Connector -> gRPC (core)
```

Import direction:

- The core imports the SDK, through `replace github.com/beewii/rag/pkg/pluginsdk => ./pkg/pluginsdk` in the root `go.mod`, as Xolo's `go.mod` does.
- Plugins import the SDK, with the same `replace` in `plugins/go.mod`.
- A plugin never requires the root module.

## Phase 1: SDK and plugin host

This phase adds no product extension point yet.

1. The `pkg/pluginsdk` module:
   - its own `go.mod` and an Apache-2.0 `LICENSE`;
   - an SPDX `Apache-2.0` header on every hand-written source file;
   - `proto/plugin.proto`, defining the `RAGPlugin` service with `Describe` and `Initialize`;
   - a `PluginDescriptor` carrying `name`, `version`, `description`, `protocol_version` and `repeated Capability` (`CONNECTOR` arrives in phase 2);
   - `handshake.go`, with the magic cookie `RAG_PLUGIN` frozen and `ProtocolVersion` 1 (model: Xolo `pkg/pluginsdk/handshake.go`);
   - `grpc_plugin.go` and `serve.go`, exposing `pluginsdk.Serve(impl)` (model: Xolo `pkg/pluginsdk/grpc_plugin.go` and `serve.go`);
   - an SDK `README.md` covering versioning and the license, with releases tagged `pkg/pluginsdk/vX.Y.Z`.
2. The host manager `internal/plugin/`, modeled on Xolo `internal/plugin/manager.go`. It:
   - scans `RAG_PLUGINS_DIR` without recursing, and refuses a symbolic link that points outside the directory;
   - calls `Describe`, then `Initialize` under a timeout;
   - restarts a dead plugin after a cooldown, stops every plugin on shutdown, and sets `Pdeathsig` on Linux;
   - allows only the gRPC protocol (`AllowedProtocols`) and turns on AutoMTLS.
3. `RAG_PLUGINS_*` configuration in `internal/config/config.go`: `DIR` (empty means no plugin), `MAX_MESSAGE_SIZE`, `RESTART_COOLDOWN` and `MEM_LIMIT`. Each field gets a default and an explicit validation rule.
4. Wiring: `internal/cli` builds the manager and injects it through `cli.Options`. Both `serve` and `worker` start and stop it, because each process runs its own child plugins.
5. License boundary:
   - `plugins/go.mod` and an Apache-2.0 `plugins/LICENSE`;
   - a License section in `README.md` that describes both domains;
   - `scripts/check-plugin-boundary.sh`, wired into `make architecture`. It fails when `go list -deps` on the `plugins` module or on the SDK lists any `github.com/beewii/rag/internal` package.
6. Build:
   - `Makefile` targets:
     - `plugins` and `plugin-%`, which run `go build -o bin/plugins/<name> ./plugins/<name>`;
     - `generate-proto`;
     - `test`, extended to also run the tests of both nested modules.
   - `Dockerfile`: a stage that builds the plugins, copies them to `/plugins` and sets `RAG_PLUGINS_DIR=/plugins`.
   - CI: a step that runs the SDK tests.
7. New dependencies, all required by the chosen mechanism:
   - `hashicorp/go-plugin`;
   - `google.golang.org/grpc`;
   - `google.golang.org/protobuf`;
   - the `protoc-gen-go` and `protoc-gen-go-grpc` tools, in the `tool` block.

## Phase 2: the connector extension point

1. Proto:
   - A `Connector` service with `Test`, `Discover` and `Open`. `Open` is a server stream of byte chunks.
   - The messages mirror `Item`, `Page` and `TestOutcome` from `internal/core/sources/domain/domain.go`.
   - The descriptor gains a `ConnectorDescriptor`, which declares:
     - the provider `kind`;
     - the provider's `domain.Capabilities`;
     - its location and credential fields: `name`, `type` (text, secret, number, URL or boolean), `required`, `max_length`, `default`, and labels and hints per locale.
2. SDK:
   - a Go interface `ConnectorPlugin` that mirrors `driven.Connector` (`internal/core/sources/port/driven/driven.go`);
   - typed errors: `Classified` mapped to `TestOutcome`, and `ErrCursorRefused`;
   - `netguard`, moved out of `internal/adapter/driven/netguard`, with its `Policy` passed in `Initialize`. The core then imports it from the SDK, so the SDK holds the only copy;
   - the `connectortest` conformance suite (see phase 3).
3. Host adapter `internal/adapter/driven/pluginconnector`. It:
   - implements `driven.Connector` by forwarding each call to the plugin;
   - makes `Open` return an `io.ReadCloser` over the stream, and closes the stream when the context is canceled;
   - reclassifies errors without passing on the provider's message;
   - is merged into the connector map of `sourceConnectors` (`internal/cli/sources.go`);
   - refuses to start when a plugin `kind` collides with a built-in connector or with another plugin.
4. Open the provider set in the core:
   - `ParseProvider` checks the format only (`^[a-z][a-z0-9-]{0,31}$`). Whether the provider exists is checked by the service, which already returns `ErrProviderUnavailable`.
   - `Source` and `Credential` gain a generic part made of named fields. The credential part redacts like `S3Credential` does, and normalization follows the descriptor.
   - `credential.payload` (`internal/core/sources/credential/credential.go`) gains generic fields, with a format version bump if needed.
   - `sourceLocation` (`internal/adapter/driven/persistence/source_store.go`) gains a generic shape.
   - An up/down migration replaces the provider-list CHECK with a format CHECK.
5. A missing or failing plugin:
   - Its sources stay in the catalog and show as unavailable; they are not synchronized.
   - An attempt never counts as a complete discovery, so the invariant "an unreachable source never deletes its catalog" holds.
   - Check this in `synchronization/worker.go` and `extraction/pipeline.go`.
6. Web interface:
   - Forms for plugin providers are generated from the descriptor, in templ with shadcn-templ primitives. They sit beside the S3/SMB `switch` blocks of `internal/adapter/driving/http/sources.templ`.
   - Labels come from the descriptor, falling back to `en`. This is an explicit exception to the i18n rule and must be recorded in `AGENTS.md`.
   - The icon is a generic one, or one from a closed set, because the content security policy refuses injected content.

## Phase 3: reference plugin, conformance and author guide

1. A reference connector in `plugins/<name>/`, under Apache-2.0. It reads an HTTP source with a static credential, for example WebDAV, so it exercises the guarded HTTP client and the `Open` stream.
2. The `pkg/pluginsdk/connectortest` suite, which every plugin author runs against their plugin. It checks:
   - page length bounds (1 to 1000);
   - opaque cursors of at most 8192 bytes (migration `000026`);
   - `provider_id` and `path` of at most 2048 bytes, and `version` of at most 1024 bytes (migration `000025`);
   - that every error is classified;
   - that a canary secret never appears in an error or a log;
   - that a private address is refused in production.
3. An end-to-end test under the `integration` tag. It builds the plugin into a temporary directory, sets `RAG_PLUGINS_DIR`, creates a source over HTTP, synchronizes, indexes, and searches. Model: Xolo `test/e2e/harness_test.go`.
4. Documentation:
   - `docs/plugins.md`, the author guide. It covers the descriptor, the connector contract, and the invariants a plugin must keep:
     - no temporary file;
     - no persisted content or credential;
     - errors without the provider's message;
     - network access only through the SDK's guarded client.
   - `docs/implementation/09-plugins.md`.
   - Updates to `README.md`, to `AGENTS.md` (invariants, and the generated `*.pb.go` files), and to every `doc.go` the change touches.

## Out of scope (later epics)

- Extractors as an extension point. A plugin would declare `Format`, `MediaTypes` and `Extensions` routes (`internal/core/sources/extraction/router.go`) and stream both its input and its output.
- OAuth connectors: Google Drive (#17), OneDrive and Notion. They need either a plugin UI behind a reverse proxy, as in Xolo `internal/http/handler/webui/org/plugin_ui.go`, or an OAuth flow carried by the host.
- Change events (#24) pushed by a plugin.
- Moving S3 and SMB into bundled plugins.
- Moving the core to AGPL-3.0, with a `LICENSE-EXCEPTION` modeled on Xolo's.

## Decisions to settle in each phase review

- Phase 1: add an explicit allow-list (`RAG_PLUGINS_ENABLED`) on top of the directory? Xolo has none.
- Phase 2:
  - Network: cooperative netguard in the SDK, or connections tunneled through the host with the go-plugin broker?
  - Single model: rewrite S3 and SMB on the generic model, or keep two paths?
  - Field schema: a field descriptor of our own, or JSON Schema?
  - Credential format: a version 2, or the generic fields added to version 1?
  - Namespace: should plugin `kind` values carry a namespace?
- Phase 3: which provider should the reference plugin target?

## Verification

- Phase 1:
  - `make verify` passes.
  - Manager tests cover an empty directory, a missing directory, a non-executable file, and a plugin that crashes and restarts.
  - `scripts/check-plugin-boundary.sh` fails on a deliberate `internal/` import.
  - After `make docker-build`, `rag serve` lists the test plugin in its logs.
- Phase 2:
  - `pluginconnector` unit tests run against an in-process go-plugin server (`plugin.TestPluginGRPCConn`).
  - Migration tests run up and down.
  - HTTP tests cover the full document and the HTMX fragment of the generated form.
  - A test removes the plugin and checks that the catalog is kept.
- Phase 3:
  - `connectortest` passes on the reference plugin.
  - The end-to-end `integration` test passes.
  - `make verify` and `make docker-build` pass.
