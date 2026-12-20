// Package httpadapter is the driving adapter for HTTP routes, middleware and
// templ views.
//
// The base-origin OIDC continuation is an intentionally bodyless, non-cacheable
// redirect that consumes the start token in one request. The shared layout
// boosts every internal navigation and form submission with HTMX (hx-boost).
// Handlers bound their input, run with the request context and render templ
// components. The middleware chain (security
// headers, request ID, panic recovery, logging, body limit, cross-origin
// protection) applies to all routes and must not be bypassed for new ones.
//
// Sign-in routes share an in-process rate limiter keyed by tenant and client.
// The client is the socket peer, or, when that peer is a configured trusted
// proxy, the rightmost X-Forwarded-For entry outside the trusted prefixes.
// Forwarding headers from any other peer are ignored.
//
// Host dispatch runs before authentication. The configured base URL is the
// shared application and provider-callback origin; provisioned active domains
// are tenant hosts. Every origin consumes a browser-bound handoff and creates a
// session bound to its exact hostname. Production cookies use the __Host-
// prefix. Hostname resolution is memoized for a short
// configured window, unknown hostnames included, so dispatch does not cost one
// query per request.
// Use cases are orchestrated by the auth core context through the narrow
// authenticator contract.
//
// Authorization runs after authentication and asks for a permission, never for
// a role name. requirePermission gates tenant-scoped console routes from the
// role carried by the session identity; requireOrganizationPermission resolves
// the organization through the same membership-scoped lookup every
// organization route uses, so a tenant owner without a membership gets the
// ordinary 404 rather than an exception. requireConsoleWrites sits between
// authentication and the permission check and refuses writes for the specific
// resource owned by an external control plane; console reads and the audit
// trail are never gated. The tenancy service re-checks each permission before
// it touches the store, so these wrappers are the route's contract, not the
// only barrier.
//
// The audit view renders an account or provisioning URI actor in full documents
// and HTMX fragments. Local mutation actors carry the middleware request ID.
//
// Local administration additionally mounts /platform for the current global
// admin:platform permission. Tenant/domain mutations check their own resource;
// bootstrap requires all five resource families to be local. Views hide forms
// using the same policy as the corresponding route, including HTMX fragments.
//
// GET /admin/plugins lists the loaded tenant plugins for manage_plugins, also
// when Options.Plugins is nil, so the console link never fails; a platform
// plugin is invisible there and is 404 under /plugins/. Each title and
// description is the descriptor's display name (or the plugin name) and
// description, escaped: the one UI text not from a catalog, since a plugin
// ships its own catalogs. A plugin opens from the list only when it declares
// an administration route at / that the viewer is granted and is active for
// the tenant. POST /admin/plugins enables or disables an offered tenant
// plugin (409 when no longer offered or the tenant is pending deletion, 502
// when its enable hook fails). It enables only a plugin loaded by this
// replica, but disables any, which another replica may still serve; POST
// /platform/plugins, standalone only behind
// requirePlatform, replaces the offer of a tenant plugin from the revision the
// page showed (409 on a stale one). Options.PluginActivation serves both;
// without it no tenant plugin is active. A tenant plugin that is not active
// for the tenant of the request is 404 on its signed-in and public tenant
// mounts before it is resolved (503 when the activations cannot be read), and
// its navigation entries and console link are hidden. Its public routes on
// the base host name no tenant, so no activation decides there.
//
// With Options.PluginSlots, the organization home renders the tenant.home
// slot for every member, and GET /admin the tenant.console.overview slot,
// of every loaded tenant plugin that declares it and is active for the
// tenant, read on the request, when the viewer is granted its permission,
// if any, with the roles of a member page or of the tenant console. The
// plugins answer concurrently under Options.PluginSlotTimeout; a failure, a
// timeout or an empty answer leaves that plugin out and the page at 200. The
// HTML is inserted as is, in plugin name order, under the host Content
// Security Policy. With Options.PluginEvents, /platform/plugins shows the
// delivery of each plugin with event types: the last delivery, the event it
// retries, its failed events and any history lost; a failed read says so
// and keeps the page.
//
// When Options.Plugins is set, four signed-in mounts forward any method to a
// plugin UI, inside every global middleware: /plugins/{plugin}/
// (administration routes of a tenant plugin, behind manage_plugins, with the
// tenant role), /o/{organizationSlug}/plugins/{plugin}/ (member routes of a
// tenant plugin, behind the organization membership, with the tenant and
// organization roles), /platform/plugins/{plugin}/ (administration routes of
// a platform plugin, behind requirePlatform) and /me/plugins/{plugin}/ on the
// base host (principal routes of a platform plugin, behind sign-in, stating
// the principal only); admin:platform counts on the last two in standalone
// mode. The body is read first so the 1 MiB limit answers 413 before the
// plugin sees anything. Against the manifest of the process that serves the
// target, the most specific route covering the decoded path must have the
// mount's access (404 otherwise, as for a path with an escaped slash or a dot
// segment), and its permission must be granted: the grants of the viewer's
// roles, read on every request, count only for the permissions the live
// process declares (403 otherwise, 503 when they cannot be read). These
// permissions are sent in X-Plugin-Permissions. The proxy replaces every
// X-Plugin-* header with the host's own (identity of the mount, locale, base
// path, request ID, source URL, theme, permissions, UI token), never forwards
// Cookie or Authorization, drops Set-Cookie, the security and cache headers
// of the response (plugin pages are no-store), skips 1xx responses, and
// confines Location and the HTMX navigation headers under the base path,
// except a Location or HX-Redirect on an https origin the plugin declares.
// Unknown or headless plugins, and plugins of another scope, are 404,
// unavailable ones 503, failures 502; the scope is checked on the process
// that serves the target. These answers are no-store notice pages or
// fragments that vary with HX-Request, and a boosted GET also gets
// HX-Redirect to the same URL, so the notice loads as a full page even in a
// plugin document.
//
// A route without FullDocument answers its content, which the host reads up
// to 4 MiB (502 beyond, or for content that is not UTF-8) and renders in the
// shell of the mount: the application shell with its plugin navigation on a
// tenant host, the header of the platform pages on the base host. A
// navigation gets the document, an HTMX navigation (boosted or a history
// restore) the fragment, and the plugin's own HTMX requests its content as
// is; a redirect, an empty, partial or reset answer, an attachment or one that
// is not HTML passes unchanged, and the request goes without Range.
// The framed page of a plugin with redirect origins adds them to form-action,
// renders hx-boost="false", and answers a boosted GET with HX-Redirect so the
// document that carries its policy loads. The shells list the navigation
// entries of the manifests whose route and own permission the viewer is
// granted, in the page language with an English fallback, a link to a
// FullDocument route unboosted; a link opens nothing by itself. The base host
// has no shell: the frames, /platform for administration routes and /tenants
// for principal routes list the entries of platform plugins.
//
// When Options.Standalone and Options.PlatformPlugins are both set (the
// composition root sets PlatformPlugins in standalone mode only), the base
// host serves GET /platform/plugins, every plugin with its manifest, linked
// from /platform, and the /platform/plugins/{plugin}/ mount, both behind
// requirePlatform. A platform page carries the principal ID and the platform
// role instead of the tenant and user headers.
//
// Public plugin routes are mounted at NewHandler time from the manifests the
// plugin host lists, after every host route and before the not-found
// fallbacks. Only anonymous routes of plugins with a UI are public. A
// platform plugin claims the base root (exact) and first-level base paths
// directly; every other route is /p/<plugin><prefix>, on the host its
// declaration names: a tenant host or the base host for a tenant plugin, the
// base host for a platform one, which never serves a tenant host. A direct claim whose first segment is reserved
// (reservedPluginPaths, /api included) or starts a base-mux pattern (routeMux
// records the first segment of every host pattern) is refused, and two
// plugins claiming one path on one host are both refused; each refusal is a
// warning. A plugin owning the base root replaces the home page there: the
// base-host notices link home without boosting, and the signed-in landing
// (landingPath) moves to GET /home, which sign-in, tenant selection and the
// workspace links use on the base host. A refused plugin redirect is logged
// with its origin only. A public
// route goes through a rate limiter of the sign-in kind with buckets of its
// own, refuses a service worker script on a direct mount and a path still
// escaped once decoded (a literal unclean path gets the mux's 307 to its
// canonical path first), answers its own refusals no-store, a boosted GET
// among them also with HX-Redirect, states no user (the tenant ID only, on a
// tenant host), keeps the plugin Cache-Control (no-store by default) and
// varies with HX-Request; it is served only while the process behind the
// target still declares the path anonymous, the most specific declared prefix
// deciding. Route changes take effect at the next start. Console pages stay
// no-store.
//
// When Options.Teams is set, /o/{organizationSlug}/teams routes require the
// manage_teams organization permission. Team and team-membership writes follow
// their own ownership keys, so one may stay writable while the other is managed.
//
// When Options.Sources is set, /o/{organizationSlug}/sources routes require the
// manage_sources organization permission, reads and confirmations included,
// and never the console write gate: sources are local in every mode. They
// accept URL-encoded forms only, so no route reads a file. Adding a source
// validates the location and the credential before any write, declares the
// source, attaches its credential, and tests it on request; a source whose
// credential failed to attach is completed from its page. Credential fields
// are always rendered empty, and no view state holds a credential. The edit
// and credential forms carry the version of the source they were rendered
// from, with full precision, so a stale form is a conflict; a refused edit
// keeps the typed values with that version. State changes and removal carry
// no version, as their use cases take none. Errors of the sources context are
// shown as message keys, never as their English text, and logged with
// identifiers only. Removal goes through a confirmation page.
// When Options.Sync is set too, the Catalog and Sync runs screens of a source
// and its Synchronize now action sit below it, under the same permission.
// They show classified run reasons only, and page forward by the UUID of the
// last row, starting again from the first page when that row is gone.
// The Catalog screen gives each document its extraction outcome in words:
// the state, the reason of an unsupported or failed one, and an OCR badge
// whose meaning a screen reader announces in full; it offers no retry.
// When Options.Indexing is set too, /o/{organizationSlug}/indexing is the
// Indexing screen, under the same permission and in the Knowledge
// navigation: the totals of the served profile, the progress of a profile
// being built, the failed documents with their classified reason, paged by
// path, and two actions, retry the failed documents and reindex the
// organization, each through a confirmation page that works without
// JavaScript. While work runs, the progress region, role status and polite,
// with no control inside, is refreshed in place every five seconds from
// /indexing/progress, which answers 286 to stop the refresh once the work is
// done and no build waits for its switch. Each refresh also replaces, out of band and outside the region, the
// actions and the failures of the page shown, whose stable identifiers let
// htmx give the focus back to the control that had it.
//
// When Options.Collections is set, /o/{organizationSlug}/collections routes
// require the manage_collections organization permission, reads and
// confirmations included, and never the console write gate: collections are
// local in every mode, and the permission opens no content. They accept
// URL-encoded forms only. The edit form carries the version of the
// collection it was rendered from, with full precision, so a stale form is a
// conflict; a refused edit keeps the typed values with that version, and a
// conflict on the current version is a name already taken. Removal goes
// through a confirmation page and carries no version.
// The Collection documents screen, under .../collections/{id}/documents,
// lists the linked documents and removes a selection; .../documents/add
// lists the candidates, filtered by source and by a text, and adds a
// selection. Both show catalog metadata only, page by path with a cursor
// that starts again from the first page once it is gone, and refuse more
// than collections/domain.MaxSelection entries per change. A change
// redirects with its count, which the next page announces. Checkboxes are
// native inputs: the shadcn-templ checkbox hides its input with an inline
// style the content security policy refuses. The Collection access screen,
// under .../collections/{id}/access, lists the members and teams a
// collection is granted to, with their suspension, grants one more from a
// select that names its kind and identifier, and revokes one per row. A
// change redirects with its outcome, which the next page announces.
//
// When Options.API is set, every /api/ path goes to the retrieval API, a
// separate driving adapter, inside the common middleware: dispatch passes it
// the tenant of an active tenant host, or none on the base origin and a host
// that names no tenant, and no session, CSRF token or web route applies.
// apiNoStore marks every /api/ response, a refusal of the cross-origin
// protection included, Cache-Control: no-store.
//
// When Options.Search is set, GET /o/{organizationSlug}/search serves the
// Search screen to every member of the organization: requireOrganizationMember
// resolves the organization as the permission wrappers do, with no
// permission, since the screen shows only what the member may read. Its
// navigation item follows the service alone. A form with nothing to search
// by shows the introduction; otherwise catalog results page by cursor and
// keyword results come unpaged, with their snippets split on their match
// spans and rendered through templ escaping, each match in a <mark>. Date
// fields are whole days in UTC. An invalid search answers 400, a readable
// set above the bound 422 with the collections to narrow by, an unreadable
// collection 404, and anything else 500, logged with identifiers and a
// classification only, never keywords, a name, a path or a snippet.
//
// Application-owned components belong in a dedicated subpackage of this
// adapter. shadcn-templ primitives are imported directly from
// github.com/axadrn/shadcn-templ/v2/components and composed in views. The
// shared layout renders the module's components.Scripts once, which loads the
// bundle make assets builds into assets/js. Theme changes belong in
// assets/css/globals.css and assets/css/beewii.css.
//
// Pages of one organization and the pages of the tenant console render inside
// components/appshell, from the *Main component, so a full document and an
// HTMX fragment carry the same shell. organizationShell fills it per request:
// the navigation lists only the routes the viewer may open, with the
// permissions their wrappers check, and marks those the control plane owns;
// tenantShell keeps on the tenant console the navigation of the
// organization the viewer works in, the last one opened (the organization
// cookie, resolved again through the membership lookup) or the first one
// accessible, so moving to the console changes no link; without a
// membership it is the tenant group alone. The switcher lists RAG, Chat
// and Console when Options.ChatURL and Options.ConsoleURL name them, the
// others opening in a new tab, then the organizations the viewer can access;
// the account menu holds the theme and language switches, the organizations,
// the tenant console when ConsoleURL is set, and the sign-out. Sign-in and the
// tenant and organization choosers keep a centered layout, with the same
// switches under it; the notices keep theirs.
//
// Options.SourceCodeURL is the AGPLv3 section 13 source offer. The shell
// renders it in its top bar from appshell.Props.SourceCodeHref; render places
// it in the context of every template with withSourceCodeURL, and
// sourceCodeLink renders it in the centered screens, the platform page, the
// notices, not found and the authentication failure. It never sits in layout:
// an HTMX fragment carries no layout, so a link held there would disappear
// after a boosted navigation. Each document and fragment therefore carries
// exactly one link; an empty URL renders none.
//
// The home of an organization (organizationMain) reads the screens the viewer
// may open, each with the permission of its own route: sources, indexing
// progress and collections for a manager, with the points that need an
// action, or the search and the readable collections for a reader. A part
// that fails to read is logged and left out, so the page never fails as a
// whole. A page whose writes the control plane owns shows a managed notice
// that links to Console instead of its forms.
//
// The color theme follows the operating system unless the browser chose one:
// POST /theme, open on every host without a session, stores light or dark in
// the theme cookie (__Host-theme outside development), clears it for system,
// and returns to a local path from return_to; withTheme passes the choice to
// the layout, which renders data-theme on the html element.
//
// The localize middleware sits in the common chain and resolves each request
// language once: the locale cookie written by POST /locale, then
// Accept-Language, then the configured default; requireAuth then serves a
// signed-in person in their account locale, the closest supported language to
// it, or the default without a close one. Signed in, POST /locale also writes
// the account locale through the auth context, whoever owns the member family;
// it is the one member field this adapter changes in a read-only console.
// Signed out, it sets the cookie only. Templates and handlers render
// copy only through t(ctx, key) with keys from internal/i18n; enum values are
// translated through the status., role. and email_status. key prefixes.
// POST /locale accepts only a supported canonical tag and redirects to a local
// path from return_to, never to another origin. The IdP-facing back-channel
// logout responses stay in English.
//
// Presentation-only validation stays in this adapter. Product rules and use
// case orchestration belong to their core context and are reached through
// narrow driving contracts only when a shared contract is useful.
// POST /oidc/backchannel-logout is base-origin only, without cookie auth but
// behind all common middleware and the authentication limiter. Its bounded form
// carries exactly one logout_token. Unknown fields are ignored; token data is
// never logged. Development Google has its own corresponding route.
// Deleted resources remain visible in administrative lists but cannot be
// reactivated. Documents and fragments hide existing mutation forms for them;
// persistence independently rejects stale submissions against frozen scopes.
package httpadapter
