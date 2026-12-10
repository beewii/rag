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

- `Describe` returns the plugin identity and its `Manifest`: scope, routes,
  permissions, navigation, slots, event types, redirect origins, commands and
  data schema version. The host refuses a plugin whose manifest is
  inconsistent; see `docs/development/plugins.md`. `Name` must equal the executable
  file name.
- `ServeWithUI(impl, handler)` also serves pages on a loopback port. The
  handler only sees requests carrying the UI token of the host, reads the
  `HostClient` and the `Request` (tenant and user on a tenant page, with the
  organization on a member page, principal and platform role on a platform
  console page, principal on a principal page, the granted permissions,
  locale, base path, request ID, source URL, theme) from the request context. The
  host checks the permission of each route on every request; a page checks
  finer actions with `Request.HasPermission`. A platform console page checks
  that `PlatformRole` is set, since a host older than the platform scope
  serves it as a tenant page; a principal page carries `PrincipalID` only,
  even for a platform administrator, and relies on its permissions. A page
  answers its content, which the host renders in its frame and navigation;
  a route marked `FullDocument` answers a whole document, or the fragment of
  an `HX-Request`. Links and form actions are built under
  `Request.BasePath`; redirects use plugin paths, which the host maps, or an
  https URL on one of the declared `RedirectOrigins`. See
  `docs/development/plugins.md` for the whole contract.
- A host answers `Unimplemented` to a Host call it does not serve; its own
  documentation lists the calls it serves.
- A plugin that implements `HostClientSetter` receives a `HostClient` during
  `Initialize`. It reads and writes the configuration and secrets of that
  plugin only, per tenant or per instance (`GetInstanceConfig` and the other
  `Instance` methods, shared by every tenant): the host binds each call to
  the plugin connection.
- A platform plugin that declares the commands in `Manifest.Commands` opens,
  suspends and closes tenants through `TenancyCommands`, which the
  `HostClient` implements: `CreateTenant`, `SetTenantStatus`,
  `ScheduleTenantDeletion`, `CancelTenantDeletion`, and `SetTenantLimits`,
  the active member limit the host enforces without the plugin.
- A plugin that keeps data owns a PostgreSQL schema the operator provisions,
  reached through its own `DATABASE_URL` under its own role, and reads the
  host's data only through the views the host publishes for plugins; see the
  host's documentation. A schema name may hold hyphens, which every statement
  quotes. `NewMigrator` applies its embedded
  `NNN_name.up.sql`/`.down.sql` files there through a `*sql.DB` it opens
  with a driver of its choice: `Up` before `Serve`, `DropSchema` in
  `OnUninstall`. On an uninstall start (`Uninstalling()`, from
  `LifecycleEnv`), `Up` does nothing.
- A plugin prepares and cleans up its data through optional lifecycle hooks:
  `Enabler` (`OnEnable`, whose error cancels a tenant activation),
  `Disabler`, `TenantPurger` and `Uninstaller`. The host calls each under a
  deadline and may call one again, so each must be idempotent.
- A tenant plugin that declares `Manifest.Slots` and implements
  `SlotRenderer` adds a block to the host page of the slot,
  `SlotTenantHome` or `SlotTenantConsoleOverview`, for the tenants that
  enabled it and the visitors granted the slot's permission. The host waits
  for it under a short deadline and leaves the slot empty on any failure;
  the HTML follows the host Content Security Policy.
- A product adds its own extension points as gRPC services of its own
  protocol: a plugin lists them in `Manifest.ExtensionServices` and serves
  them with `ServeWithServices`, on its connection with the host, whose
  plugin manager hands the product's code that connection. The shared
  protocol stays unchanged; see `docs/development/plugins.md`.
- A plugin that implements `Connector` and serves `NewConnectorService`
  lets the host read documents from an external system: it lists the
  locations an organization can read, tests one, pages through its items
  and streams their content. The contract, `connectorv1`, names no product;
  the plugin keeps the account and the credential of each location. It may
  also implement `ConnectorChanges` to list what changed since the
  `ChangeToken` of a discovery.
- A plugin that lists `Manifest.EventTypes` and implements `EventHandler`
  receives those application events: a tenant plugin those of the tenants
  that enabled it, a platform plugin those of every tenant. Delivery is at
  least once and in order, under a deadline, so `HandleEvent` must be
  idempotent on `Event.ID`.
- `Serve` points `slog.Default` at stderr in the format go-plugin forwards,
  at the level the host passes in `PLUGIN_LOG_LEVEL`.
- `LoadCatalogs(fsys)` reads the plugin's own UI copy, one flat JSON object
  of strings per language (`en.json` required, it defines the key set),
  usually from an `embed.FS`. `Catalogs.For(Request.Locale)` returns the
  `Localizer` of that tag, its base language or English; `T(key, args...)`
  falls back to English, then to the key. The host translates no plugin text.
- Configuration JSON and secret values are limited to 64 KiB
  (`MaxPayloadSize`).
- `Handshake`, the `Header*` names, `LogLevelEnv` and `LifecycleEnv` are frozen per
  protocol version, currently 2. A breaking change to any of them or to
  `pluginv1` increments `ProtocolVersion`.
- The contract names no product: every product built from the template
  shares this module, under this module path, so one plugin binary runs in
  all of them.

The gRPC contract is `pluginv1/plugin.proto`. Its generated code is committed
and regenerated with `make proto` from the repository root.
