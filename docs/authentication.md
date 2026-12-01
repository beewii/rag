# Authentication

The application is always an OpenID Connect client. Provider identities are
global and tenant accounts stay tenant-scoped: one principal may be linked to
several pre-provisioned accounts without weakening row-level security.

`RAG_BASE_URL` is the shared public application origin, for example
`https://monapp.fr`. It serves ordinary application pages and the provider
callbacks; no separate `auth.` hostname exists.

## Providers and callbacks

Production permits only the generic OIDC provider. Register exactly:

```text
https://monapp.fr/oidc/callback
```

GitHub and direct Google are development-only and use:

```text
http://localhost:8080/oauth/github/callback
http://localhost:8080/oidc/google/callback
```

Generic OIDC scopes default to `openid profile email`. The claim named by
`RAG_AUTH_OIDC_PLATFORM_PERMISSIONS_CLAIM` must be an array of strings.
Only the exact value `admin:platform` is interpreted; its absence clears the
local platform role on the next successful login. Every session reads the
current principal row, so that revocation also affects existing sessions.

In development only, a verified provider email equal to
`RAG_DEV_PLATFORM_ADMIN_EMAIL` receives `admin:platform`. This bridge does
not create or join a tenant account.

## Browser flow

1. The initiating host creates an authentication request containing its
   normalized hostname, an optional tenant ID, a provider ID, and a hash of a
   host-only browser binding.
2. The browser reaches the invisible `GET /oidc/continue` bridge on
   `RAG_BASE_URL`. It atomically consumes the start token, generates state,
   nonce, PKCE, and a second host-only browser binding, then immediately
   redirects to the configured provider.
3. The fixed callback verifies the provider response and resolves the global
   principal. A verified email links every matching pre-provisioned account.
4. A short, single-use handoff sends the browser back to `/auth/complete` on
   the initiating host.
5. `/auth/complete` consumes the browser-bound handoff and creates a session
   bound to that exact hostname.

The same handoff is used when the initiating host already is the base origin.
Only hashes of random start, state, binding, handoff, and session values are
stored. Access tokens and raw ID tokens are never persisted.

The start token is single-use. Reloading or returning to `/oidc/continue`
after its successful consumption returns `400 Bad Request`; the person must
restart at `/sign-in`. The bridge response is never cached and renders no
intermediate page.

## Principals, accounts, and tenant selection

`principals` contains only an ID, optional normalized verified email, optional opaque platform
role, and timestamps. `external_identities` is unique by `(issuer, subject)`.
`users` remains the tenant-scoped account. It normally links to a principal
after a provider returns a verified matching email. During standalone tenant
creation, a first-owner email matching the authenticated platform principal's
already verified email is linked immediately in the creation transaction. A
different invited-owner email remains unlinked until that person authenticates
with a verified match.

An unknown identity is accepted without a tenant account only when it has
`admin:platform` in standalone mode. A tenant target from a tenant domain must
match an active linked account. On the base origin, the callback selects an
active tenant automatically only when there is exactly one. Otherwise the user
chooses through:

```text
GET  /tenants
POST /tenants/{tenantID}/select
```

Changing the selected tenant does not contact the provider again. A suspended
selected account or tenant returns the base-origin session to the selector. On
a tenant domain, the resolved hostname determines the tenant and overrides any
base-origin selection.

## Session isolation

The browser cookie contains one opaque token. The server row contains the
principal, exact hostname, optional active tenant, provider, and expiration.
A token copied between the base origin, a tenant subdomain, and a custom domain
does not resolve because the hostname is part of every session lookup. Cookies
remain host-only, `HttpOnly`, `SameSite=Lax`, and `Secure` with the `__Host-`
prefix in production.

PostgreSQL RLS remains forced on tenant accounts, organizations, memberships,
and tenant audit events. Principals, external identities, authentication
requests, handoffs, sessions, platform events, and the identifier-only
operational outbox are global. Security-definer account-resolution functions
have fixed search paths, are not executable by `PUBLIC`, and return no
organization data. They run as the migration owner without a tenant context;
owner-only policies on accounts allow exactly that case to read and relink
accounts across tenants, never to insert or delete them.

## Deployment modes

`RAG_DEPLOYMENT_MODE` defaults to `standalone` for local development:

- `standalone` defaults all resources to local ownership and permits an optional
  mTLS provisioning listener for reads before adoption;
- `managed` requires the mTLS listener and defaults resources to control-plane
  ownership.

`RAG_RESOURCE_OWNERSHIP` overrides individual types. Local administration
exposes `/platform` to `admin:platform` when any tenancy resource other than
teams, team memberships and webhook subscriptions is local
(or the mode is standalone). Each mutation checks its resource ownership;
tenant bootstrap requires all five participating resource families to be local.
The authentication service's `Standalone` dependency follows this local
administration decision, allowing a verified platform administrator to sign in
without a tenant account. It never grants implicit tenant access. See
[Adoption](provisioning-adoption.md) for the coordinated restart procedure.

Managed deployments use separate OIDC clients, secrets, and audiences for the
application and control plane. User sessions never authorize provisioning;
the provisioning listener still requires TLS 1.3 mutual authentication and an
allowed client URI SAN.

Tenant access still requires a pre-provisioned account. With local administration, `admin:platform` authorizes the platform journey
but grants no tenant or organization role. If that principal is also named as
the first owner by matching verified email, the newly created account carries
the independent `tenant:owner` and `org:owner` roles and is immediately visible
to the current principal's tenant selector. The access email remains queued.

The managed member PUT accepts an optional explicit provider identity, with
verified-email matching as the default. The control plane must finish
provisioning before redirecting or emailing the person. The application never
queues an access email for provisioning API writes.

For an account without an explicit identity, changing its normalized email
through provisioning detaches its current
principal atomically with the account update and audit fact. This revokes the
old principal's access to that account, including from existing sessions and
handoffs issued before the change. On the base origin, a session whose selected
account was detached returns to the tenant selector. Other linked accounts and
the global principal remain intact. Session and handoff rows are not deleted;
authorization always resolves the current account link.

The account keeps its ID, roles and organization memberships. The new email
does not automatically attach an existing principal: a subsequent provider
sign-in must prove a verified matching email. An identical normalized email,
including a case or whitespace-only input change, preserves the link. Failed
conditional writes, owner checks and journal writes leave the old link intact.
The last-owner guard continues to count active owner accounts, including those
awaiting their first verified-email attachment.

## Explicit provisioned identities

A member PUT may include `"identity":{"issuer":"https://issuer.example/","subject":"subject"}`.
The authorized mTLS control plane asserts the link to that global person. This
is an additional trust path: no provider-verified email is required to create
the link, but browser authentication still requires a valid provider response
for that exact issuer and subject. The member UUID remains the resource key.
The instance does not contact the supplied issuer during provisioning.

Issuer is an exact HTTPS URL without credentials, query or fragment (maximum
2048 UTF-8 bytes). Subject is an exact, nonblank string of at most 255 UTF-8
bytes without ASCII control characters. Neither value is trimmed or folded;
issuer trailing slashes and subject case remain significant. The configured
provider must issue this exact identity for the person to sign in.

An unknown identity creates a principal with no verified email. The member's
contact email never becomes proof of identity and never merges existing
principals. A known identity reuses its principal across tenants. First sign-in
works with an absent, unverified or different email claim. A verified email
claim may then populate the principal's email; if another principal already
owns that email, sign-in fails without merging people. Resolve such conflicts
operationally; provisioning does not rewrite global verified emails.

Each principal has at most one account per tenant, including suspended accounts.
An existing link to another principal returns `409 identity_conflict`, even if
the PUT also changes email. A second account for the same principal in a tenant
returns `409 principal_conflict`. No conflicting request changes account fields,
identity rows, timestamps or audit. Responses do not identify the conflicting
account. Adding an already-known identity to its own linked account is allowed.

The declared identity is part of PUT, GET and list representations, ETags and
the effective-change decision. Sign-in does not change it. Publication and
webhook events still contain only resource identifiers and ETags. Repeating the
same PUT is a no-op. With the explicit identity retained, changing contact email
keeps the link. Omitting identity removes the declaration and detaches the
principal, even if email is unchanged; a later verified-email sign-in may
reattach the account. Explicit `identity: null`, incomplete objects and unknown
fields are rejected. Clients must retain the identity on full replacement PUTs.

Verified-email attachment skips explicitly declared accounts and skips a tenant
where the principal already has an account. Changing an IdP email therefore
cannot silently acquire another account in the same tenant.

Migration `000012_provisioned_identities` adds declared identities, permits
email-less principals, and enforces `(tenant_id, principal_id)` uniqueness.
It refuses existing duplicate bindings; choose the correct account and detach
the others through an operator-controlled procedure before retrying migration.
It grants the provisioner only execution of a narrow identity creation function,
not unrestricted writes to principals or external identities. The public role
cannot call that function. Identity creation, linking and audit commit together.

Stop provisioning and sign-ins while applying the migration and replacing all
replicas. Older writers and email-attachment code do not enforce these rules.
Rollback refuses any principal still lacking a verified email; resolve or remove
such principals first through an operator-controlled procedure. Never invent
an email to bypass that check. Once possible, rollback drops declared identity
metadata and the uniqueness index while retaining existing principal links.
Back up the declarations before rollback.

## OIDC back-channel logout

Register `RAG_BASE_URL` plus `/oidc/backchannel-logout` as the generic
OIDC client's `backchannel_logout_uri`, with
`backchannel_logout_session_required=false`. The provider must send `sub`;
`sid` alone is unsupported. Development Google uses
`/oidc/google/backchannel-logout`. Direct GitHub OAuth does not support this
protocol. No new environment variables or dependencies are required.

The endpoint follows [OpenID Connect Back-Channel Logout 1.0, errata set 1](https://openid.net/specs/openid-connect-backchannel-1_0.html).
It accepts a server-to-server POST with `application/x-www-form-urlencoded`
and exactly one body `logout_token` (at most 16 KiB, form at most 32 KiB).
Unknown form fields are ignored. It requires no browser cookie, but uses the
common security, body-limit, request-ID, logging and cross-origin middleware,
and shares the base-origin authentication rate budget. Cross-origin browser
requests remain rejected; providers send no browser Origin/Fetch headers.

Validation checks the configured issuer and signing keys, signature algorithm,
sole client audience, optional authorized party, required `iat`, `exp`, `jti`
and `sub`, the logout event object, and the absence of `nonce` (even null or
empty). The local acceptance profile allows an issued-at age of five minutes,
up to one minute of future clock skew, a lifetime of at most five minutes,
and no expiration grace. Configure the provider accordingly and synchronize
application/database clocks. A `sid` accompanying `sub` does not narrow scope.

A valid request revokes all of the principal's application sessions across
hosts, tenants and providers, plus pending handoffs. It preserves accounts,
roles and organization memberships. Requests already authorized may finish;
subsequent session lookups fail. Browser cookies cannot be cleared by this
server-to-server request and expire or are replaced through normal sign-in.

Revocation, its replay guard and the principal's logout timestamp commit
atomically. Handoff creation/completion lock the same principal. Completing a
handoff consumes it and creates its host session in one transaction. Callbacks
from authentication requests started before revocation cannot issue a new
handoff; restart sign-in. Fresh authentication after revocation works normally.
Only the global-principal path ships; obsolete tenant-identity SQL is isolated
in historical migration test helpers.

Success returns 200, including an unknown identity or already logged-out
principal. Invalid or replayed tokens return 400, an unconfigured provider 404,
rate exhaustion 429 and storage failures 500 for retry. Replay keys are SHA-256
digests of `(issuer, jti)` stored until expiry; no JWT, subject or raw jti is
persisted there or logged. Replaying a token cannot revoke a later session.
Both worker modes purge expired guards at startup and hourly. The webhook
worker can execute only the bounded purge function, not read replay rows.
An unavailable worker delays deletion without allowing replay.

Apply migration `000013_backchannel_logout`, then deploy all server and worker
replicas with sign-ins paused before enabling the IdP's back-channel URI.
Existing sessions survive the upgrade. Older binaries do not serialize session
creation with logout, so mixed replicas cannot guarantee revocation. For
rollback, disable provider delivery, stop sign-ins/workers, replace all binaries
and roll back the migration. Rollback discards replay guards and logout
watermarks, preserving sessions and accounts; it removes the new guarantees.
When re-enabling after rollback/reapply, wait for the five-minute token lifetime
plus one-minute skew window before accepting logout traffic.

## Delegated access tokens

The retrieval API and the MCP server, decided in the
[epic 8 review](implementation/08-exposure.md#member-resolution) and built by
#52 and #53, authenticate a member with a bearer access token instead of a
session. Only the generic OpenID Connect provider verifies it
(`oidc.Provider.VerifyAccessToken`): a signed JWT from the configured issuer,
with the signature algorithms of its ID tokens, an `exp` not past, a subject
of 1 to 255 bytes, and an audience that contains `RAG_API_AUDIENCE` (default
`rag`), several audiences included; the platform permissions claim is never
read. `authservice.APIMembers` then resolves the account through
`UserStore.ResolveAPIMember`, with the identity rules of the provider
callback, verified-email attachment in every tenant included, in one
transaction that never touches the platform role, records no sign-in time,
creates no session, requires the active account and organization membership
of the tenant of the host, and rolls back on any refusal. The token is never
stored or logged. Browser ID token verification is unchanged: the ID token
names this client among its audiences and, when it names others, as its
authorized party.

## Rollout compatibility

Deploy replicas running this flow together, or briefly stop new sign-ins while
replacing them. The former `POST /oidc/continue` endpoint now returns
`405 Method Not Allowed`, so its removed intermediate form cannot complete on a
new replica. Provider callbacks, cookies, stored payloads, and configuration
are unchanged.

## Resource deletion

Scheduled member or tenant deletion sets the existing disabled timestamp as well
as deleted state, so ordinary account/host resolution denies access. Other tenant
accounts of the same principal survive. Tenant purge removes scoped auth requests,
handoffs and tenant-host sessions, and clears base-origin active selections. Member
purge preserves shared principals; existing orphan retention handles those no
longer linked anywhere and without a platform role. See
[Resource lifecycle](resource-lifecycle.md) for cache and in-flight boundaries.
