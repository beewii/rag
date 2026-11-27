# Plugins

A plugin extends the application without changing its core. It is a separate
executable that `serve` starts as a child process and talks to over gRPC
through [hashicorp/go-plugin](https://github.com/hashicorp/go-plugin). Plugins
build against the plugin SDK, `github.com/beewii/rag/pkg/pluginsdk`, a
separate Apache-2.0 module described in
[its README](../pkg/pluginsdk/README.md); the gRPC contract is
[`pluginv1/plugin.proto`](../pkg/pluginsdk/pluginv1/plugin.proto).

## License

The core is AGPL-3.0-only. [LICENSE-EXCEPTION](../LICENSE-EXCEPTION) lets a
plugin use any license when it:

1. runs in a process separate from the application;
2. communicates with it only through the SDK gRPC services and, for a plugin
   that serves a user interface, the HTTP requests the host forwards under the
   SDK contract;
3. incorporates no source code of the core other than the SDK.

Bundled plugins under `plugins/` are part of the core: they are AGPL
`package main` programs of the root module and may import `internal/`.

## Lifecycle

Plugins run on Unix-like systems: the directory checks follow POSIX paths and
modes, and Linux alone kills a plugin when the host dies.

1. `serve` scans `RAG_PLUGINS_DIR` once, without recursion. An empty value
   disables plugins; a missing or empty directory is only a warning.
2. Each candidate starts as a child process, one after another, before the
   HTTP servers accept requests. The handshake allows gRPC only, with mutual
   TLS negotiated by go-plugin. `RAG_PLUGINS_START_TIMEOUT` bounds each
   plugin's start and, separately, its `Describe` and `Initialize` calls; a
   stop signal during a start waits for that bound.
3. The host calls `Describe`. The plugin name must equal the file name, so
   names are unique.
4. The host calls `Initialize` with the broker ID of the Host service and a
   random UI token, regenerated on every start.
5. A plugin that fails any step is skipped with a warning; the others start.
6. A dead plugin with a UI is restarted when its UI is next requested, at most
   once per `RAG_PLUGINS_RESTART_COOLDOWN` counted from its previous start
   attempt, successful or not. Other requests for that plugin wait for the
   restart, up to twice the start timeout per attempt; when the cooldown is
   shorter than that, a failed attempt can be followed by another one they
   also wait for. A restart completes even when the request that started it
   goes away.
7. On shutdown the host stops every plugin after the HTTP servers have drained
   and before the database pools close. On Linux the kernel also kills a plugin
   when the host dies.

The handshake is `pluginsdk.Handshake()`. Its cookie only tells a binary that
the host started it; `ProtocolVersion` carries compatibility, and a breaking
change to `pluginv1` increments it. The SDK is tagged `pkg/pluginsdk/vX.Y.Z`.

## Environment and limits

A plugin never inherits the host environment: the database URLs and keys are
not handed to it. It receives only go-plugin's own variables,
`RAG_PLUGIN_LOG_LEVEL` and, when `RAG_PLUGINS_MEM_LIMIT` is set,
`GOMEMLIMIT`. This limits what the host gives a plugin, not what it can reach:
see the trust model.

`pluginsdk.Serve` points `slog.Default` at stderr in the format go-plugin
forwards, so plugin log records reach the host log at their level.

Configuration JSON and secret values exchanged with the Host service are
limited to 64 KiB. The Host service answers `Unimplemented` until plugin
settings are stored.

## Trust model

A plugin runs under the account of the application, unsandboxed, and is
trusted with the data of every tenant: it can read what that account can read,
including the environment of the application process. Install only plugins you
would trust as code running as that account. The host authenticates the gRPC
connection (mutual TLS) and binds each Host service call to the plugin that
makes it; the processes are not isolated from one another. Only the operator
may write to the plugins directory.

## Build, name and install

- Name: `^[a-z][a-z0-9-]{0,62}$`, equal to the executable file name and to the
  `Name` returned by `Describe`.
- Build a bundled plugin with `make plugin-<name>` or all of them with
  `make plugins`, into `bin/plugins/` (`CGO_ENABLED=0`, `-trimpath`).
- Ship: the image builds every bundled plugin into `/plugins`, owned by root
  and read-only, and sets `RAG_PLUGINS_DIR=/plugins`. A derived image adds
  a third-party plugin with `COPY --chown=0:0 --chmod=0555`.
- Install: put the executable directly in `RAG_PLUGINS_DIR`. In
  development, `bin/plugins` is a build output of `make plugins`, which
  removes any file that is not a bundled plugin: point `RAG_PLUGINS_DIR`
  at another directory to try other plugins. It must be a
  regular executable file, not writable by group or others; a symbolic link
  must point at a file directly in the directory. The directory itself must not be
  writable by group or others, nor any directory on its path, including those that
  hold a symbolic link followed on the way, unless it has the sticky bit (as
  `/tmp` does). The plugins, the directory and every directory on its path
  must be owned by root or by the account running `serve`. Otherwise `serve`
  refuses to start, or skips the plugin.
