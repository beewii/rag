# RAG plugin SDK

The module `github.com/beewii/rag/pkg/pluginsdk` is the only public surface
a RAG plugin builds against. It is distributed under the
[Apache License 2.0](LICENSE). The host is AGPL-3.0-only; its
[LICENSE-EXCEPTION](../../LICENSE-EXCEPTION) lets a plugin that meets its
conditions use any license.

A plugin is an executable that the host starts as a child process. The host
and the plugin talk gRPC through
[hashicorp/go-plugin](https://github.com/hashicorp/go-plugin).

```go
package main

import (
	"context"

	"github.com/beewii/rag/pkg/pluginsdk"
)

type example struct{}

func (example) Describe(context.Context) (pluginsdk.Descriptor, error) {
	return pluginsdk.Descriptor{Name: "example", Version: "0.1.0", DisplayName: "Example"}, nil
}

func main() { pluginsdk.Serve(example{}) }
```

- `Describe` returns the plugin identity. `Name` must equal the executable
  file name.
- `ServeWithUI(impl, handler)` also serves pages on a loopback port. The
  handler only sees requests carrying the UI token of the host, reads the
  `HostClient` and the `Request` (tenant, user, locale, base path, request ID,
  source URL) from the request context, and answers a full document, or a
  fragment for an `HX-Request`. Links and form actions are built under
  `Request.BasePath`; redirects use plugin paths, which the host maps. See
  `docs/development/plugins.md` for the whole contract.
- A plugin that implements `HostClientSetter` receives a `HostClient` during
  `Initialize`. It reads and writes the tenant-scoped configuration and
  secrets of that plugin only: the host binds each call to the plugin
  connection.
- `Serve` points `slog.Default` at stderr in the format go-plugin forwards,
  at the level the host passes in `RAG_PLUGIN_LOG_LEVEL`.
- Configuration JSON and secret values are limited to 64 KiB
  (`MaxPayloadSize`).
- `Handshake` and `ProtocolVersion` are frozen per protocol version. A
  breaking change to `pluginv1` increments `ProtocolVersion`.

The gRPC contract is `pluginv1/plugin.proto`. Its generated code is committed
and regenerated with `make proto` from the repository root.
