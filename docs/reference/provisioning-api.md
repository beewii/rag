# Provisioning API

The common provisioning contract and independent harness live in
[App Covenant](https://github.com/beewii/app-covenant), a public repository in
the Beewii organization. The contract tests expect a checkout next to this
repository, `../app-covenant`, unless `COVENANT_DIR` names another one. See
[Testing](../development/testing.md#contract-tests).
Its `0.1.0-draft.3` contract remains a draft; supported capabilities are verified
by the applicable conformance profile.

## Capabilities

The minimal manifest, request IDs and strict body validation are
implemented, as are per-URI rate limiting and concurrent last-owner protection.

The application provides the full discovery profile at
`GET /v1/manifest?profile=rag-v1`: build commit, registered resources,
event types and role/permission catalogues shared with authorization.
The default manifest stays compatible with the strict common draft. Product
adapters can register typed PUT/GET/list resources from the composition root;
their writes publish through the
existing transactional audit, feed and webhooks without importing tenancy into
the product core. The example resource exists only in tests. See
[Provisioning discovery and resource extensions](../development/provisioning-resources.md)
for the profile, registration contract, migration and rollback boundaries.
The application supports per-resource ownership, authenticated reads before
adoption,
`provision export --output <new-file>` and an explicit webhook detachment
command. Adoption preserves existing UUIDs and the database. Domains and
organization memberships support conditional deletion, preserving the
last-owner guard and atomic facts.
See [Adopting and detaching an instance](../operations/provisioning-adoption.md) for the
maintenance procedure, export format and remaining scope boundaries.

Resource lifecycle supports scheduled DELETE for tenants, organizations and
members, read-only `deleted` representations, an explicit version-bound export acknowledgement,
and atomic worker purge after retention. The worker uses narrow maintenance functions
without runtime table DELETE grants. Product cleanup runs in the same transaction;
failure preserves the scope for retry. See [Resource lifecycle](../operations/resource-lifecycle.md)
for routes, defaults, product hooks, terminal events and backup limitations.
Teams and team memberships are under forced RLS; a
pending organization or member deletion freezes them, and purges remove them
with their parent. The down migration of `000017_teams` refuses to run while
teams exist. A `NOBYPASSRLS` migration owner reads and relinks accounts only
without a tenant context, so the owner-run principal resolution and orphan
purge work under forced RLS. Rolling back `000018_owner_account_resolution`
requires a superuser or `BYPASSRLS` owner again.

The provisioning API implements unit GET, paginated resource lists, ETags,
the change feed, and conditional PUTs (`If-Match`).
`make test-contract` also exercises these application checks against PostgreSQL
and mTLS, including traversal of more than 1000 members, suspended resources,
isolation and representation/ETag consistency under concurrent writes. The
App Covenant runner checks the `provisioning` profile; deferred assertions do
not certify these capabilities. The application synchronization simulator
captures a cursor before enumeration, catches writes during pagination, replays
duplicate deliveries after interrupted reads, and rebuilds after retention
expiration. It compares the result with a complete settled enumeration, including
suspended resources. The change journal supplies transactional audit and
publication records for effective provisioning writes and local-console facts.
Webhooks provide subscriptions, signed delivery, managed maintenance and delivery
status. Application tests exercise a real managed worker and an HTTPS receiver;
the independent runner covers only the `provisioning` profile.

## Change journal

The change journal requires PostgreSQL 17 or later.
Each effective PUT appends one created/updated fact; identical normalized PUTs
append none. Resource, audit and publication commit or roll back together.
The audit records the authenticated URI SAN and selected request ID. The CLI
uses `urn:rag:cli:provision` with one generated ID per invocation; the
`urn:rag:` namespace cannot be authorized as a certificate identity.
`/admin/audit` displays both account and URI actors. Local console writes carry
the HTTP request ID and retain their per-fact semantics; a membership role and
status change emits two facts. Standalone bootstrap records all five created
resources, omitting the domain fact when no domain was supplied.

Restricted database triggers publish facts from `tenancy_events` and
`platform_events` into the global `change_publication` table. Its records
contain only resource keys, resulting ETags, event IDs/types, sequence, request
ID and timestamp. Internal `account.*` facts map to contract `member.*.v1`
types. Runtime roles cannot write publication directly; the provisioner and dedicated
webhook worker can read it.

A shared sequence and nonblocking horizon protect replay from transactions
that commit out of order. `refresh_change_horizon()` must run in a short,
separate read-committed transaction; subsequent feed reads must stay at or below
its result. An open writer keeps the previous horizon; commit or rollback lets
it advance. Sequence gaps are valid, and sequence order is not commit order.
The event reader releases the horizon lock before opening a read-only,
repeatable-read transaction for the floor, horizon and publication page. A
concurrent retention purge cannot produce a successful page with missing facts.

The down migration of `000009_change_journal` destroys publication history and URI-attributed audit facts.
The managed webhook worker performs retention; standalone deployments schedule
owner maintenance. See
[change journal maintenance](../operations/security-maintenance.md#change-journal-maintenance).
The App Covenant runner covers the `provisioning` profile; journal behavior is
covered by application PostgreSQL and mTLS integration tests.

## Listener and mTLS

Managed mode requires `RAG_PROVISIONING_HTTP_ADDRESS`; standalone mode
allows it for discovery and reads while locally owned resources reject writes.
Any explicit `control_plane` ownership also requires this listener. It
requires its database URL plus:

- `RAG_PROVISIONING_TLS_CERT_FILE`;
- `RAG_PROVISIONING_TLS_KEY_FILE`;
- `RAG_PROVISIONING_CLIENT_CA_FILE`;
- `RAG_PROVISIONING_ALLOWED_CLIENT_URI_SANS` (comma-separated allowlist).

The listener uses TLS 1.3 and `RequireAndVerifyClientCert`. A client certificate
must contain exactly one URI SAN and it must exactly match the allowlist.
Common Name and forwarded certificate headers are ignored.

## Rate limiting

Every authorized request on this listener, including discovery, health checks
and invalid requests, consumes the URI's budget before body decoding or service
calls. `RAG_PROVISIONING_RATE_LIMIT_PER_URI` defaults to 600 and must be
positive. `RAG_PROVISIONING_RATE_LIMIT_WINDOW` defaults to `1m` and must be
between `1s` and `1m`. Each URI has an independent fixed window starting with
its first request. Certificates sharing a URI share the same budget, regardless
of IP address or forwarded headers. Rejections return `429 rate_limited` and
`Retry-After` rounded up to positive seconds, without reading the body or
mutating state. The selected request ID is echoed and logged as usual.
Counters are in memory, local to each process/replica, and reset on restart;
they are not a fleet-wide quota. Clients should retry with jitter after the
supplied delay. The integration fixture uses 500 requests per 15 seconds for
each URI; its second URI exceeds that budget while the primary suite stays
below it. PostgreSQL checks verify that rejected PUTs preserve all five stored
representations and their timestamps.

## Request IDs

The provisioning listener preserves a single incoming `X-Request-ID` containing
exactly 32 lowercase hexadecimal characters. Missing, multiple, uppercase or
malformed values are replaced with a random ID. The selected ID is echoed on
success and error responses and carried into service contexts and logs;
rejected header values are never logged.

## Manifest

`GET /v1/manifest` is available only on this provisioning listener,
behind the same certificate authorization and request middleware as the PUTs.
It returns exactly `name` (`rag`), `version` (the build's application version,
`dev` for local builds, `unknown` if unavailable), and `contract_version`
(`0.1.0-draft.3`), with `Cache-Control: no-store`. It has no database reads or
writes. The contract version identifies the target wire draft and permits the
harness to run; the manifest alone does not certify conformance.

## Resources

| Method and route | Complete JSON representation |
|---|---|
| `PUT /v1/tenants/{tenantID}` | `slug`, `name`, `status` |
| `PUT /v1/tenants/{tenantID}/domains/{hostname}` | `status` |
| `PUT /v1/tenants/{tenantID}/organizations/{organizationID}` | `slug`, `name`, `status` |
| `PUT /v1/tenants/{tenantID}/members/{memberID}` | `email`, optional `display_name`, optional `locale`, `tenant_role`, `status` |
| `PUT /v1/tenants/{tenantID}/organizations/{organizationID}/members/{memberID}` | `role`, `status` |
| `PUT /v1/tenants/{tenantID}/organizations/{organizationID}/teams/{teamID}` | `slug`, `name`, `status` |
| `PUT /v1/tenants/{tenantID}/organizations/{organizationID}/teams/{teamID}/members/{memberID}` | `status` |

Team slugs are unique within an organization and team UUIDs never move to
another organization or tenant (`409 conflict`). A team membership whose team
or organization membership is missing returns `404 parent_not_found`. As a
RAG extension, `DELETE` removes a team membership, or a team without
memberships (`409 conflict` otherwise); both are idempotent when absent and
publish `team_membership.deleted.v1` or `team.deleted.v1`.

Each PUT path also supports GET, returning the same normalized representation
without IDs or timestamps in the body. Successful unit GET and PUT return
`ETag: W/"u-<unix-microseconds>"` from the same stored row as the representation.
No-op writes, sign-ins and identity attachment preserve the validator. The
microsecond timestamp collision limitation from the contract still applies.

## Conditional writes

Every PUT accepts optional `If-Match: *` or a comma-separated list of entity
tags. Without it, the write remains unconditional. A matching existing resource
is updated normally; a matching no-op returns 200 without a new audit fact.
A missing resource or stale validator returns `412 precondition_failed`, even
for an otherwise identical body. Malformed header syntax returns
`400 invalid_precondition`. A syntactically valid unknown tag simply does not
match. As specified by this contract, weak and strong forms compare by their
opaque value (`W/"u-42"` matches `"u-42"`); this intentionally differs from
standard HTTP strong comparison for If-Match. The condition is checked under
the write transaction's row/scope locks before last-owner enforcement, so a
failed condition changes neither the resource nor its journal. Treat validators
as opaque values, never as an ordering or a client-side timestamp.

## Lists

Collection GET paths are:

- `/v1/tenants`;
- `/v1/tenants/{tenantID}/domains`;
- `/v1/tenants/{tenantID}/organizations`;
- `/v1/tenants/{tenantID}/members`;
- `/v1/tenants/{tenantID}/organizations/{organizationID}/members`.

Pass `limit` (1-1000, default 100) and then repeat that effective limit with
`cursor` from the previous page. Each page is
`{"items":[{"key":{...},"representation":{...},"etag":"..."}],"next_cursor":null}`;
a non-null `next_cursor` indicates continuation. Keys sort ascending by UUID or
bytewise hostname, independent of names, emails and statuses. Lists include
suspended resources. A missing unit returns `404 not_found`; a missing list
parent returns `404 parent_not_found`; an empty collection has `items: []`
and `next_cursor: null`.
Unsupported or repeated query parameters are rejected.

```sh
curl --cacert ca.pem --cert client.pem --key client.key \
  'https://localhost:8443/v1/tenants?limit=100'
```

List cursors are signed and bound to the database instance, collection, parent
scope and page size. They expire 24 hours after the first page; continuation
does not extend that lifetime. A malformed, modified or wrong-scope token
returns `400 invalid_cursor`; an expired recognized token returns
`410 cursor_expired`. Start a fresh traversal after expiration. Pages are not
one snapshot; use the change feed to reconcile writes during traversal.

Identity attachment preserves account timestamps. List cursors are signed with
a key accessible only to the provisioning role and migration owner. Replicas sharing the database can resume each other's cursors across
restarts. Rolling back `000008_provisioning_reads` removes the key and invalidates existing cursors; a cloned
independent instance must receive a different key. Cursor keys and response
bodies must stay out of logs. GET responses use `Cache-Control: no-store`.

## Change feed

`GET /v1/events/cursor` accepts no query parameters and returns
`{"cursor":"..."}` at the safe publication horizon. Capture it before reading
any resource collection. `GET /v1/events?cursor=...&limit=100` requires that
cursor; `limit` defaults to 100 and accepts 1-1000. The response is
`{"items":[...],"next_cursor":"...","has_more":false}`. Follow `next_cursor`
until `has_more` is false, then retain it for the next poll. Empty pages still
return a usable cursor, including advancement through settled sequence gaps.
The feed has the same mTLS, URI rate limit, request ID and no-store protections
as resource reads. Unknown or repeated parameters are rejected.

Each item is a CloudEvents 1.0 envelope with `id`, `source`, `type`, `time`,
`datacontenttype: application/json`, `sequence` (a decimal JSON string),
`requestid`, and `data`. Data contains exactly `resource_type`, `key`, and
`etag`; it excludes actor identity and resource representations. Deduplicate
deliveries by `(source, id)`, not by resource key: multiple facts about the same
resource remain distinct. GET the resource's current representation when
processing a fact; replaying an old event must not overwrite newer state.

The CloudEvents source is a persistent UUID URN, independent of hostnames and identical on replicas sharing the
database. Event cursors are signed with the persistent cursor key and bound to
this feed identity. They are distinct from list cursors and independent of page
size. They have no renewable wall-clock deadline: the durable retention floor
determines expiration. Malformed, modified or wrong-instance cursors return
`400 invalid_cursor`; a recognized position below that floor returns
`410 cursor_expired`, even after the publication table becomes empty.

## Full reconstruction

Full reconstruction belongs to the consumer:

1. Capture `C0`, then start a new local generation and enumerate all tenants,
   domains, organizations, members, organization memberships, teams and team
   memberships, including suspended resources. Follow every collection cursor.
2. Replay events from `C0`, upserting current GET representations. For a newly
   discovered tenant, organization or team, also enumerate its child collections.
   Acknowledge a page only after all its reads and local writes succeed; retries
   may redeliver facts and must be idempotent.
3. Once caught up, publish the new local generation and continue polling from
   its durable checkpoint, including after downtime without a webhook notice.
4. On 410 from either a list or event traversal, abandon the whole in-progress
   generation and its deduplication state. Capture a fresh `C0` and restart all
   collections; retaining an old partial generation can retain stale resources.

No snapshot endpoint or server-side console cache is needed. Existing resources
without publication history are recovered by enumeration. Configure publication
retention longer than the required offline recovery and reconstruction windows.
Rolling back `000010_change_feed_identity` preserves journal rows but reapplying it changes the feed identity
and invalidates old event cursors. An independent database clone must receive
both a new feed UUID and a new cursor signing key before accepting traffic;
replicas and ordinary restarts retain both.

## Representations and errors

Statuses are `active` or `suspended`. `tenant_role` is `owner` or `member`, and
a membership `role` is `owner`, `admin`, or `member`. Both are required: an
identical `PUT` converges every mutable field, so an omitted role would demote
an owner. JSON must use `application/json`, contain
one value, use no unknown fields, and stay below 1 MiB. An omitted or empty
`display_name` clears it and is omitted from the returned representation;
explicit `display_name: null` returns `400 invalid_representation` without a
write. `locale` follows the same omission and null rules; it is trimmed, then
must be empty or a canonical tag (2-3 lowercase letters, optional title-case
script, optional uppercase or 3-digit region, at most 12 bytes), otherwise
`400 invalid_representation`. Its case is never rewritten, and a valid tag the
interface does not offer is stored and returned unchanged. It takes part in
the identical PUT comparison, so repeating the same locale keeps the ETag and
publishes nothing. A writer that never sends `locale` clears a stored locale
with each PUT, as omission requires.
Incorrect JSON field types return `400 invalid_json`. Create, update, and
no-op requests all return `200 OK` with the normalized representation. Stable
error envelopes use 400, 404, 409, 410, 412, 415, or 500 without database details.

## Last-owner guard

Demoting or suspending the last active tenant or organization owner returns
`409 last_owner`, without changing any fields, timestamps or audit events.
Bootstrap before the first owner remains valid, as do owner-preserving no-ops
and suspension of the tenant or organization itself. Tenant counts use active
owner accounts; organization counts use active owner memberships, independently
of account or ancestor status. An inactive owner or an owner of another scope
cannot satisfy the guard.

Provisioning and console mutations share transaction-scoped PostgreSQL advisory
locks keyed by tenant or organization. Counts and writes run in the same
read-committed transaction after acquiring the lock, so concurrent removals of
different owners cannot both succeed, even across replicas.

## Member limit

A tenant may carry a limit of active members, which a platform plugin sets
([Tenancy commands](../development/plugins.md#tenancy-commands)); it is no
part of the tenant representation. A member PUT that would activate one more
account once the active accounts of the tenant, owners included, reach the
limit, a new active member or a suspended one reactivated, returns
`409 member_limit`, without changing any fields, timestamps or audit events. A
suspended member, an identical or other change to an active one, and a
suspension pass at any count; a limit lowered below the count suspends nobody.
The check runs under the same tenant owner lock as the last-owner guard.

## Members and identities

The provisioning listener uses no CORS, browser sessions or HTMX. GET/list reads
and all lifecycle routes share its authentication and middleware.
Member PUTs support explicit provider identities or verified-email pre-provisioning and never enqueue
application email; the managed control plane owns onboarding communication.

Without an explicit identity, changing a member's normalized email detaches its
principal atomically with the update and audit event. Existing sessions and
pending sign-in handoffs lose access to that account; other tenant accounts
remain usable. The member keeps its ID, roles and memberships. The replacement
must sign in with a verified matching email before access is restored. Identical
normalized retries preserve the link and ETag. See
[Authentication](authentication.md) for session and owner semantics.

Member provisioning supports the optional field
`"identity":{"issuer":"https://issuer.example/","subject":"subject"}`.
The mTLS control plane asserts this exact provider identity; contact email is
not used to merge people. PUT, GET and lists return the declaration. Retain it
on replacement PUTs: omission removes the declaration and detaches the account;
explicit null is rejected. Retaining identity while changing contact email
preserves the link. Changes participate in ETags and the identifier-only feed.
Conflicts return `409 identity_conflict` for another principal already linked
to the account, or `409 principal_conflict` for a second account in one tenant.
No account or identity state is committed on failure.

Rolling back `000012_provisioned_identities` requires resolving principals
without verified emails, then discards declared identity metadata. See
[Authentication](authentication.md#explicit-provisioned-identities) for
trust, validation, email fallback, conflicts and rollback semantics. This is an
application extension of the current contract draft; the independent harness
covers only the `provisioning` profile.

## Back-channel logout

Authentication implements OIDC back-channel logout on
`POST /oidc/backchannel-logout` at the base origin, with principal-wide session
and handoff revocation, strict signed-token validation, durable replay guards
and worker purge; see
[authentication](authentication.md#oidc-back-channel-logout) for registration,
the five-minute token profile, concurrency guarantees and rollback.
