# Adopting and detaching an instance

Adoption keeps the existing database, feed source and resource UUIDs. The control
plane imports those identifiers into its own inventory. This application does
not provide an import endpoint, an adoption RPC, identifier remapping or a
cross-instance merge. Equal slugs, hostnames or emails require reconciliation
in the control plane; they do not authorize replacing local UUIDs. Identify an
instance by its persistent feed source and keep resource keys scoped to it.

## Ownership

`GO_SAAS_DEPLOYMENT_MODE=standalone` defaults every resource to `local`;
`managed` defaults every resource to `control_plane`. The optional
`GO_SAAS_RESOURCE_OWNERSHIP` value is a comma-separated map, for example:

```dotenv
GO_SAAS_DEPLOYMENT_MODE=managed
GO_SAAS_RESOURCE_OWNERSHIP=member:local,organization_membership:local
```

The eight supported keys are `tenant`, `tenant_domain`, `organization`,
`member`, `organization_membership`, `team`, `team_membership` and
`webhook_subscription`. Unknown keys or owners
fail configuration validation. Managed mode and explicit control-plane owners
require the provisioning listener; standalone may also enable it for reads.
Every enabled provisioning listener requires the complete existing mTLS setup.

The full manifest reports effective ownership. Provisioning PUT and DELETE
return `409 resource_owned_locally` for local resources; GET remains available.
Public console mutations return 403 for externally owned resources, and their
forms are hidden in both documents and HTMX fragments. Permissions, CSRF
protection, rate limits and audit remain active. Tenant bootstrap creates all
five tenancy resource families and therefore requires all five to be local;
it creates no team, so team ownership never blocks it.
Local webhook ownership disables delivery; there is no local subscription UI.

Ownership is a startup policy, not a SQL privilege boundary. Both database
roles retain their existing grants. The operator-only `provision ensure`
command remains a maintenance/bootstrap writer and does not enforce HTTP
ownership. Stop every replica, worker and operator writer before transferring
authority; restart all replicas with the same policy. There is no live transfer
endpoint or automatic coordination between independently configured processes.

## Standalone to managed

1. Apply migration `000015_leaf_resource_deletion` and deploy the new binary.
   Keep ownership local, enable the provisioning listener with its dedicated
   database role and mTLS allowlist, and verify the full manifest reports local
   ownership. Reads work and external mutations are rejected.
2. Capture `/v1/events/cursor` before traversing the seven resource collections,
   or run the export command below. Import existing keys into the control plane.
   Retain ETags for conditional writes, and reconcile names there. A local
   `principal_id` is never exported or matched across instances. Only explicitly
   declared `(issuer, subject)` identities appear in representations; existing
   provider links and browser sessions remain in this database unchanged.
3. Consume changes from the captured cursor, re-reading current representations.
   A 410 requires restarting the full reconstruction. For final cutover, stop all
   application servers, workers and operator writers, reconcile the remaining
   retained events, and disable old console write entry points operationally.
4. Set managed mode or the selected ownership overrides. Restart all processes
   with the same policy and preserved database URLs. Verify the full manifest,
   public read-only forms, conditional control-plane writes and the original
   event cursor. Do not run PUTs merely to mark adoption; identical state and
   existing identifiers need no rewrite.
5. Keep SMTP and the access-email worker configured until pending local mail
   settles. The worker drains and purges access-email work in both modes and
   preserves orphan-principal/logout maintenance. Provisioning-created accounts
   still receive no application onboarding email; the control plane owns that
   communication. Global `platform_events` remain available to the operator
   through the owner connection, while tenant audit remains at `/admin/audit`.

## Private export

```sh
go-saas provision export --output /secure/adoption.ndjson
```

This operator command uses `GO_SAAS_PROVISIONING_DATABASE_URL` and requires the
usual valid deployment configuration. It is an explicit exception to the CLI's
identifier-only output rule: the file contains emails, optional display names
and declared identities. Stdout only confirms completion. Use a protected
directory and secure transfer; do not commit, attach to logs or retain the file
beyond its reconciliation purpose. The command creates a new file with mode
0600, refuses overwrite and stdout (`--output -`), and removes its file on a
reported failure. A killed process can leave incomplete output.

The NDJSON format is `go-saas-provisioning-export-v1`:

- First line: `type: "header"`, `format`, persistent `source`, event `cursor`
  and effective `ownership`. The safe cursor is captured before the snapshot.
- Resource lines: `type: "resource"`, `resource_type`, immutable `key`, PUT/GET
  `representation` and `etag`. Tenants are ordered by UUID, then their domains,
  organizations, members, memberships, teams and team memberships by immutable
  keys. Suspended state is
  included. All records share one read-only PostgreSQL repeatable-read snapshot
  under tenant RLS; memory use is bounded by tenant batches and streamed rows.
- Final line: `type: "complete"`, resource count `resources` and lowercase
  `sha256` of every preceding byte, including newlines, excluding the final line.

Consumers must require the completion record, matching count and digest before
accepting a file. This digest detects corruption, not authenticity. Replay the
feed from the header cursor after importing the snapshot; concurrent changes
can appear both in the snapshot and in replay, so processing is idempotent.

Only the seven built-in tenancy resource families are exported. Product-specific
registered resources require their own traversal. This is not a database backup:
it excludes principal IDs, inferred provider links, sessions, authentication
tokens, audit history, webhook configuration and signing secrets. Keep normal
backup and restoration procedures. Identity declarations use the
[explicit identity semantics](authentication.md#explicit-provisioned-identities);
an omitted identity must not be invented from a contact email.

## Managed to standalone

1. Ensure a reachable identity provider still grants `admin:platform` to an
   operator and sign in with that principal before detachment. The command
   checks a recorded platform administrator, not current provider availability;
   the operator must verify that provider access will survive the transition.
2. Stop every server, worker and operator writer, including old replicas.
   Reconcile desired state and preserve any delivery diagnostics needed for
   operations. An already transmitted webhook cannot be recalled.
3. With `GO_SAAS_DATABASE_MIGRATION_URL` set to the owner connection, run:

   ```sh
   go-saas provision detach --discard-webhooks
   ```

   This explicit operation atomically deletes all subscriptions, signing secrets
   and delivery rows. It preserves resource UUIDs, principal links, sessions,
   access-email work, audit, publication, cursor key and feed source. It requires
   owner privileges and refuses when no platform administrator is recorded.
4. Set standalone mode, clear stale ownership overrides, and restart all
   processes. Keep the mTLS listener only if authenticated reads are wanted.
   The local worker refuses to start if subscriptions remain. Verify platform
   sign-in, local forms, member access and pending-mail processing. Accounts
   created through provisioning have no queued onboarding mail; arrange their
   communication explicitly without recreating accounts or changing identities.

Re-adoption can create fresh subscriptions from a newly captured cursor. The
detachment command cannot restore discarded secrets or delivery history.

## Minimal leaf deletion

Only these resources support DELETE on their existing unit paths:

- `/v1/tenants/{tenantID}/domains/{hostname}`;
- `/v1/tenants/{tenantID}/organizations/{organizationID}/members/{memberID}`;
- `/v1/tenants/{tenantID}/organizations/{organizationID}/teams/{teamID}/members/{memberID}`;
- `/v1/tenants/{tenantID}/organizations/{organizationID}/teams/{teamID}`, only
  once the team has no memberships (`409 conflict` otherwise).

Requests require control-plane ownership, mTLS and an empty body with no query
parameters. Optional `If-Match` has the existing PUT semantics. Success returns
204 with no body; unconditional absence also succeeds, while missing or stale
conditional targets return 412. Deleting the last active organization owner
returns `409 last_owner`. Parent DELETE for tenants, members and organizations follows the separate
[scheduled lifecycle](resource-lifecycle.md). Webhook DELETE is not provided.
Leaf deletion never cascades through business descendants. Deleting an
organization membership first removes that member's team memberships in the
organization, each with its own `team_membership.deleted.v1` fact.

Effective deletion commits its audit and `tenant_domain.deleted.v1`,
`organization_membership.deleted.v1`, `team.deleted.v1` or
`team_membership.deleted.v1` fact atomically with removal. The fact's
ETag describes the removed version. Consumers re-read and accept either 404 or
the current recreated resource; facts are invalidations, not historical images.
Domain dispatch can retain cached resolution until `GO_SAAS_TENANT_CACHE_TTL`.
Hostname reuse and membership recreation are supported. Migration 000015's
down step only revokes DELETE grants; it cannot restore physically deleted data.

`make test-integration` covers export boundaries, deletion, audit rollback and
detachment. `make test-contract` restarts a real instance against one preserved
database through standalone, managed and standalone, checking ownership, export,
UUIDs, ETags, leaf deletion and cursor continuity. General parent deletion and
retention orchestration are implemented by [Resource lifecycle](resource-lifecycle.md).
