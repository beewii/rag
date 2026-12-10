# Extension recipes

These recipes describe decisions to make, not premature code. RAG chooses
each one according to its users, risk, and operating model when a slice needs
it. [Product vision](../concepts/product-vision.md) records the decisions already made.

## Authentication

Sign-in, sessions, and identity mapping are already decided: RAG
supports direct GitHub, Google, and generic OpenID Connect providers, described
in [Authentication](../reference/authentication.md). What is left open:

1. The managed control plane may assert an explicit `(issuer, subject)` on a
   member, or leave verified-email matching as the default. Document who may
   perform these privileged writes. Browser sign-in never creates organization
   access. See Authentication for conflicts and identity removal semantics.
2. Removal at the provider revokes sessions only when the provider sends an
   OIDC back-channel logout; otherwise they expire. Register the back-channel
   URI when that delay matters.
3. Configure only providers the product needs. `external_identities` allows
   several verified links per global principal. Production permits generic
   OIDC only; direct GitHub and Google adapters are development conveniences.
4. Extend roles the way the two existing axes were added: a closed enum plus
   the enumerable role catalogue in `internal/core/tenancy/domain`, used by both `Permits` and
   provisioning discovery, and callers that ask for a permission rather than
   a role name. An explicit check is clearer than a
   speculative RBAC engine.
5. Keep `http.CrossOriginProtection`; authentication does not replace protection
   for state-changing requests.
6. Add tests for session fixation, sign-out, expiration, and access control.

## Extend tenancy

RAG defines a tenant as the customer/isolation boundary and an
organization as a workspace. Accounts belong to tenants and memberships grant
organization entry. Extend that model deliberately:

1. Put every business row under `tenant_id`; organization-owned data also gets
   `organization_id` and a composite foreign key.
2. Run every tenant-scoped store operation through the transaction-local RLS
   helper, including reads and maintenance queries.
3. Keep the two authorization axes separate. A tenant role supervises the tenant
   and never opens an organization; an organization role works inside one
   organization and never supervises the tenant.
4. Add custom-domain ownership proof before customer self-service; storing a
   domain alone does not prove control.
5. Configure export, suspension and deletion retention through the
   [resource lifecycle](../operations/resource-lifecycle.md). Product adapters must participate
   in the write barrier, export their descendants and supply transactional cleanup
   through the migration-owned purge hook before parent deletion is enabled.

Do not derive tenant context from a path/query parameter or unverified host.
Resolve the normalized hostname through `tenant_domains`, then resolve the
organization and membership independently.

## Email and jobs

Mailpit is available in the development stack. The only email RAG sends is
the informational access email, through `internal/adapter/driven/smtp` and the
access-email outbox. A slice that must send another message can reuse that
adapter and queue its intent in the same transaction as the business write.

The `worker` command already runs synchronization, indexing, purge and
delivery loops. Add a loop only when a durable business effect must be
deferred: keep PostgreSQL as the source of truth with an outbox when task
creation must be atomic with a business transaction, and do not add a generic
jobs API.

See [Compose background jobs](background-jobs.md) for Asynq and PostgreSQL
recipes, idempotency, incident recovery, and the worker lifecycle.

## Localization

Languages are catalogs in `internal/i18n/locales`; adding one is a new file,
see [Localization](../concepts/localization.md). A signed-in person's choice is
stored on the account and carried as the member `locale` of App Covenant
`0.1.0-draft.3`; that page describes the resolution order and how a control plane adopts a local choice.
What is left open: dates and numbers. Format them through the request printer
or a per-language layout key rather than `time.Format` with a fixed layout when
a product page shows them to people.

## Plugins

A plugin adds behavior without a core change; see [Plugins](plugins.md) for
the contract. To bundle one, add `plugins/<name>/main.go` as `package main`:
call `pluginsdk.Serve`, or `pluginsdk.ServeWithUI` with an `http.Handler` for
pages. `plugins/example` is the model for pages: it imports the SDK only,
embeds its own `locales/<tag>.json` catalogs for every host language, loads
them with `pluginsdk.LoadCatalogs`, translates in the language of
`pluginsdk.Request.Locale`, renders templ components like the host (full
document, or fragment for an `HX-Request`), posts forms to `Request.BasePath`
and redirects after a write. Its descriptor names it and declares its
manifest; the console lists it under `/admin/plugins` with that display name
and description, and `make plugins` builds it. Plugin settings go through the
`HostClient`, never through the database.

A connector for another document system is a
[connector plugin](plugins.md#connector-plugins) when the system needs its own
account setup, such as an interactive sign-in, or ships outside RAG's release
cycle; it is a driven adapter beside `s3` and `smb`, with a new provider
value, when RAG should hold its credential and dial it through the network
policy of `netguard`.

## Observability

RAG provides `slog` logs, request IDs, and two health checks.
Before adding a platform:

1. define the operational questions it must answer;
2. add a few RED metrics (rate, errors, duration) at useful boundaries;
3. propagate trace and request IDs without personal data;
4. instrument PostgreSQL and external calls before local functions;
5. define cardinality budgets, sampling, and retention;
6. connect alerts and service objectives to a clear human action.

OpenTelemetry becomes useful when several processes or services must be
correlated.
