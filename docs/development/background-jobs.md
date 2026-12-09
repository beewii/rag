# Compose background jobs

RAG does not impose one job engine. Asynq, a PostgreSQL queue, and
`LISTEN/NOTIFY` provide different guarantees and should not be hidden behind a
universal API. New deferred work adds its worker and the appropriate adapter
only when a business effect genuinely needs to be deferred.

This guide targets durable effects such as sending an invitation or producing
an export. A goroutine started by the HTTP server is not suitable: a process
shutdown can lose the work with no recovery path.

## RAG deferred work

Source synchronization and content indexing are the deferred work of RAG.
They are resumable,
idempotent, and observable. Each task carries its tenant and organization and
runs under the same isolation as the data it touches. An unreachable source
records a failed or unavailable state and never deletes its catalog. A
reindex runs from an indexing profile change alone, without waiting for a
source change. Synchronization runs in the `worker` command over a
PostgreSQL schedule table claimed with a lease, as `rag_app`.
Indexing is another loop of the same command, over the `indexing_tasks`
table claimed with `FOR UPDATE SKIP LOCKED` and a renewed lease, as
`rag_app`, and obtains embeddings from indecis-serve with the deployment
key, without a member's token. See
[Architecture](../concepts/architecture.md#document-pipeline).

## Keep the business boundary explicit

The reference flow is:

```text
HTTP request
    -> use case
    -> PostgreSQL transaction
        |-- business state change
        `-- versioned intent in the outbox

`worker` command
    -> adapter selected by the application
    -> decode into a typed command
    -> idempotent application handler
```

The domain knows nothing about queues, JSON payloads, or SDKs. The use case
defines a narrow port on the consumer side and names it after the business
outcome: `InvitationScheduler` or `ExportScheduler`, not `JobQueue`. When the
intent and business change must be atomic, the adapter writes the intent in the
same PostgreSQL transaction as the business change.

The message contains only the data required to locate the work:

```json
{
  "id": "01J...",
  "type": "invitation.send.v1",
  "idempotency_key": "invitation:9d8...:send",
  "payload": {
    "invitation_id": "9d8..."
  }
}
```

- `id` identifies one transported occurrence and supports diagnostics;
- `type` names the contract and its version;
- `idempotency_key` identifies the business effect across redeliveries;
- `payload` carries a minimal business identifier, not an aggregate snapshot, a
  secret token, or the complete contents of an email.

The consumer decodes this envelope into a typed application command. Its
handler reloads current state, checks that the effect is still relevant, and
executes it idempotently. Changing engines therefore replaces composition and
adapter code without changing the domain or business handler.

## Make the intent atomic

When a job follows a business write, recording it after commit leaves a window
where the write succeeds but the process exits before enqueueing. Recording it
before commit can instead trigger an effect for a transaction that eventually
rolls back.

A PostgreSQL outbox closes both windows: the business change and intent are
inserted in the same transaction. If commit fails, neither persists. If it
succeeds, the intent remains durably available until it is handled.

The migration belongs to the application. At a minimum, it provides:

- the message ID, versioned type, and payload;
- the idempotency key, with a uniqueness constraint appropriate to the business
  need;
- status, attempt count, and next attempt time;
- creation, publication, and completion timestamps as applicable;
- useful last-failure information for operators, without sensitive data.

The outbox protects work creation, not exactly-once execution. At-least-once
delivery can replay a message, so handler idempotency remains an explicit
business rule.

## Select the adapter in the application

The decision depends on volume, expected latency, operational expertise, and
product guarantees. Make it in the application's composition code: do not add a
universal `JOB_BACKEND` variable, compile several unused engines, or create a
generic `jobs` package.

### Asynq with a PostgreSQL outbox

Asynq is appropriate when the application accepts operating Redis and benefits
from a dedicated task engine. To remain consistent with a business transaction,
PostgreSQL remains the durable source of the intent:

1. the use case writes the business change and outbox row in one transaction;
2. a relay claims ready intents in batches;
3. it creates an Asynq task carrying the versioned type, business identifier,
   and idempotency key;
4. after successful publication to Redis, it marks the intent as published;
5. if Redis is unavailable, it retains the intent and schedules another attempt
   with backoff.

The relay can fail after publication to Asynq but before marking the PostgreSQL
row. The intent will then be published again. An engine deduplication option can
reduce this risk, but it does not replace handler idempotency.

Publishing directly to Asynq from the use case is acceptable only when the work
does not need to be atomic with a business transaction. As soon as that
consistency is required, the outbox is necessary even though Asynq already has
its own persistence in Redis.

### Durable PostgreSQL queue

PostgreSQL can also be the queue itself. This option avoids an additional
operational dependency and is often appropriate for a first moderate workload.

The durable table holds available, in-progress, completed, and permanently
failed messages. Each worker atomically claims a small ready batch, for example
with `FOR UPDATE SKIP LOCKED`, and commits the claim quickly. External calls or
long-running processing happen outside that transaction. A lease or visibility
deadline makes tasks available again if a worker exits after claiming them.

`LISTEN/NOTIFY` can wake workers after commit and reduce latency, but it is never
the queue: a notification can be missed during a disconnection. Periodic table
polling is mandatory for recovery. A lost notification may therefore delay a
task, but it cannot lose it.

After every attempt, the worker:

- marks the task complete when the effect is confirmed;
- reschedules a transient failure with bounded backoff, ideally with jitter;
- marks a permanent failure as final instead of retrying forever;
- automatically releases abandoned work when its lease expires.

Multiple workers can process the queue without claiming the same row at the
same instant. Delivery still remains at least once, particularly if the process
exits after the external effect but before acknowledgement.

## Operate the worker

The `worker` command runs every job. It lives in the
same binary as `serve` but runs as a separate process and deployment. It
initializes only PostgreSQL, the required observability, and the selected
adapter.

Its lifecycle must:

1. derive its context from `SIGINT` and `SIGTERM`;
2. stop claiming new tasks as soon as the context is canceled;
3. let in-progress handlers finish within a bounded timeout;
4. propagate the context to handlers and external calls;
5. make interrupted tasks replayable immediately or after their lease expires;
6. close listeners, clients, and the PostgreSQL pool before exiting.

The Asynq relay can run in this command or in a separate process if their scale
requirements diverge. This deployment choice does not change the application
contract.

Logs use the message ID, type, attempt number, and a non-sensitive business
identifier. They do not record complete payloads, tokens, or sensitive
recipients. Basic metrics cover queue depth, age of the oldest message,
attempts, permanent failures, and handler duration.

## Evolve a message format

A type such as `invitation.send.v1` is immutable. To change its meaning or
payload, introduce `invitation.send.v2`:

1. first deploy a consumer capable of reading versions still in flight;
2. then make producers emit the new version;
3. retain the old decoder until existing messages are drained or migrated;
4. handle an unknown type or version as a visible permanent failure, not a task
   to retry forever.

This discipline allows the HTTP server and worker to be deployed separately
without requiring them to switch at exactly the same time.

## Verify a job

Before release, test at least these scenarios:

| Scenario | Expected guarantee |
|---|---|
| crash before the business commit | neither the change nor intent persists |
| crash after commit and before publication | the intent is recovered and then published or processed |
| successful publication without marking | a duplicate is tolerated without repeating the business effect |
| transient failure | the task is retried with backoff within the defined limit |
| permanent failure | the task becomes visible as final without an infinite retry loop |
| crash during processing | the lease expires and the task becomes available again |
| graceful shutdown | no new task is claimed and interrupted work remains replayable |
| new message version | in-flight versions remain decodable during the transition |
| lost PostgreSQL notification | polling recovers the durable task |

To add a job, start from the application handler and its replay safety,
define the local business port, write the intent inside the transaction, and
only then select and compose the adapter. Add migrations, configuration, and
dependencies for that one engine to the application. The domain stays
unchanged if the engine evolves.

## Included access-email worker

Standalone mode includes the first concrete PostgreSQL job,
`access_email.send.v1`. Tenant creation and `POST /admin/accounts` insert an
identifier-only outbox row in the same transaction as the account. The
separate `rag worker` process claims one ready row with `FOR UPDATE SKIP
LOCKED`, commits its lease before SMTP, retries with bounded exponential delay,
and marks the row permanently failed at the configured attempt limit. A stable
SMTP `Message-ID` makes redelivery recognizable; SMTP is still an at-least-once
boundary if the process exits after the server accepts a message but before the
database acknowledgement.

The worker stops claiming on `SIGINT` or `SIGTERM`. Cancellation propagates to
the SMTP connection; an interrupted row becomes claimable when its lease
expires. Logs contain only outbox ID, immutable message type, and attempt.
Recipient and content are never logged. Managed mode never enqueues these
messages because its control plane owns onboarding email.

## Included managed webhook worker

In every mode `rag worker` runs access-email delivery and retention through
the data-plane connection. This drains mail queued before adoption and mail
from locally owned member creation. Keep SMTP configured until that work has
settled; provisioning writes do not enqueue mail.

When `webhook_subscription` is owned by `control_plane`, the same process also
runs the concrete webhook loop with `rag_webhook`, a fourth database
identity. The loops have separate connections and coordinated cancellation.
When subscriptions are locally owned, startup refuses residual subscriptions;
stop every server and worker and use `provision detach --discard-webhooks`
before returning to local ownership. See [adoption](../operations/provisioning-adoption.md). It consumes the safe publication
prefix instead of changing every business write. One immutable CloudEvent per
subscription is copied to `webhook_deliveries` with an atomic enqueue checkpoint.
One pending row per subscription bounds the queue; terminal rows have retention.
An expired publication position sets a durable history-loss marker before the
worker resumes from the retained floor. Consumers recover through the feed.

`FOR UPDATE SKIP LOCKED` claims a delivery with a UUID lease. Acknowledgement
requires that lease and the subscription's configuration generation, preventing
an old attempt from finishing a replacement attempt after a crash or rotation.
Signing uses the current keys on every claim; HTTP retries keep the event bytes
and ID stable. A subscription update cannot retract an HTTP request already in
flight. Suspension pauses future claims without discarding the checkpoint.

The managed worker also runs journal/publication, orphan-principal and terminal
delivery retention at startup and hourly through a restricted database function.
It never needs owner credentials when automatic migrations are disabled.
See [managed webhooks](../reference/webhooks.md) for the wire profile,
retry bounds, configuration, observability and coordinated key rotation.

## Included plugin event delivery

`serve`, not the worker, delivers the change feed to plugins: it runs the
plugin processes that receive the events. It starts one loop per loaded
plugin that declares `EventTypes`, over the application pool, and stops and
joins them before the plugins and the pool close. The core
`plugins/service.Dispatcher` owns the rules; `persistence.PluginEventStore`
and the plugin manager are its adapters.

- Position: `plugin_event_cursors` keeps one row per plugin. A new plugin
  starts at the safe horizon, settled by `refresh_change_horizon()` in its
  own short transaction, so it receives the facts that follow, not the
  history, and a writer still in flight is not skipped. The application role
  reads no publication row: `next_plugin_event` returns the bounds and the
  next event of the plugin's types in one snapshot. When none is left, the
  cursor moves to the horizon, past the facts of other types.
- Claim: the cursor row is locked `FOR UPDATE SKIP LOCKED` and leased for
  the event timeout plus 30 seconds, committed before the call, so replicas
  running the same plugin deliver an event once. Every outcome applies only
  under that lease: a replica whose lease expired and was taken over cannot
  move the cursor. An expired lease redelivers the event; so does a crash
  after the plugin answered and before the acknowledgement. A plugin is
  idempotent on `Event.ID`.
- Order and retries: one event at a time per plugin. One deadline,
  `RAG_PLUGINS_EVENT_TIMEOUT`, covers the activation read and the call, well
  inside the lease, so nothing is sent once another replica may own the
  event. A failed call (an error,
  no answer within `RAG_PLUGINS_EVENT_TIMEOUT`, or a process that is not
  running and cannot restart yet) retries the same event after 5 seconds,
  doubled after each failure up to 15 minutes; after
  `RAG_PLUGINS_EVENT_MAX_ATTEMPTS` failures it is recorded in
  `plugin_event_failures`, identifiers and a fixed reason only, the last 100
  per plugin, and the cursor moves past it. A shutdown releases the event
  without counting an attempt.
- Scope: a tenant plugin receives the events of the tenants it is active
  for at delivery time, read before every attempt; the event of another
  tenant is skipped for good. An activation that cannot be read keeps the
  event waiting, without an attempt. A platform plugin receives every
  tenant's. The call checks that the running process still has the scope the
  activation was checked for. Collection grant events never reach a plugin.
- Deleted history: the managed worker prunes the publication, and a resource
  purge deletes the events of that resource. A statement trigger on
  `change_publication` marks `history_lost_at` once, on every cursor behind a
  deleted row other than a collection grant. The cursor keeps no types, so
  the mark means events may have been lost, possibly of types the plugin
  does not receive; the cursor resumes at the next remaining event and the
  plugin reconciles through the `plugin_api_v1` views.
- Observability: `/platform/plugins` shows, per plugin, the last delivery,
  the event it retries with its failed attempts and next attempt, the count
  of failed events and any history lost. Logs name the plugin, the event ID,
  type and sequence, the attempt and the reason; the host adds no resource
  key, and the error text of a failed call is the plugin's own.

An event carries identifiers only: its ID, sequence, type, tenant, resource
type and key, ETag and time, never a title, a passage or a source location.

## Authentication replay retention

Both standalone and managed workers call `purge_logout_replays()` during their
startup and hourly maintenance. This fixed-search-path function deletes only
expired logout replay digests using database time; it accepts no caller-provided
cutoff. The managed worker has EXECUTE without table read/write privileges.
The HTTP request commits revocation and its guard synchronously; no logout is
queued for later execution. Keep a worker running even when there are no email
or webhook deliveries. An outage delays purge, not revocation or replay checks.

## Resource purge worker

In both modes, the worker also runs the concrete purge loop through the dedicated
webhook database identity. It processes at most 100 due keys per poll, in separate
transactions, and requires both expiry and a recorded export acknowledgement.
It starts immediately and polls every `RAG_PURGE_POLL_INTERVAL` (1m). Errors
leave that scope queued and do not roll back other successful scopes. The shared
worker lifecycle cancels email, webhook and purge loops together. See
[Resource lifecycle](../operations/resource-lifecycle.md) for permissions, retry, observability
and product hooks. No generic job framework is introduced.
