# Tenant, organization, and identity architecture

## Boundaries

A tenant is the customer, configuration, and PostgreSQL RLS boundary. An
organization is a workspace inside one tenant. A `users` row is an account in
one tenant; an `organization_memberships` row grants that account access to one
organization. A `teams` row groups members of one organization; a
`team_memberships` row requires the account's organization membership and
grants no access by itself. Teams are flat and carry no roles.

Authentication has a deliberately smaller global layer. A `principals` row
represents one provider-backed person and an `external_identities` row maps the
globally unique `(issuer, subject)`. A verified provider email attaches that
principal to matching pre-provisioned accounts. This allows tenant selection
without granting any cross-tenant business-data read.

The authorization axes remain independent:

- `tenant:owner` supervises accounts, organizations, and tenant audit metadata;
- `org:owner`, `org:admin`, and `org:member` control one organization; owners
  and admins hold `manage_teams` for its teams and `manage_sources` for its
  sources;
- `admin:platform` is a global opaque permission used by local
  `/platform` routes.

A platform administrator is not implicitly a tenant account. The actor may name
their own verified email as the first owner; the new tenant account is then
linked to that principal in the same transaction, so the tenant is available to
the current session without another provider authentication. `admin:platform`
itself still grants no tenant or organization access, and managed provisioning
does not use this bootstrap behavior.

## Host and session rules

`RAG_BASE_URL`, such as `https://monapp.fr`, is both the shared application
origin and the only production OIDC callback origin. Active rows in
`tenant_domains` identify additional tenant hosts. Unknown, malformed,
suspended-domain, and suspended-tenant hosts return the same 404.

Every sign-in starts on its target host, continues through `/oidc/continue` on
the base origin, and returns through a browser-bound one-time handoff to
`/auth/complete` on the target host. The continuation is an invisible GET that
atomically consumes its single-use start, sets the base-origin binding, and
redirects to the configured provider without rendering a page. The base origin
uses the same handoff.

The session cookie carries only an opaque token. Its server row stores the
principal, exact hostname, optional active tenant, provider, and expiry. The
base origin uses `active_tenant_id`; a tenant host uses its resolved tenant and
ignores the selection. A token copied to any other hostname fails lookup.

## RLS and global tables

RLS is enabled and forced on:

- `users`;
- `organizations`;
- `organization_memberships`;
- `teams`;
- `team_memberships`;
- `tenancy_events`.

Every operation on those tables runs in a transaction with transaction-local
`app.tenant_id`. Organization-owned foreign keys include the tenant ID so a
cross-tenant relationship cannot be stored.

The global tables are `principals`, `external_identities`, `auth_requests`,
`session_handoffs`, `sessions`, `platform_events`, and the operational
`access_email_outbox`, plus `provisioning_cursor_key`, `change_publication`, and
`change_publication_state`. Publication is populated only by restricted audit
triggers; the public role has no direct read/write grant. The provisioner reads
it behind the safe publication horizon. Both audit journals share one sequence;
older audit rows have no sequence and are not replayed. Tenant audit retains
exactly one account or URI actor. The principal account functions (listing,
resolution, verified-email attachment and orphan-principal deletion) are
`SECURITY DEFINER`, have `pg_catalog` search paths, are revoked from `PUBLIC`,
and touch account metadata for one supplied principal only. They return no
organization rows. They run without a tenant context, where owner-only
policies let the migration owner read and relink accounts across tenants
under forced RLS; with a tenant context the owner stays scoped to it.

## Deployment ownership

`RAG_DEPLOYMENT_MODE` supplies ownership defaults: standalone is local,
managed is control-plane owned. `RAG_RESOURCE_OWNERSHIP` overrides each
resource type. Standalone can open the mTLS listener for reads before adoption;
managed and any explicit control-plane ownership require it. Public mutations
accept only local ownership, provisioning mutations only control-plane ownership.
Reads remain available. `/platform` is mounted for local administration; tenant
bootstrap requires all five participating families to be local. Team and
webhook ownership never enable platform administration.

Workers drain access emails in both modes, including previously queued work.
Provisioning PUTs never enqueue onboarding email. Webhook delivery runs only
when subscriptions are control-plane owned. Ownership changes require stopping
all writers and restarting with one policy; SQL grants are not a mode boundary.
See [adoption and detachment](provisioning-adoption.md).

Application and control-plane user authentication may share an IdP, but they
must use separate OIDC clients, secrets, and audiences. Browser OIDC sessions
never authorize the provisioning listener, which accepts only TLS 1.3 client
certificates with one allowed URI SAN.

## Standalone lifecycle

The platform administrator creates a tenant, optional domain, and first
`tenant:owner` account atomically. The transaction also appends a global audit
event and queues `access_email.send.v1` with only tenant and account IDs. The
owner signs in with the verified invited email, creates organizations in
`/admin`, then pre-provisions more accounts through `POST /admin/accounts`.
Organization roles can be assigned before first login.

The email is informational and contains only a link to
`RAG_BASE_URL/sign-in`; there is no invitation token. `first_login_at`
distinguishes invited from accepted accounts.

## Migration boundary

Migration 000006 preserves tenant accounts, consolidates existing identity
links by normalized email and `(issuer, subject)`, and aborts on contradictory
email mappings. Old sessions, pending requests, and handoffs are deleted because
their tenant-scoped format cannot be upgraded to hostname binding safely.

Migration 000007 repairs the global identity UUID default and gives the
data-plane worker the outbox deletion privilege required by the documented
retention lifecycle.

Rollback of 000006 is destructive for new sessions, platform audit, and outbox
history. Schedule a maintenance window and stop old replicas before applying
it. Old and new binaries must not share the schema.

## Privacy consequence

The global principal creates intentional cross-tenant correlation and the
identifier-only outbox remains transient personal data. Purge and transparency
requirements are specified in
[the security and GDPR checklist](security-privacy-checklist.md); they must be
validated for the concrete controller, purpose, and jurisdiction before
production.
