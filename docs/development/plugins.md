# Plugins

A plugin extends the application without changing its core. It is a separate
executable that `serve` starts as a child process and talks to over gRPC
through [hashicorp/go-plugin](https://github.com/hashicorp/go-plugin). Plugins
build against the plugin SDK, `github.com/beewii/rag/pkg/pluginsdk`, a
separate Apache-2.0 module described in
[its README](../../pkg/pluginsdk/README.md); the gRPC contract is
[`pluginv1/plugin.proto`](../../pkg/pluginsdk/pluginv1/plugin.proto).

## License

The core is AGPL-3.0-only. [LICENSE-EXCEPTION](../../LICENSE-EXCEPTION) lets a
plugin use any license when it:

1. runs in a process separate from the application;
2. communicates with it only through the SDK gRPC services and, for a plugin
   that serves a user interface, the HTTP requests the host forwards under the
   SDK contract;
3. reaches the database, if at all, only under its own role
   `rag_plugin_<name>`, to manage its own schema `plugin_<name>` and to read
   the published `plugin_api_*` views;
4. incorporates no source code of the core other than the SDK.

Any other database access, to a core table, a tenant index schema, another
plugin's schema or under another role, stays outside the exception.

Bundled plugins under `plugins/` are part of the core: they are AGPL
`package main` programs of the root module. Like a private plugin, they build
against the SDK only and import no other package of the root module, tests
included; third-party modules such as templ and shadcn-templ stay allowed.
`make architecture` enforces it with `scripts/check-pluginsdk.sh`, plugin by
plugin, so no plugin imports another, with `CGO_ENABLED=0` for Linux, the
system of the image, and for the system `make plugins` builds on.

## Lifecycle

Plugins run on Unix-like systems: the directory checks follow POSIX paths and
modes, and Linux alone kills a plugin when the host dies.

1. `serve`, and the worker for the purge hook, scan `RAG_PLUGINS_DIR` once,
   without recursion. An empty value
   disables plugins; a missing or empty directory is only a warning.
2. Each candidate starts as a child process, one after another, before the
   HTTP servers accept requests. The handshake allows gRPC only, with mutual
   TLS negotiated by go-plugin. `RAG_PLUGINS_START_TIMEOUT` bounds each
   plugin's start and, separately, its `Describe` and `Initialize` calls; a
   stop signal during a start waits for that bound.
3. The host calls `Describe`. The plugin name must equal the file name, so
   names are unique, and the [manifest](#manifest) must be consistent.
4. The host calls `Initialize` with the broker ID of the Host service and a
   random UI token, regenerated on every start. A plugin that declares routes
   must report a UI port, and a plugin that reports one must declare a route.
   The host then records the default [grants](#permissions-and-grants) of the
   manifest, under the start timeout.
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
a host started it; `ProtocolVersion` carries compatibility. A breaking change
to the contract increments it: the `pluginv1` services, the handshake, the UI
headers or the variables a plugin receives. The host declares the versions it
accepts (`VersionedPlugins`), and go-plugin refuses a plugin built for any
other one before it is described; the plugin is skipped with the usual
warning. The current version is 2, so a plugin built for version 1 must be
rebuilt against the SDK before the host is upgraded. `pluginv1` stays the name
of the protobuf package: it is not the negotiated version.

The contract is product-neutral: the cookie is `PLUGIN_HOST`, the UI headers
share the `X-Plugin-` prefix and the log level variable is `PLUGIN_LOG_LEVEL`.
Its module path stays `github.com/beewii/rag/pkg/pluginsdk`, and a plugin
built against the same contract runs in any host that serves it. The SDK is
tagged `pkg/pluginsdk/vX.Y.Z`.

## Manifest

`Describe` returns the identity of the plugin and, in
`pluginsdk.Descriptor.Manifest`, everything it declares it does. The host
validates and records it (`Plugin.Manifest` of `pluginhost`) and serves:

- the tenant and platform scopes;
- for a tenant plugin, on the tenant host: administration routes under
  `/plugins/<name>/`, member routes under `/o/<organization>/plugins/<name>/`
  and anonymous routes as [public routes](#public-routes), and on the base
  host anonymous routes only, as public routes that name no tenant;
- for a platform plugin, on the base host: administration routes under
  `/platform/plugins/<name>/`, principal routes under `/me/plugins/<name>/`
  and anonymous routes as public routes;
- permissions and their [grants](#permissions-and-grants), navigation entries
  and redirect origins;
- [events](#events), [slots](#slots) of a tenant plugin, and
  [extension services](#extension-services).

A route may answer its content, which the host [frames](#framed-pages) in its
shell, or set `FullDocument` and answer a whole document; an anonymous route
always sets it. The host refuses any other declaration until it serves it: a
route on the other host of its scope, except an anonymous route of a tenant
plugin on the base host, a principal route of a tenant plugin, a
member route of a platform plugin, a navigation entry that leads to an
anonymous route, a slot of a platform plugin or one the host does not render,
and any command other than the [tenancy commands](#tenancy-commands). No
plugin runs with part of its manifest ignored.

| Field | Meaning and rule |
| --- | --- |
| `Scope` | `ScopeTenant` (what an unspecified scope, the zero value, is read as) serves the tenants that enable it; `ScopePlatform` serves the platform only and stays invisible to tenants. Any other value is refused. |
| `Routes` | `Prefix`, `Host` (`RouteHostBase` or `RouteHostTenant`, required), `Access` (`RouteAccessAnonymous`, `RouteAccessPrincipal`, `RouteAccessMember` or `RouteAccessAdmin`, required), `Permission` and `FullDocument`. A prefix is `/` or an absolute path of lower-case letters, digits and hyphens with no empty segment and no trailing slash, such as `/privacy-policy`; a prefix appears once per host. A member or administration route names a declared permission, a principal route may, an anonymous route names none. On the base host a tenant plugin declares anonymous routes only, served under `/p/<plugin>/`, and a plugin with routes must serve a UI. |
| `Permissions` | `Key`, a dotted lower-case action unique in the plugin, such as `invoices.read`, at most 200 characters, and `DefaultRoles`, roles the host grants: `tenant:owner`, `tenant:member`, `organization:owner`, `organization:admin`, `organization:member` or `admin:platform` (the `Role*` constants). |
| `Navigation` | `Label` by language tag, with a non-empty `en`; `Path`, a route prefix or a path below one; `Permission`, empty or a declared key. |
| `Slots` | `Name`, `SlotTenantHome` (`tenant.home`) or `SlotTenantConsoleOverview` (`tenant.console.overview`), once each, and `Permission`, empty or a declared key. A tenant plugin only. |
| `EventTypes` | Change events of RAG, `<resource>.<action>.v<n>` with `n` from 1, such as `member.updated.v1`. |
| `RedirectOrigins` | Bare https origins on a lower-case DNS name, such as `https://pay.example.com` or `https://pay.example.com:8443`: a port without leading zeros, no IP address, user, path, trailing slash, query or fragment. |
| `Commands` | The [tenancy commands](#tenancy-commands) the plugin calls, such as `CreateTenant` (the `Command*` constants). Only a platform plugin declares any. |
| `DataSchemaVersion` | The version of the plugin's own database schema, for information; 0 means none. The plugin migrates its schema itself (see [Data](#data)). |
| `ExtensionServices` | Full names of the product gRPC services the plugin serves next to `Plugin`, such as `acme.billing.v1.Invoices`, unique and outside the `pluginsdk.`, `plugin.` and `grpc.` packages. |

The host checks the manifest right after `Describe`, before it serves the Host
service to the plugin, and the routes against the UI port after `Initialize`.
An inconsistent manifest skips the plugin with the usual `plugin not loaded`
warning naming the field, such as `manifest: routes[0].prefix: ...` or
`manifest: slots[0]: a platform plugin renders no slot`; on a
restart it is `plugin not restarted`, and the manifest last accepted stays.
The other plugins load. A plugin built against an SDK without the manifest
declares nothing: it loads as a tenant plugin if it serves no UI, while a
plugin with pages must declare a route and its permission, as in the first
example below. A plugin of the previous release whose administration route
names no permission is refused until it declares one, with
`DefaultRoles: []string{pluginsdk.RoleTenantOwner}` (or `RolePlatformAdmin`
for a platform plugin) to keep the same audience. A plugin that declares a value
or a field the host does not define, at any depth of the descriptor, is
refused, so upgrade the host before its plugins.

```go
// A tenant plugin with one page in the tenant administration space, granted
// to the tenant owner, and framed reports for the members of an organization.
pluginsdk.Manifest{
	Routes: []pluginsdk.Route{
		{Prefix: "/", Host: pluginsdk.RouteHostTenant, Access: pluginsdk.RouteAccessAdmin, Permission: "settings.manage", FullDocument: true},
		{Prefix: "/reports", Host: pluginsdk.RouteHostTenant, Access: pluginsdk.RouteAccessMember, Permission: "reports.read"},
	},
	Permissions: []pluginsdk.Permission{
		{Key: "settings.manage", DefaultRoles: []string{pluginsdk.RoleTenantOwner}},
		{Key: "reports.read", DefaultRoles: []string{pluginsdk.RoleOrganizationMember}},
	},
	Navigation: []pluginsdk.NavigationEntry{{Label: map[string]string{"en": "Reports", "fr": "Rapports"}, Path: "/reports"}},
}

// A platform plugin with a public page at the site root.
pluginsdk.Manifest{
	Scope: pluginsdk.ScopePlatform,
	Routes: []pluginsdk.Route{
		{Prefix: "/", Host: pluginsdk.RouteHostBase, Access: pluginsdk.RouteAccessAnonymous, FullDocument: true},
	},
}
```

## Environment and limits

A plugin never inherits the host environment, so it never sees the database
URLs or keys of the host. It receives only go-plugin's own variables,
`PLUGIN_LOG_LEVEL`, `GOMEMLIMIT` when `RAG_PLUGINS_MEM_LIMIT` is set, and
its own variables.

The operator gives a plugin its own settings, such as a database URL or a
provider key, as `RAG_PLUGIN_<NAME>__<VAR>` host variables: plugin
`<name>` receives each one as `<VAR>`, and no other plugin sees it. `<NAME>`
is the plugin name in upper case, with `-` as `_`, and two underscores end
it, so `RAG_PLUGIN_MY_PLUGIN__DATABASE_URL=postgres://...` reaches
`my-plugin` as `DATABASE_URL`. A plugin name has no `--` and no trailing `-`,
so the key names its plugin whatever the directory holds. The plural
`RAG_PLUGINS_*` settings are the host's own.

- Every command refuses to start on a malformed key: no `__`, a `<NAME>` that
  is not a plugin name, a `<VAR>` that is not upper case, digits and
  underscores starting with a letter, or a `<VAR>` the host sets itself
  (`GOMEMLIMIT` or any `PLUGIN_*`). A NUL in a value is refused too. An error
  names the key, never the value.
- `serve` logs the name of a plugin that has variables but is not in the
  directory, and ignores them.
- A symbolic link gives its name, and so the variables of that name, to the
  file it points at: `example -> example-1.2.0` runs `example-1.2.0` with the
  `EXAMPLE` variables. Only the account running `serve` and root can change
  the directory, and they hold every variable already.
- The values are read when the host starts; a restarted plugin gets the same
  ones.
- `DATABASE_URL` is checked: a `postgres://` URL that logs in as the
  plugin's own role `rag_plugin_<name>`, with no `user` parameter and, in
  production, `sslmode=verify-full`, or every command refuses to start, so a
  plugin never receives a role of the host (see [Data](#data)).

`pluginsdk.Serve` points `slog.Default` at stderr in the format go-plugin
forwards, so plugin log records reach the host log at their level.

## Settings

The Host service stores, per tenant, one configuration JSON object and named
secrets for each plugin, and the same once per instance, shared by every
tenant (`GetInstanceConfig`, `SaveInstanceConfig`, `GetInstanceSecret`,
`SetInstanceSecret`, `DeleteInstanceSecret`), for a plugin of either scope: a
platform plugin keeps its provider keys there. The host takes the plugin name
from the plugin connection, never from the request, so a plugin reaches its
own settings only. The instance calls take no tenant and follow the rules
below otherwise; an instance secret is sealed with `instance`, the plugin and
the key as additional data, so it never opens as a tenant secret. A host
older than these calls answers them `Unimplemented`.

This host serves the configuration and secret calls, per tenant and per
instance, and the [tenancy commands](#tenancy-commands).

- Tenant IDs are lowercase UUIDs; secret keys match `^[a-z][a-z0-9_.-]{0,62}$`.
- Configuration JSON and secret values are limited to 64 KiB; a configuration
  also once stored, as it reads back, so a document read can always be saved
  again. A configuration jsonb cannot hold, such as one with `\u0000`, is
  `InvalidArgument`.
- Secrets are sealed with AES-256-GCM under `RAG_PLUGINS_SECRET_KEY`
  (standard base64 of 32 bytes), with the tenant, plugin and key as additional
  data, so a row moved to another place no longer opens. Without a key the
  secret calls fail with `FailedPrecondition`; configuration still works.
- Key rotation is not supported: changing the key makes every stored secret
  unreadable.
- A tenant plugin reaches only the tenants it is
  [active](#activation-and-lifecycle-hooks) for: a tenant call for another
  tenant is `FailedPrecondition`, and `Unavailable` when the activations
  cannot be read. A platform plugin reaches every tenant.
- Every call for an unknown tenant is `NotFound`. A tenant pending deletion
  keeps its settings readable and refuses every write, deleting a missing
  secret included (`FailedPrecondition`). Other failures are `Internal`
  without details. The tenant purge removes the settings.
- Settings are not part of the provisioning export, so they must never hold
  personal data.

## Tenancy commands

A platform plugin administers the tenants of a deployment that owns them
locally, such as a billing plugin that opens a tenant on payment, through the
`TenancyCommands` of the Host service, which the SDK `HostClient`
implements. It declares each command it calls in `Manifest.Commands`.

| Command | Effect |
| --- | --- |
| `CreateTenant` | Opens a tenant as the platform console does: the tenant, its optional domain, the Home organization, an owner account for the email, which receives the access email, and its owner membership. Returns the tenant ID. |
| `SetTenantStatus` | Suspends (`TenantSuspended`) or reactivates (`TenantActive`) the tenant. |
| `ScheduleTenantDeletion` | Suspends and freezes the tenant, as the provisioning `DELETE` does; the worker purges it once `RAG_DELETION_RETENTION` has passed and its export is confirmed ([Resource deletion](../operations/resource-lifecycle.md)). A repeated call keeps the first schedule. |
| `CancelTenantDeletion` | Takes back the deletion until its purge is due: the tenant stays suspended, its export confirmation goes, and `SetTenantStatus` reactivates it. Once the export is confirmed and the retention over, the worker may already be calling the purge hooks, which erase plugin data, so the call is `FailedPrecondition`. A tenant with nothing pending is unchanged. |
| `SetTenantLimits` | Sets how many active members the tenant may have, 0 for no limit. |

- Each call is checked in this order, and refused before anything is written:
  the plugin is a platform plugin (`PermissionDenied`), it declared the
  command in the manifest of the process that calls (`PermissionDenied`), and
  the deployment owns locally every resource the command writes
  (`FailedPrecondition`): the tenant, and for `CreateTenant` the domain,
  organization, member and organization membership as well. A managed
  deployment, where the control plane owns them, refuses every call. Only
  `serve` serves the commands: the worker and `rag plugins uninstall` answer
  a call that passes these checks `Unimplemented`.
- Every fact names the actor `urn:rag:actor:plugin:<name>`, the name of the
  plugin connection, never one the request carries, and shares a request ID
  the host draws for the call, in the platform audit and the tenant audit.
  The database functions the application role calls for them take plugin
  URIs only, so it can name no other actor, such as the provisioner.
- Invalid input is `InvalidArgument`, a slug or domain already taken
  `AlreadyExists`, an unknown or purged tenant `NotFound`, and a status or
  limit for a tenant pending deletion `FailedPrecondition`. Any other failure
  is `Internal`, without details, and logged without the request, which may
  carry an email.
- Applications learn the changes through the change feed only:
  `tenant.created.v1`, `tenant.status_changed.v1`, `tenant.deleted.v1`, and
  `tenant.status_changed.v1` for a cancelled deletion, whose status goes from
  `deleted` back to `suspended`. A limit is RAG's own setting: its fact,
  `tenant.limits_changed`, stays in the platform audit, off the feed, and the
  tenant version does not change.

The host enforces the limit itself, without calling the plugin, so a stopped
plugin never blocks member management. It counts the active accounts of the
tenant, owners included, and refuses any write that would activate one more
once the count reaches the limit, a new active account or a suspended one
reactivated: in `/admin`, with a 409 notice, and in the provisioning API with
`409 member_limit`. A suspended account, a change to an active one and a
suspension pass at any count, and a lower limit suspends nobody: the next
activations wait for a place. The count and the write run in one transaction
under the tenant owner lock, which `SetTenantLimits` takes too, so two writers
never share the last place.

## Data

A plugin that keeps data owns one PostgreSQL role, `rag_plugin_<name>`, and
one schema, `plugin_<name>`, both named after the plugin with its hyphens, so
quote them: `"plugin_my-plugin"`. The operator creates them
([Deployment](../operations/deployment.md#plugin-roles)); in development,
`make roles` does it for every bundled plugin, the plugins of
`PLATFORM_PLUGINS` in the platform group. The role must fit 63 bytes, so a
plugin with a database has a name of at most 52 characters, and none is named
`platform`. The plugin receives its URL as `DATABASE_URL` and connects
directly as its role: identity comes from `session_user`, so a pooler that
logs in as another role breaks the views.

The plugin migrates its schema with `pluginsdk.Migrator`: `NewMigrator` with
the embedded `NNN_name.up.sql` and `.down.sql` files, `Up` before `Serve`,
`DropSchema` in `OnUninstall`. On an uninstall start (`PLUGIN_LIFECYCLE=uninstall`)
`Up` does nothing, so a plugin whose migration fails can still be uninstalled.
The schema sits outside the core RLS: the plugin scopes its own rows by tenant
and deletes them in `OnTenantPurge`. A credential for an external system,
such as a token of a provider, stays in the plugin's Host secrets, never in
its schema.

The plugin reads the core through the views of schema `plugin_api_v1` only,
which carry identifiers, names, slugs, roles and statuses, never an email,
display name, locale or contact, nor any source, document, collection, grant
or index. Its role holds no right on a core table, on a tenant index schema,
even one created later, or on another plugin's schema. The columns below are
frozen; an incompatible change comes as `plugin_api_v2`, next to v1.

| View | Columns | Readers |
| --- | --- | --- |
| `tenants` | `id`, `slug`, `name`, `status` | tenant plugins |
| `domains` | `tenant_id`, `hostname`, `status` | tenant plugins |
| `organizations` | `tenant_id`, `id`, `slug`, `name`, `status` | tenant plugins |
| `members` | `tenant_id`, `id`, `role` (`owner` or `member`), `status` | tenant plugins |
| `memberships` | `tenant_id`, `organization_id`, `member_id`, `role`, `status` | tenant plugins |
| `teams` | `tenant_id`, `organization_id`, `id`, `slug`, `name`, `status` | tenant plugins |
| `team_memberships` | `tenant_id`, `organization_id`, `team_id`, `member_id`, `status` | tenant plugins |
| `platform_tenants` | `id`, `slug`, `name`, `status` | platform plugins |
| `platform_domains` | `tenant_id`, `hostname`, `status` | platform plugins |

`status` is `active`, `suspended`, or `deleted` for a tenant, organization or
member pending deletion. The tenant views show the rows of every tenant where
the plugin is [active](#activation-and-lifecycle-hooks), offered and enabled,
in one query; filter by `tenant_id`. During `OnEnable` the plugin is not
active yet, so the views do not show that tenant. A plugin must not set
`app.tenant_id`: the views then show nothing. The platform views show every
tenant. A platform plugin reads no member, and a tenant plugin no platform
view.

```sql
SELECT o.id, o.name
FROM plugin_api_v1.organizations o
WHERE o.tenant_id = $1 AND o.status = 'active';
```

## Pages

A plugin built with `pluginsdk.ServeWithUI(impl, handler)` serves pages. At
`Initialize` the SDK listens on a loopback port of the plugin process and
reports it. The host mounts the signed-in routes by scope and access:

| Scope | Access | Mount | Who | Roles | Identity headers |
| --- | --- | --- | --- | --- | --- |
| tenant | admin | `/plugins/<name>/` on a tenant host | `manage_plugins` (the tenant owner) | the tenant role | `X-Plugin-Tenant-Id`, `X-Plugin-User-Id` |
| tenant | member | `/o/<organization>/plugins/<name>/` on a tenant host | a member of the organization | the tenant role and the organization role | `X-Plugin-Tenant-Id`, `X-Plugin-User-Id`, `X-Plugin-Organization-Id` |
| platform | admin | `/platform/plugins/<name>/` on the base host, standalone mode only | `admin:platform` | `admin:platform` | `X-Plugin-Principal-Id`, `X-Plugin-Platform-Role` |
| platform | principal | `/me/plugins/<name>/` on the base host | any signed-in principal | `admin:platform` for the platform administrator of a standalone deployment, none otherwise | `X-Plugin-Principal-Id` |

A tenant plugin is served on a tenant host only to the tenants it is
[active](#activation-and-lifecycle-hooks) for; its
[public routes](#public-routes) on the base host name no tenant and are
served without one.
A principal page names no tenant, user, organization or platform role, even
when the session has selected a tenant. A plugin of the other scope is 404
under a mount, like an unknown one, so a platform plugin stays invisible to
every tenant role: `/admin/plugins` lists tenant plugins only, while
`/platform/plugins` lists every plugin with its scope, routes, permissions,
events and their [delivery](#events). Each list opens a plugin whose administration route at `/` the
viewer is granted. In managed mode the platform mount and list are absent,
even with locally owned administration resources, and a platform plugin
still runs. Every global protection of the host applies first:
authentication, the access check of the mount, the security headers, the
1 MiB body limit and the cross-origin check.

On every request, against the manifest of the process that serves it, the
most specific route covering the path decides: it must have the access of the
mount, or the request is a 404, so a deeper route is never reached through a
looser parent. A path with an escaped slash or backslash, a dot or empty
segment, or a segment still escaped once decoded is a 404 on every mount, so
the plugin cannot route it otherwise than the host. The route permission must
then be [granted](#permissions-and-grants) to the viewer, or the request is a
403 before the plugin sees it.

The previous release of RAG refuses a platform plugin: upgrade RAG before
installing one. A platform page checks `Request.PlatformRole`
itself, so it refuses a request without it.

## Permissions and grants

A plugin declares its permissions, each with the roles the host grants it to
by default. When a plugin process starts, before it is served, the host
records these defaults in `plugin_role_grants`, for the whole instance, and
never removes a grant: a role keeps a permission a later manifest stops
granting by default, and a permission the plugin stops declaring counts no
more while it stays undeclared. A process whose defaults cannot be recorded
is not served. Grants are not edited yet.

The roles that count depend on the mount, as the table above shows: a tenant
role counts on every tenant page, an organization role on the member pages of
that organization, and `admin:platform` on the base host. The host reads the
grants of these roles on every request, keeps the permissions the live
process declares, checks the route permission among them and sends them,
comma-separated, in `X-Plugin-Permissions` (`Request.Permissions`), so a page
checks finer actions with `Request.HasPermission`. A public request carries
none. Plugin permissions stay apart from the core roles, which they never
extend, and never open a collection: retrieval access stays with the
effective access service.

## Activation and lifecycle hooks

A tenant plugin serves no tenant by default. The platform administrator
offers it, on `/platform/plugins` of a standalone deployment, to every tenant
or to the tenants they check; each change of an offer is checked against the
revision the page showed, and a change from a stale page is a 409. The tenant
owner then enables or disables an offered plugin on `/admin/plugins`; a
replica that failed to load the plugin still disables it, since another may
serve it, but does not enable it. A plugin is active for a tenant while it is both offered there and enabled.
Offers are instance data; activations and their audit (`enabled`,
`disabled`, `withdrawn`, with the actor) are tenant rows under row security,
kept apart from the tenancy audit and the change journal. After an upgrade
that brings activation, no tenant plugin is active until offered and
enabled.

A managed deployment has no `/platform/plugins` page, and the control plane
cannot offer a plugin yet: on each start, `serve` offers every tenant plugin
it loaded to every tenant, without an actor, and widens an offer limited to
listed tenants that an earlier standalone run recorded. The tenant owners
alone then enable it. An offer to every tenant stays as recorded.

A tenant plugin that is not active for a tenant is unknown there: its pages
on `/plugins/<name>/`, `/o/<organization>/plugins/<name>/` and its public
routes on the tenant host are 404, read on every request before the plugin
is reached (503 when the activations cannot be read), and its navigation
entries and its link on `/admin/plugins` are hidden. A public page the
plugin let caches keep (`Cache-Control` with a lifetime) stays in them until
it expires: a plugin whose public pages must leave with its activation keeps
them `no-store`, the default. A platform plugin is
never offered and serves every tenant.

The host calls the hooks of `pluginsdk` a plugin implements (`Enabler`,
`Disabler`, `TenantPurger`, `Uninstaller`); a hook a plugin does not
implement succeeds. Each call is bounded to 20 seconds, within the write
deadline of the request that waits on `OnEnable` or `OnDisable`, and is never retried;
a hook on a process that has exited fails without restarting it.

- `OnEnable(tenant)` runs when the owner enables the plugin, before the
  activation is recorded: its error leaves the plugin off and the owner sees
  it. The plugin is not active yet during the call, so its tenant Host calls
  for that tenant are `FailedPrecondition`. The offer is checked again when
  the activation is recorded: a withdrawal during the hook leaves it off, so
  the hook must be idempotent.
- `OnDisable(tenant)` runs after the owner disables the plugin, once the
  change is committed, and after a withdrawn offer disables it for a tenant,
  then outside the platform administrator's request, one tenant after
  another, skipping a tenant where a later offer and enable turned the
  plugin on again meanwhile; a shutdown of the host can cut that series. Its error is logged;
  the plugin stays off. The hooks of one tenant are not serialized: when two
  changes race, as two owners disabling and enabling at once, an
  `OnDisable` may arrive after the `OnEnable` of the later activation.
- `OnTenantPurge(tenant)` runs in the worker just before each attempt to
  purge a tenant, for every platform plugin and for every tenant plugin the
  tenant enabled once, active or not, once the worker has checked that the
  deletion is still due. Its error is logged and never holds the purge back;
  a failed purge calls it again on the next attempt. The check claims
  nothing: two workers may both notify the same tenant, and if one purges it
  and the control plane recreates the same tenant ID while the other is still
  calling hooks, the remaining plugins are told about a live tenant. RAG
  accepts this window, which needs several workers and a reused tenant ID.
- `OnUninstall()` runs from `rag plugins uninstall <name>`, which starts the
  plugin alone with `PLUGIN_LIFECYCLE=uninstall`, calls the hook and stops
  it. Run it with the servers and the worker stopped, then remove the
  executable. RAG keeps the settings, grants, offers and activations of the
  plugin.

A tenant pending deletion is frozen: its owner can neither enable nor
disable a plugin, and a withdrawn offer leaves its activation as it is, the
offer alone turning the plugin off there.

When `RAG_PLUGINS_DIR` is set, the worker starts its own plugin processes, one
set for its loops, to call `OnTenantPurge` and to reach
[connector plugins](#connector-plugins) during synchronization and indexing;
they serve no page and receive no event. A plugin therefore runs in two
processes at once, one under `serve` and one under the worker, and keeps
nothing in memory that the other needs. A plugins directory the host refuses
stops the worker, as it stops `serve`; a plugin that fails to start is
skipped.

## Events

A plugin that lists `EventTypes` and implements `pluginsdk.EventHandler`
receives those facts of the change feed, the ones the
[provisioning feed](../reference/provisioning-api.md#change-feed) publishes,
such as `tenant.created.v1` or `member.updated.v1`: a tenant plugin those of
the tenants it is [active](#activation-and-lifecycle-hooks) for, read before
every attempt, a platform plugin those of every tenant. An event names a
resource, never its content: its ID, sequence, type, tenant, resource type and
key (a JSON object of identifiers), ETag and time. The plugin reads what it
needs through the [views](#data). The events of collection grants
(`collection_grant.*`) never reach a plugin: the host refuses a manifest that
lists one and leaves them out of delivery.

`serve` delivers them, one loop per subscribed plugin
([background jobs](background-jobs.md#included-plugin-event-delivery)):

- A plugin starts at the horizon of the feed when it first subscribes: it
  receives the facts that follow, not the history.
- Delivery is at least once and in order, one event at a time per plugin,
  under `RAG_PLUGINS_EVENT_TIMEOUT`. A failed call retries the same event
  after 5 seconds, doubled up to 15 minutes; after
  `RAG_PLUGINS_EVENT_MAX_ATTEMPTS` failures the event is recorded as failed
  and the next one follows. An exited process is restarted, as for a page,
  at most once per restart cooldown. A handler is idempotent on `Event.ID`.
- Replicas share each plugin's position and lease each delivery, so an event
  reaches one process; an expired lease or a crash after the call delivers
  it again. Every replica runs the same plugin version: the position is
  shared, but each replica reads the feed with the event types of its own
  process, so during a rolling upgrade that adds a type, an older replica
  may move past events of that type. A new type is delivered reliably once
  every replica runs the version that declares it.
- The activation is read when an event is delivered, not when it occurred:
  an event of a tenant where the plugin is not active at that moment is
  skipped for good, and one that occurred while the plugin was disabled is
  delivered if the tenant enabled it again before delivery reached it. A
  type the plugin stops declaring after a restart is skipped too, and a
  process restarted with another scope is not called until the next attempt
  reads it; a loop starts only for a plugin that declared events when
  `serve` started.
- When retention or a resource purge deletes events while the plugin is
  behind them, the platform page says events may have been lost, possibly
  of types it does not receive: reconcile through the views.

`/platform/plugins` shows, per plugin, its last delivery, the event it
retries, its failed attempts and next attempt, its failed events and any
history lost. The worker and `rag plugins uninstall` deliver no event.

## Slots

A tenant plugin that lists `Slots` and implements `pluginsdk.SlotRenderer`
adds a block to a host page:

| Slot | Page | Roles |
| --- | --- | --- |
| `tenant.home` | the home of an organization, `/o/<organization>/`, for every member | the tenant role and the organization role |
| `tenant.console.overview` | the tenant console overview, `/admin` | the tenant role |

On every render, the host asks each loaded plugin that declares the slot, is
active for the tenant and whose slot `Permission`, if any, the viewer is
granted, all read on that request; the slot permission of the running
process is checked again just before the call. `SlotRequest` names the slot, the tenant,
the user, the organization slug on `tenant.home`, the page language and the
plugin permissions the viewer holds. The plugins answer concurrently under
`RAG_PLUGINS_SLOT_TIMEOUT`; an error, a timeout or an empty answer leaves that
block out and the page whole. The host never waits for a process to start: a
plugin that has exited renders nothing until a page, an event or an extension
call restarts it. Blocks come in plugin name order, the HTML inserted as is,
like the content of a framed page, under the host Content Security Policy:
no inline script or style, links and forms to the plugin's own pages.

## Extension services

The base protocol, `pluginv1`, stays product-neutral and never grows a
product call. RAG adds an extension point, such as a connector, without
touching it:

1. Define the contract as a gRPC service, generated with
   `protoc-gen-go-grpc`, in a package a plugin can import: the SDK, when the
   contract names no product, as `connector.v1.Connector` does.
2. In the core context that consumes it, define a narrow port named after the
   business outcome, which names a tenant and never a plugin connection.
3. Implement the port with an adapter over `pluginhost`: on every call, check
   the plugin is [active](#activation-and-lifecycle-hooks) for the tenant (a
   platform plugin serves every tenant), then
   `Manager.Extension(ctx, plugin, service)` returns the connection on which
   the live process serves the service, and the generated client calls it.
   Ask for the connection on every call: it belongs to one process, and a
   restarted one may no longer declare the service. It also returns the
   plugin as that process describes it: when its scope is not the one the
   activation was checked for, check again before calling.
4. The plugin lists the service in `ExtensionServices` and serves it with
   `pluginsdk.ServeWithServices`. The SDK refuses a manifest that lists a
   service it does not serve, or the reverse.

`Manager.Extension` answers `ErrUndeclared` for a service the live manifest
does not list, `ErrNotFound` for an unknown plugin and `ErrUnavailable` for a
process that cannot restart yet. `Manager.RunningExtension` is the same
lookup for a page, which cannot wait for a start: an exited process or a
restart in progress is `ErrUnavailable` at once, and the exited process is
restarted behind the call for a later one. An extension service carries what its
contract carries and nothing else: the host never sends a plugin a document,
a passage, extracted text, index content, a collection grant, a source
credential or an access token. `internal/adapter/driven/pluginhost/testdata/extension`
serves a sample service end to end; RAG declares one extension point, the
connector.

### Connector plugins

A connector plugin lets an organization declare sources on an external system
RAG has no connector for. It serves `connector.v1.Connector`
(`pkg/pluginsdk/connectorv1`), which `internal/adapter/driven/pluginconnector`
consumes as the connector of the `plugin` provider:

```go
func main() {
	connector := &drive{}
	pluginsdk.ServeWithServices(connector, ui, pluginsdk.NewConnectorService(connector))
}
```

The manifest lists `pluginsdk.ConnectorServiceName` in `ExtensionServices`,
and the plugin implements `pluginsdk.Connector`:

| Method | Contract |
| --- | --- |
| `Locations` | Within 5 seconds, since a page waits for it, the locations an organization can declare a source for: a `Reference`, 1 to 256 printable characters the plugin issued, stable and never a secret, and a `Label` of 1 to 200 for people. The host shows at most 200 per plugin and leaves out one that breaks these rules. |
| `Test` | Whether the location is reachable and readable, as a `ConnectorOutcome`. |
| `Discover` | One page of at most `limit` items after `cursor`, never a partial page. Every item has an `ID`, a `Name`, a `Path` and a `ModifiedAt` after the Unix epoch: the host refuses a page that holds one without. A failure is a `*ConnectorError` with its class, or `ErrConnectorCursorRefused`, which restarts the listing. |
| `Open` | The content of one item, as a stream the plugin never writes to a file. |

A connector may also list changes, so that the host does not walk the whole
location at every run. It returns a `ChangeToken` with the last page of
`Discover`, naming the state of the location when the listing started, and
implements `pluginsdk.ConnectorChanges`; the SDK sends no token for a
connector that does not, and a plugin never sends one it cannot read:

| Method | Contract |
| --- | --- |
| `Changes` | At most `limit` changes after `token`, each an item as `Discover` describes it or the identifier of a removed one, with the `Next` token, never empty, and `More` when changes are left. With nothing to report it returns the token it was given. `ErrConnectorChangesRefused` when it cannot answer from that token: the host then walks a complete discovery. |

The token is opaque to the host, at most 8192 bytes, and never a secret. A
change the plugin reports twice is harmless, a change it never reports is
found by the next complete discovery only, at most `RAG_SYNC_FULL_INTERVAL`
later: when in doubt, for instance after a folder moved, refuse the token. An
item reported removed leaves the catalog and the index at once.

The plugin owns what a location is: the account, the credential and the place
it reads. It sets them up in its own pages, keeps the credential in its Host
secrets, never in its schema, and scopes each location to one organization of
one tenant: every call names both, and the plugin answers for a location of
that organization only. A source keeps the plugin name, the reference and the
label, and RAG keeps no credential for it. A person with `manage_sources`
chooses the location among those `Locations` returns; the sources context
refuses a reference the plugin does not offer the organization.

What crosses the connection is identifiers towards the plugin, and metadata
and content towards the host: the tenant, the organization, the reference, a
cursor, a change token or an item identifier one way, items and a byte stream
the other. The
host treats every answer as untrusted and keeps the class of a failure only,
never its message. A tenant plugin is called for the tenants that enabled it
only, checked on every call, and a platform plugin for every tenant.

A connector plugin dials the external system itself, outside
`RAG_SOURCE_ALLOWED_NETWORKS`: installing one trusts it with the systems it
reaches. Both `serve` and the worker call it, each through its own process,
so a credential the system rotates, such as a refresh token, must be written
back to the Host secrets and read again from them when it is refused. The
contract declares no optional capability: synchronization detects a change
when the `Version` or the size of an item differs between two full
discoveries. `Version` is the change indicator the host relies on, so set it
to a value that moves with the content, such as a revision identifier; the
modification time is metadata only, and an edit that keeps the size and the
`Version` is never seen.

## Framed pages

A route without `FullDocument` answers the content of its page, a fragment of
HTML in UTF-8, which the host renders in the shell of its mount: the
application shell, with its navigation, on a tenant host, and the header of
the platform pages on the base host. A navigation gets the whole document, an
HTMX navigation (boosted, or an htmx history restore) the shell fragment, and
the plugin's own HTMX requests, such as an `hx-get` that swaps part of its
page, the content as is; the `HX-*` headers reach the plugin. The host reads
at most 4 MiB of content: more, another charset or bytes that are not UTF-8
is a 502. A redirect, an answer without content, a 205 or 206, a `HEAD`, an
attachment (`Content-Disposition: attachment`) and an answer that is not
HTML, such as a download, pass unchanged; a framed request reaches the plugin
without `Range` and `If-Range`. A `FullDocument` route answers a whole document, or
the fragment of an `HX-Request`, which the host relays as it does a public
page.

The manifest `Navigation` entries appear in the shells: an entry whose route
is a member route in the navigation of the organization, an administration
route of a tenant plugin in the tenant group, after the plugin list, and
those of a platform plugin in the header of its framed pages on the same
mount, and on `/platform` for an administration route or `/tenants` for a
principal route, so a page outside the console is reached from the host.
An entry shows when the viewer is granted the permission of its route and
its own, with the label of the page language, then of its base language,
then the English one. A link to a `FullDocument` route is not boosted, so
the page loads with its own head. A link opens nothing by itself: the mount
checks the route again.

## Forwarding

The host forwards the method, the path below the base path, the query and the
body, and these headers:

- injected: the identity headers of the mount, `X-Plugin-Permissions` on a
  signed-in mount, `X-Plugin-Locale`, `X-Plugin-Base-Path` (the mount),
  `X-Plugin-Request-Id`, `X-Plugin-Source-URL`, `X-Plugin-Theme` (`light`,
  `dark` or `system`, the viewer's choice), `X-Plugin-Origin` (the public
  origin of the host the request reached, such as `https://acme.example.com`,
  built from the scheme and port of `RAG_BASE_URL` and the resolved host
  name, never from a forwarded header), `X-Plugin-Base-Origin` (the public origin
  of the base host, `RAG_BASE_URL`) and `X-Plugin-Token`;
- removed from the client request: every `X-Plugin-*` header, `Cookie`,
  `Authorization`, `Proxy-Authorization` and any trailer, so the plugin
  never sees the session, and `Accept-Encoding`, `Range` and `If-Range` for
  a framed page;
- unchanged: the `HX-*` headers.

The SDK refuses a request without the UI token, which only the host knows and
which changes on every plugin start, removes it, and hands the handler the
`HostClient` and the `Request` (`pluginsdk.RequestFromContext`) in the request
context.

A framed route answers its content; a `FullDocument` route answers like the
host, a full document by default, the fragment of the page when the request
carries `HX-Request`. Links and form actions in
its HTML are public paths, built under `Request.BasePath`; redirect and HTMX
navigation targets are plugin paths, such as `/?saved=1`, which the host maps
under the base path. On the way back the host drops `Set-Cookie`,
`Clear-Site-Data`, `Refresh`, `Service-Worker-Allowed`, every security
header, every `X-Plugin-*` header and the cache headers, so its own headers
are the only ones and every plugin page is `Cache-Control: no-store`.
Interim (1xx) responses and trailers are not relayed. The host maps
`Location` and the HTMX navigation headers (`HX-Redirect`, `HX-Location`,
also in its JSON form, `HX-Push`, `HX-Push-Url`, `HX-Replace-Url`; `false`
passes unchanged in the history headers) under the base path, keeping
escaped segments. An absolute target on the plugin's own loopback origin
counts as a plugin path, `/` when it has none. A `Location` or an
`HX-Redirect` on an https origin the plugin declares in `RedirectOrigins`,
compared by host and port, passes unchanged, on every mount: a payment or a
sign-in with an external service leaves this way. Any other `Location` on
another origin, or with an escaped dot segment, is a 502; such an HTMX header
is dropped, and `HX-Location`, `HX-Push-Url` and `HX-Replace-Url` stay under
the mount, declared origin or not. A plugin response cut off midway aborts
the client connection, and a whole exchange with a plugin, body included,
lasts at most 30 seconds.

A `FullDocument` page is its own document, without the component scripts of
the host, so links between host pages and such a page are full navigations
(`hx-boost="false"`): the console's Open link is one, and so must be its
links back to the host. A framed page lives in the host document and its
links are boosted like the host's. A plugin page that shows settings keeps
out of the htmx history cache with `hx-history="false"`.

A plugin ships its own UI copy. It embeds one flat JSON object of strings per
language, named after its tag (`fr.json`, `pt-BR.json`, `x-demo.json`),
`en.json` first, which defines the key set, and loads them with
`pluginsdk.LoadCatalogs`. `Catalogs.For(Request.Locale)` returns the
`Localizer` of the same tag, then of its base language, then of English; its
`Tag` is the page language, and `T(key, args...)` falls back to the English
text, then to the key. The host states a language it supports, so a plugin
gives a catalog for each host language to be translated in all of them. The
host catalogs hold no plugin key: `/admin/plugins` lists a plugin with the
display name, or the name, and the description of its descriptor, untranslated.

The host Content Security Policy applies: scripts, styles, images and fonts
from the host origin only (`/assets` or the plugin base path), no inline
script or style, and `frame-ancestors 'none'`, so plugin pages are full
navigations, never frames. A framed page of a plugin with redirect origins
adds them to `form-action`, so a form may post to them and a form redirect
may reach them: that page is rendered with `hx-boost="false"`, and a boosted
navigation to it gets `HX-Redirect` to load it whole, since the policy of a
document only changes with a new document. A history restore gets its
fragment: it restores an entry the plugin pushed from such a document. Every other page, its
`FullDocument` pages and the pages of other plugins included, keeps the host
policy.

An unknown plugin, or one without pages, is a 404; a plugin that is not
running and cannot restart yet is a 503; a plugin that fails to answer is a
502. Each is rendered as a `no-store` host page or fragment, and a boosted
navigation also gets `HX-Redirect` to the same URL, so it loads as a full
page even from a plugin document.

## Public routes

The anonymous routes of the [manifest](#manifest) are public pages, such as a
showcase, a privacy policy or a callback from an external service. The host
mounts them when it starts:

| Plugin | Route host | Public path |
| --- | --- | --- |
| platform | base | `/` (the root exactly) and `/<segment>` (with what lies below) directly, any deeper prefix at `/p/<plugin><prefix>` |
| tenant | tenant | `/p/<plugin><prefix>` on every active tenant host |
| tenant | base | `/p/<plugin><prefix>`, never a direct claim |

A platform plugin never serves a tenant host. A tenant plugin serves the
base host through anonymous routes only: such a route names no tenant, so it
is served whether or not a tenant enabled the plugin, and the Host service
still checks the activation of every tenant the plugin then names. The plugin receives the path with its declared prefix, such as
`/pricing/annual`, and `X-Plugin-Base-Path` is `/` for a direct claim or
`/p/<plugin>/`. Public routes stay served in managed mode: only the platform
console is standalone.

The address an external service calls back is an origin the host states,
then the public path, read on the signed-in page that starts the exchange.
With `Request.Origin` it is one address per tenant host, such as
`https://acme.example.com/p/<plugin>/callback`. With `Request.BaseOrigin`
and a route on the base host it is one address for every tenant, such as
`https://example.com/p/<plugin>/callback`, which suits a service where each
address is registered by hand: the request then names no tenant, so the
plugin carries the tenant in a value it can check, such as a `state`
parameter whose random part it kept in the secrets of that tenant, and
treats everything else in the request as anyone's.

- A direct claim on a path the host keeps (`admin`, `api`, `assets`, `auth`,
  `health`, `home`, `locale`, `me`, `o`, `oauth`, `oidc`, `organizations`,
  `p`, `platform`, `plugins`, `search`, `sign-in`, `sign-out`, `tenants`,
  `theme`, or any first segment of a host route) is refused, and so are both plugins
  when two claim the same path, the root included. Each refusal is a
  `plugin route refused` warning at start; the plugin keeps its other routes.
  A plugin owning the root replaces the home page of the base host for every
  visitor: a signed-in member lands on `/home` there instead, after sign-in,
  tenant selection and from the workspace links. When the root is refused,
  the home page stays.
- Only anonymous routes are public, and the most specific declared prefix
  decides. Principal, member and administration routes are served by the
  signed-in mounts of [Pages](#pages) only.
- A public request states no user, even for a signed-in visitor, whose
  account language still sets `X-Plugin-Locale`: on a tenant host it carries
  `X-Plugin-Tenant-Id` only, on the base host no identity. `Cookie`,
  `Authorization` and every client `X-Plugin-*` header are removed, as for
  the consoles.
- The response keeps the plugin's `Cache-Control` (`no-store` when it sends
  none) and gains `Vary: HX-Request`; console pages stay `no-store`.
- Every host protection applies: the security headers and CSP, the 1 MiB body
  limit, the cross-origin check (a browser POST from another site is refused;
  a callback without `Origin` passes, with its signature headers and raw body
  forwarded unchanged, which the plugin verifies), and a rate limiter per
  client, of the sign-in kind but with buckets of its own.
- A direct mount refuses a service worker script (`Service-Worker` request
  header), and so does the slashless `/p/<plugin>`: there it would control
  the host pages or other plugins; public responses vary on
  `Service-Worker`. A path with an escaped slash or backslash, or with a dot
  or empty segment, or a segment still escaped, once decoded, is refused on
  every public mount, so the plugin cannot split it otherwise than the host.
  A literal `//`, `.` or `..` segment is redirected first, like on every host
  route, to its canonical path with a `307`, which keeps the method; the
  canonical path is checked when the client follows it. A refusal on a public
  mount is `no-store`.
- Routes are read at start: a plugin restarted with other routes keeps the
  mounts of the start, and a mount whose declared prefix the new process no
  longer declares anonymous answers 404, whatever deeper routes it declares.

## Trust model

A plugin runs under the account of the application, unsandboxed, and is
trusted with the data of every tenant: it can read what that account can read,
including the environment of the application process, and through the Host
service it may read and write its settings for any tenant ID. Install only
plugins you would trust as code running as that account. The database
boundary of [Data](#data) binds the role a plugin is given, not the process:
it keeps a well-behaved plugin, and its bugs, inside its schema and the
views. Like every PostgreSQL role, a plugin role reads the system catalogs,
which name schemas and roles: a tenant index schema carries its tenant ID,
so a plugin can list the IDs of the tenants that have an index, though no
name or row of theirs. The host authenticates the gRPC connection (mutual
TLS) and binds each Host service call to the plugin that makes it; the
processes are not isolated from one another. Only the operator
may write to the plugins directory.

## Build, name and install

- Name: at most 63 characters matching `^[a-z](-?[a-z0-9])*$` (no `--`, no
  trailing `-`; a plugin named so before is now skipped with a `plugin
  skipped` warning: rename it before upgrading, and save its settings and
  secrets again under the new name, since they are stored and sealed per
  plugin name), equal to the executable file name and to the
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
  must point straight at a regular file directly in the directory, through a
  clean target (a bare file name or an absolute path, no `..`), with no other
  link on the way. The directory itself must not be
  writable by group or others, nor any directory on its path, including those that
  hold a symbolic link followed on the way, unless it has the sticky bit (as
  `/tmp` does). The plugins, the directory and every directory on its path
  must be owned by root or by the account running `serve`. Otherwise `serve`
  refuses to start, or skips the plugin.
