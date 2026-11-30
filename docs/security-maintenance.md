# Security maintenance

This repository enforces controls that can be tested in code and CI. A release
owner must verify deployment controls against the real environment.

## Release gates

- Set `RAG_ENVIRONMENT=production`, use an HTTPS shared public
  `RAG_BASE_URL`, and set `sslmode=verify-full` on migration, data-plane,
  provisioning, and webhook PostgreSQL URLs. Startup requires four distinct usernames.
- Set `RAG_SOURCE_URL` to the public HTTPS location of the source code of the
  deployed build, local changes included (AGPLv3 section 13). Startup requires
  it outside development.
- Create `rag`, `rag_app`, and `rag_provisioner` before migration
  `000004`. Runtime roles stay `NOBYPASSRLS`; public traffic never uses the
  migration owner. `rag` owns the database, runs every migration, may be
  `NOSUPERUSER NOBYPASSRLS`, and must not be granted to a runtime role. Create the non-superuser `rag_webhook` with CONNECT and
  schema USAGE before migration `000011`.
- Terminate public TLS at a trusted edge, redirect HTTP to HTTPS, and enable
  `Strict-Transport-Security` there. Verify base-origin and tenant DNS/TLS
  independently; wildcard tenant TLS does not cover arbitrary custom domains.
- Apply trusted-edge authentication rate limits. The application keys its
  limiter by socket peer. Behind a reverse proxy, list the proxy addresses in
  `RAG_TRUSTED_PROXIES`, otherwise every client shares the proxy's budget;
  `X-Forwarded-For` is read only from those peers. Each listed proxy must
  append that header, and the listed prefixes must not cover client
  addresses, or clients fall back to sharing the proxy's budget.
- If provisioning is enabled, verify TLS 1.3 mTLS rejects missing, expired,
  unknown-CA, multiple-URI-SAN, and unauthorized-URI-SAN clients before the
  control plane sends requests.
- Review the CycloneDX SBOM and Trivy image/secret scans produced by CI. High or
  critical fixable image findings fail CI.
- Publish only through `make release`: the release workflow scans the image
  like CI before it pushes it, with provenance and SBOM attestations.

## Breaking migration release

Migration `000004` is incompatible with the old binary. Stop old replicas,
apply it once with the owner URL, associate the compatibility hostname when
upgrading existing accounts, provision required access, then start the new
binary. Do not allow a mixed-version window.

After any non-compatibility tenant data exists, the down migration refuses to
collapse the schema. Prepare a forward-fix artifact and decision owner; do not
write destructive rollback SQL during an incident.

## Provisioning certificate rotation

Certificates load at process startup.

- Server certificate: deploy the new secret and roll replicas progressively.
- Client CA: deploy an old+new trust bundle, rotate clients, then deploy the
  new-only bundle.
- Single replica: expect brief provisioning unavailability and retry only the
  idempotent PUT representation.

Never authorize a Common Name or forwarded certificate header. Logs may contain
the authorized URI SAN and resource UUIDs, but never certificate contents,
request bodies, email, display name, or tokens. The provisioning request ID is
validated before being reused: a single 32-character lowercase hexadecimal
value is accepted; all other inputs are replaced. Log only the selected ID,
never the rejected header value.

## Vulnerability response

- Critical exploitable finding: block release immediately; patch or mitigate
  within 24 hours.
- High finding: patch or document verified non-exploitability within 7 days and
  before the next public release.
- Medium finding: patch within 30 days. Review low findings in the next
  dependency-maintenance cycle.
- Dependabot checks Go modules, npm, GitHub Actions, and Docker weekly. Preserve
  immutable action SHAs and image digests when updating readable versions.

## Secret response

CI scanning cannot rotate a secret or prove older Git history harmless. If a
credential enters Git, revoke it first, replace the deployed secret, verify the
old value no longer works, then decide separately whether coordinated history
rewriting is necessary. Never reuse development database, OAuth, OIDC, or mTLS
credentials in production.

## Tenant, account, and session response

Use the control plane to suspend a tenant, domain, organization, account, or
membership. Repeated suspension preserves its first timestamp; reactivation
clears it. Account or tenant suspension removes the active selection on the
base origin and invalidates access on a tenant host at the next resolution.
Copying an opaque token to another hostname must remain indistinguishable from
an unknown session.
Tenant/domain suspension hides the public host; organization/membership
suspension hides workspace access.

Scheduled deletion and export-gated purge now follow the
[resource lifecycle](resource-lifecycle.md) procedure. Apply migration 000016
with every writer stopped; verify retention, export acknowledgement, worker
access and product cleanup before enabling DELETE. External logs and backups
expire through their own storage policies; a database purge does not erase them.

## Change journal maintenance

Migration `000009_change_journal` requires PostgreSQL 18 and a coordinated
rollout: stop old writers, apply migrations with the owner role, then start the
new binary. Old provisioning writers would silently omit audit. Audit triggers
cover existing local event writers but do not make mixed provisioning versions
safe. The down migration discards the entire publication history and every
URI-attributed tenant audit fact; restore the previous binary at the same time.
Historical facts remain in the audit without replayable sequences on upgrade.

Standalone operators schedule `prune_change_history(audit_before, publication_before)`
under the migration/maintenance owner. Managed deployments run `rag worker`
with the dedicated webhook role; its narrowly granted `maintain_webhook_history`
function calls the same pruning function, deletes orphan principals, and removes
terminal delivery rows. Direct pruning remains revoked from runtime roles. It
accepts only non-null past cutoffs, sets
RLS context for each tenant, and restores the caller's tenant context. No table
DELETE privilege is added to a runtime role. Choose and record the two retention
periods before production. Managed defaults are 90 days for audit, 7 days for
publication and terminal deliveries, and 30 days for orphan principals. These
engineering defaults require deployment review. Standalone schedulers pass
explicit timestamps as SQL parameters.

Run maintenance in a short read-committed transaction with deployment-appropriate
statement/lock timeouts. Audit expiration uses its own cutoff. Publication
expiration removes only a contiguous settled prefix, advances `retention_floor`,
and preserves newer predecessors even when later sequence timestamps are older.
An in-flight writer prevents the horizon from advancing, so it cannot be pruned
past. The event API rejects cursors below the retained floor with 410, even if
all publication rows were removed, and requires a fresh synchronization.
Each page reads the floor and publication rows from one read-only snapshot;
concurrent pruning cannot silently truncate a successful page.
Do not prune before a consumer's required
recovery window; backups and externally collected logs have separate schedules.

Migration `000010_change_feed_identity` gives the feed a persistent UUID URN
shared by database replicas and independent of the public hostname. Apply it
before starting a binary that serves the change feed. Stop older writers before
enabling clients that rely on `If-Match`: those binaries ignore the condition. Rolling back
000010 preserves audit/publication rows, but reapplying it creates a new source
and invalidates event cursors. When creating an independent instance from a
database clone, replace both `change_feed_identity.id` and the
`provisioning_cursor_key` signing key under the owner role before startup.
Ordinary replicas and restarts retain those values. Never log signing keys or
cursor tokens. Event cursors expire through retention, not a refreshed time-to-live;
list cursors retain their fixed 24-hour traversal deadline.

Request IDs are correlation identifiers, never free-form user content. Keep
personal names and secrets out of certificate URI SANs. Publication excludes
actor identity, email, display name and resource representations; identifiers
and domain names still require restricted access and a retention policy.


## Source credential keys

Source credentials are sealed with AES-256-GCM under a key RAG reads from
`RAG_SOURCE_CREDENTIAL_KEY`, written `id:base64`: an identifier of 1 to 32
lower-case letters, digits, dots, underscores or hyphens, and 32 random bytes.
Generate one with `openssl rand -base64 32` and choose an identifier such as
the date it was created. Write each value on one line, without spaces or line
breaks inside it. The database never holds a key, so a database backup
without the key is useless for credentials, which is the point.

- **Custody.** Keep the key in the secret store of the deployment, never in
  Git, an image, a log or the database. Only the server and the rotation
  command read it.
- **Backup.** Back the key up separately from the database. Keep every retired
  key for as long as a database backup that still needs it is kept: restoring
  such a backup needs that key.
- **Without a key.** RAG starts, sources work, and saving or using a
  credential fails with a clear error.
- **Rotation.** Generate a new key. Deploy it as `RAG_SOURCE_CREDENTIAL_KEY`
  and move the previous one to `RAG_SOURCE_CREDENTIAL_RETIRED_KEYS`
  (comma-separated `id:base64` values), on every server. Then run
  `rag source-credentials rotate`, which re-encrypts every credential under
  the current key through `RAG_DATABASE_MIGRATION_URL`, one credential per
  transaction, and prints counts only. That URL must connect as the `rag`
  owner role: the credentials of a deleted owner, kept until their purge, are
  frozen for every other role, and a rotation as another role stops on the
  first one. A run that stops resumes where it
  stopped; one that reports credentials remaining under another key, held by
  a concurrent write, is run again. Remove the retired key only once a run
  reports none remaining, and once no backup you keep needs it.
- **Lost key.** Every credential sealed under it is unrecoverable: the
  organization administrators enter them again.
- **Leaked key.** Rotate at once, then replace every credential at its
  provider: the key opened them all.
- **Rollback.** Migration `000024` refuses to roll back while a credential
  exists.

## Webhook secrets and operations

Migration 000011 stores recoverable HMAC keys in `webhook_subscriptions`, readable
by the control plane, the dedicated worker, and the owner, never `rag_app`.
They are write-only at the HTTP boundary and excluded from ETags, delivery rows,
logs and error responses. Protect database volumes, backups and operator access;
database encryption at rest is a deployment responsibility. Rotate with a two-key
PUT, switch receiver trust, then retire the old key with a one-key PUT. Allow the
configured lease and HTTP timeout for attempts already in flight.

The worker verifies receiver TLS, disables redirects/proxies and bounds HTTP
calls. Provide private roots with `RAG_WEBHOOK_CA_FILE` when required; never
disable certificate verification. Restrict outbound connectivity to the console.
Monitor per-subscription delivery status, failed counts, oldest fact age and
history-loss markers. A history-loss marker requires full console reconstruction;
webhooks cannot restore publication already pruned. The console must poll on
startup, reconnect and periodically even if no webhook arrives.

Before rollback, stop managed workers. Dropping migration 000011 destroys
subscriptions and queued notifications but preserves journal/publication data.
Re-register subscriptions and reconcile through the feed after restoring them.
