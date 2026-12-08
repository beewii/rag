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
3. incorporates no source code of the core other than the SDK.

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

1. `serve` scans `RAG_PLUGINS_DIR` once, without recursion. An empty value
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
- an admin route at `/`, on the tenant host for a tenant plugin, whose console
  is `/plugins/<name>/` behind `manage_plugins`, and on the base host for a
  platform plugin, whose console is `/platform/plugins/<name>/` behind
  `requirePlatform`; a plugin with a UI gets its console without declaring it;
- anonymous routes, as [public routes](#public-routes), on the tenant host for
  a tenant plugin and on the base host for a platform plugin.

Every route sets `FullDocument` and names no permission. The host refuses any
other declaration until it serves it: a principal or member route, an admin
route below `/`, a tenant-host route of a platform plugin, and any permission,
navigation entry, slot, event type, redirect origin, command, data schema
version or extension service. No plugin runs with part of its manifest
ignored.

| Field | Meaning and rule |
| --- | --- |
| `Scope` | `ScopeTenant` (what an unspecified scope, the zero value, is read as) serves the tenants that enable it; `ScopePlatform` serves the platform only and stays invisible to tenants. Any other value is refused. |
| `Routes` | `Prefix`, `Host` (`RouteHostBase` or `RouteHostTenant`, required) and `Access` (`RouteAccessAnonymous`, `RouteAccessPrincipal`, `RouteAccessMember` or `RouteAccessAdmin`, required). A prefix is `/` or an absolute path of lower-case letters, digits and hyphens with no empty segment and no trailing slash, such as `/privacy-policy`; a prefix appears once per host. A tenant plugin declares no base-host route, and a plugin with routes must serve a UI. |
| `Permissions` | `Key`, a dotted lower-case action unique in the plugin, such as `invoices.read`, and `DefaultRoles`, roles the host grants: `tenant:owner`, `tenant:member`, `organization:owner`, `organization:admin`, `organization:member` or `admin:platform` (the `Role*` constants). |
| `Navigation` | `Label` by language tag, with a non-empty `en`; `Path`, a route prefix or a path below one; `Permission`, empty or a declared key. |
| `Slots` | `Name`, a dotted lower-case host slot unique in the plugin, such as `tenant.home`. |
| `EventTypes` | Change events of RAG, `<resource>.<action>.v<n>` with `n` from 1, such as `member.updated.v1`. |
| `RedirectOrigins` | Bare https origins, such as `https://pay.example.com` or `https://pay.example.com:8443`: no user, path, trailing slash, query or fragment. |
| `Commands` | Host command names, such as `CreateTenant`. Only a platform plugin declares any. |
| `DataSchemaVersion` | The version of the plugin's own database schema; 0 means none. |
| `ExtensionServices` | Full names of the product gRPC services the plugin serves next to `Plugin`, such as `acme.billing.v1.Invoices`. |

The host checks the manifest right after `Describe`, before it serves the Host
service to the plugin, and the routes against the UI port after `Initialize`.
An inconsistent manifest skips the plugin with the usual `plugin not loaded`
warning naming the field, such as `manifest: routes[0].prefix: ...` or
`manifest: permissions: this host does not serve this declaration yet`; on a
restart it is `plugin not restarted`, and the manifest last accepted stays.
The other plugins load. A plugin built against an SDK without the manifest
declares nothing: it loads as a tenant plugin if it serves no UI, while a
plugin with pages must declare the tenant admin route of the first example
below. A plugin that declares a value
or a field the host does not define, at any depth of the descriptor, is
refused, so upgrade the host before its plugins.

```go
// A tenant plugin with one page in the tenant administration space.
pluginsdk.Manifest{
	Routes: []pluginsdk.Route{{Prefix: "/", Host: pluginsdk.RouteHostTenant, Access: pluginsdk.RouteAccessAdmin, FullDocument: true}},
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
instance. The calls of `TenancyCommands`, such as `CreateTenant`, answer
`Unimplemented`.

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
- Every call for an unknown tenant is `NotFound`. A tenant pending deletion
  keeps its settings readable and refuses every write, deleting a missing
  secret included (`FailedPrecondition`). Other failures are `Internal`
  without details. The tenant purge removes the settings.
- Settings are not part of the provisioning export, so they must never hold
  personal data.

## Pages

A plugin built with `pluginsdk.ServeWithUI(impl, handler)` serves pages. At
`Initialize` the SDK listens on a loopback port of the plugin process and
reports it. The host mounts the pages by scope:

| Scope | Mount | Who | Identity headers |
| --- | --- | --- | --- |
| tenant | `/plugins/<name>/` on a tenant host | the tenant owner (`manage_plugins`) | `X-Plugin-Tenant-Id`, `X-Plugin-User-Id` |
| platform | `/platform/plugins/<name>/` on the base host, standalone mode only | `admin:platform` | `X-Plugin-Principal-Id`, `X-Plugin-Platform-Role` |

A plugin of the other scope is 404 under a mount, like an unknown one, so a
platform plugin stays invisible to every tenant role: `/admin/plugins` lists
tenant plugins only, while `/platform/plugins` lists every plugin with its
scope, routes, permissions and events. In managed mode the platform mount and
list are absent, even with locally owned administration resources, and a
platform plugin still runs. Every global protection of the host applies
first: authentication, the access check, the security headers, the 1 MiB body
limit and the cross-origin check. Redirects stay confined under the mount,
whatever origins the manifest declares.

The previous release of RAG refuses a platform plugin: upgrade RAG before
installing one. A platform page checks `Request.PlatformRole`
itself, so it refuses a request without it.

The host forwards the method, the path below the base path, the query and the
body, and these headers:

- injected: the identity headers of the mount, `X-Plugin-Locale`,
  `X-Plugin-Base-Path` (the mount), `X-Plugin-Request-Id`,
  `X-Plugin-Source-URL`, `X-Plugin-Theme` (`light`, `dark` or `system`, the
  viewer's choice) and `X-Plugin-Token`;
- removed from the client request: every `X-Plugin-*` header, `Cookie`,
  `Authorization`, `Proxy-Authorization` and any trailer, so the plugin
  never sees the session;
- unchanged: the `HX-*` headers.

The SDK refuses a request without the UI token, which only the host knows and
which changes on every plugin start, removes it, and hands the handler the
`HostClient` and the `Request` (`pluginsdk.RequestFromContext`) in the request
context.

A plugin answers like the host: a full document by default, the fragment of
the page when the request carries `HX-Request`. Links and form actions in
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
counts as a plugin path, `/` when it has none. A `Location` on another
origin, or with an escaped dot segment, is a 502; such an HTMX header is
dropped. A plugin response cut off midway aborts the client connection, and
a whole exchange with a plugin, body included, lasts at most 30 seconds.

A plugin page is its own document, without the component scripts of the
host, so links between host pages and plugin pages are full navigations
(`hx-boost="false"`): the console's Open link is one, and so must be a
plugin's links back to the host. A plugin page that shows settings keeps out
of the htmx history cache with `hx-history="false"`.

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

The host Content Security Policy applies unchanged: scripts, styles, images
and fonts from the host origin only (`/assets` or the plugin base path), no
inline script or style, and `frame-ancestors 'none'`, so plugin pages are
full navigations, never frames.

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

A platform plugin never serves a tenant host, and a tenant plugin never the
base host. The plugin receives the path with its declared prefix, such as
`/pricing/annual`, and `X-Plugin-Base-Path` is `/` for a direct claim or
`/p/<plugin>/`. Public routes stay served in managed mode: only the platform
console is standalone.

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
  decides. Principal and member routes come with role grants and are refused
  until then.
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
plugins you
would trust as code running as that account. The host authenticates the gRPC
connection (mutual TLS) and binds each Host service call to the plugin that
makes it; the processes are not isolated from one another. Only the operator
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
