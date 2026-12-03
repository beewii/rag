# Public host routing

Host dispatch happens before session authentication:

- the hostname in `RAG_BASE_URL` is the shared application and callback origin;
- an active `tenant_domains` row identifies a tenant host;
- malformed, unknown, suspended-tenant, and suspended-domain hosts receive the
  same 404 response;
- health and assets remain globally reachable.

Resolutions are memoized for `RAG_TENANT_CACHE_TTL`, unknown hostnames
included, so a request flood cannot turn into one query per request. A
provisioning change becomes visible after at most that window.

## Tenant routes

Tenant routes:

| Route | Purpose |
|---|---|
| `GET /` | redirect to sign-in or the zero/one/many organization outcome |
| `GET /sign-in` | list configured instance-wide providers |
| `POST /sign-in/{provider}` | create a hostname-bound sign-in start |
| `GET /auth/complete` | consume a one-minute browser-bound handoff |
| `POST /sign-out` | delete the tenant session and optionally end the provider session |
| `POST /theme` | store the light or dark theme of the browser, or clear it for the system setting |
| `GET /organizations` | choose from active accessible organizations |
| `GET /o/{organizationSlug}/` | organization home: overview for a manager, search and readable collections for a reader |
| `GET` and `POST /o/{organizationSlug}/members` | organization member list and changes, for `org:owner` and `org:admin` |
| `GET` and `POST /o/{organizationSlug}/teams`, `/teams/{teamSlug}`, plus `POST .../status`, `.../delete`, `.../members` and `.../members/{userID}/delete` | flat teams of organization members, for `org:owner` and `org:admin` |
| `GET` and `POST /o/{organizationSlug}/sources`, `GET .../sources/new`, `GET` and `POST .../sources/{sourceID}`, plus `POST .../credential`, `.../test`, `.../status`, and `GET` and `POST .../delete` | sources of the organization: declare, test, edit, replace the credential, disable, remove, for `org:owner` and `org:admin` |
| `GET /admin` | tenant console: organizations, for `tenant:owner` |
| `GET` and `POST /admin/organizations` and `/admin/organizations/{organizationSlug}/status` | create and suspend organizations |
| `GET` and `POST /admin/organizations/{organizationSlug}/members` | supervise one organization's memberships |
| `GET` and `POST /admin/accounts`, plus `POST /admin/accounts/{userID}/status` and `/role` | pre-provision accounts, lifecycle, and tenant role |
| `GET /admin/audit` | append-only tenancy audit trail |

## Tenant console and organization access

The tenant console never reads an organization's contents. `GET /o/{slug}/`
requires an active membership, so a `tenant:owner` without one gets the same
404 as anybody else; granting itself a membership is how it gains access, and
that grant appears in the audit trail. The standalone bootstrap grants only the
first owner access to `Home`; because it is then the account's sole accessible
organization, `GET /` redirects directly to `/o/home/`. Standalone enables
console writes by default; managed defaults to control-plane writes and never
creates an implicit organization or membership. `RAG_RESOURCE_OWNERSHIP`
overrides ownership by resource type; reads and the audit trail remain available.

## Teams

Teams group members of one organization. They are flat, carry no roles and
grant no access by themselves; `manage_teams` (held by `org:owner` and
`org:admin`) manages them. A team membership requires the account's
organization membership in the same organization, whatever its status, and
removing that membership removes the account from its teams with one
`team_membership.deleted` fact per team. Suspension never cascades. A team can
be deleted only once it has no members. The `team` and `team_membership`
ownership keys are independent; neither enables platform administration.

## Sources

Sources connect an organization to external document systems. They are local
to RAG in both modes, and `manage_sources` (held by `org:owner` and
`org:admin`) manages them; a member sees no source configuration. The sources
context checks no permission itself: the HTTP adapter does, before any use
case. No source route takes the console write gate, so `RAG_RESOURCE_OWNERSHIP`
never makes them read-only. Adding a source validates the location and the
credential before any write, then declares the source and attaches the
credential in two transactions, and tests the connection when asked: a
credential that fails to attach leaves a saved source whose page asks for it.
A credential is entered, replaced, never shown again, and no form accepts a
file. A connection test runs within the request, bounded by
`RAG_SOURCE_TEST_TIMEOUT`. Without `RAG_SOURCE_CREDENTIAL_KEY` the screens say
so and refuse to save or use a credential.

## Collections

Collections group the documents of an organization and are its unit of
access. Like sources they are local to RAG in both modes, and
`manage_collections` (held by `org:owner` and `org:admin`) manages them from
the Collections screens: create, rename, describe and, after a confirmation,
remove. The permission opens no content. No collection route takes the
console write gate. A name is unique within its organization without case;
an edit carries the version it was based on, so a stale form is a conflict.
The Collection documents screen lists the catalog entries a collection
holds and adds or removes up to 100 at a time, chosen among the entries of
the organization filtered by source or by a text its name or path contains.
A document leaves a collection when it is removed from it, when the
collection or its source is removed, or when it leaves the catalog; none of
these reindexes anything.
The Collection access screen grants a collection, for reading, to a member
or a team of its organization, and revokes it. A team grants nothing by
itself; a member reads a collection granted to them or to a team they
belong to, while the account, the membership, the organization and, for a
team grant, the team and the team membership are active. A suspension keeps
the grant, and removing the membership, the team or the collection removes
it. Every change takes effect on the next request. A search is filtered by
at most 20,000 readable documents, and a larger set is an error.

## Platform administration

An `admin:platform` may supply their own verified principal email as the first
owner during standalone tenant creation. That exact account is linked at
creation and appears immediately in `GET /tenants`; a different owner email
stays unlinked until a provider returns that verified email. Platform authority
alone still grants no tenant or organization access.

## Base origin

The base origin also serves `GET /tenants`, tenant selection, the invisible
`GET /oidc/continue` bridge, generic `GET /oidc/callback`, and the
development-only Google and GitHub callbacks. The bridge atomically consumes
the sign-in start, sets the base-origin browser binding, and immediately
redirects to the configured provider. When local administration is enabled, the base origin serves
`/platform` for tenant creation, domain/tenant suspension, and initial-email
status. Every initiating host, including the base origin, consumes its own
handoff and creates its own hostname-bound session. Redirect origins use
configuration, never raw `Host`.

## Interface

The interface follows the Apps BeeWii v2 design system: the theme in
`assets/css/beewii.css` comes from the same lineage as the one of beewii/console,
with self-hosted fonts and their SIL Open Font License texts in
`assets/fonts/`, and its light or dark roles follow the operating system
setting unless the viewer chooses a theme (`POST /theme`, kept in a cookie and
rendered as `data-theme`). Organization pages and the tenant console render
inside the application shell shared with Console and Chat
(`components/appshell`): the application switcher at the top of the side
navigation (RAG, then Chat and Console when `RAG_CHAT_URL` and
`RAG_CONSOLE_URL` name them, then the organizations), the navigation groups
the viewer may open with a lock on what the control plane owns, the account
menu at the bottom (appearance, language, organizations, tenant console,
sign-out), and a top bar with the breadcrumb, the search, and the source code
link. The organization
home shows a manager the figures of its sources, indexing and collections with
what needs an action, and a reader the search and the readable collections.
Sign-in and the tenant and organization choosers keep a centered layout.
Every page links to `RAG_SOURCE_URL`, the AGPLv3 section 13 source offer: the
shell in its top bar, the pages outside it (centered screens, platform,
notices, not found, authentication failure) in their own content, since an
HTMX fragment carries no layout.
Without JavaScript, a fallback navigation keeps every navigation destination,
the organization chooser, the switches, and the sign-out reachable. The content security policy refuses inline style
attributes, so the theme supplies the widths the sidebar primitive would set
in one.
