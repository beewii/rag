# Managed webhooks

Webhook management exposes `PUT` and
`GET /v1/webhook-subscriptions/{subscriptionID}`, plus
`GET /v1/webhook-subscriptions`. These routes share the provisioning listener's
mTLS authorization, URI budget and request logging. IDs are canonical UUIDs.
List pagination has the same 100/1000 limits, fixed 24-hour cursor lifetime,
immutable UUID ordering and key/representation/etag envelope as other lists.
These subscription endpoints are an application extension: App Covenant's
current draft specifies the delivery wire protocol, not subscription CRUD.

## Subscriptions

A full PUT body contains `url`, `status` (`active` or `suspended`) and `secrets`.
The URL must use HTTPS, have no credentials or fragment, and fit in 2048 bytes.
Supply one or two distinct secrets, each `whsec_` followed by canonical padded
base64 encoding of 32 cryptographically random bytes. Generate them outside the
application and provision over mTLS. Secrets are never returned: GET, PUT and
list representations contain only `url` and `status`. Do not copy a GET body
back to PUT without restoring the secrets from the console's secret store.
`If-Match` has the same optional semantics as other PUTs. Rotating or reordering
secrets preserves the public ETag; changing URL or status updates it. Secret-only
updates therefore require coordination by the authorized control plane and are
not protected against another secret-only update by the public ETag.

New subscriptions begin at the current safe publication horizon. They receive
future published facts, not a historical backfill. The console still captures
its own feed cursor before reconstruction and polls independently of webhooks.
Suspension pauses claims and preserves the checkpoint. Resuming catches up from
retained publication. The subscription applies to all seven resource families;
there are no filters or subscription deletion endpoint.

## Worker

Run `rag worker` as a separate process. In every mode it processes access
emails using `RAG_DATABASE_URL`, including mail queued before adoption, and
synchronizes sources with the same connection, as `rag_app`. Synchronization
reads the source configuration `serve` uses: the credential keys, including
retired ones during a rotation, the allowed networks and the dial timeout.
When `webhook_subscription` is owned by `control_plane`, it also runs webhook
delivery using `RAG_WEBHOOK_DATABASE_URL`. Locally owned webhooks require an
empty subscription store; detach explicitly before restarting that worker.
The webhook loop copies one immutable CloudEvent
at a time per subscription from the safe publication prefix into
`webhook_deliveries`, advancing its enqueue checkpoint in the same transaction.
There is at most one pending/processing row per subscription, so a disconnected
receiver cannot create an unbounded pending queue. Delivery rows survive pruning
of the publication source. Terminal rows are retained for diagnostics.

Workers claim with `SKIP LOCKED` and an expiring, uniquely identified lease.
Network calls run after commit. Only the current lease and configuration
revision can acknowledge a row; an old worker cannot acknowledge a newer
attempt. Configuration changes take effect on the next claim. An HTTP request
already in flight can still reach the former destination or use the former
keys, so allow an overlap window during rotation.

## Delivery

Delivery uses HTTPS POST and `application/cloudevents+json`, with the event UUID
as `webhook-id`. Following
[Standard Webhooks 1.0.0](https://github.com/standard-webhooks/standard-webhooks/blob/main/spec/standard-webhooks.md),
HMAC-SHA256 signs the exact `id.timestamp.body` bytes. Retries preserve the body
and ID while refreshing the Unix-second attempt timestamp and signature. During
rotation supply both old and new keys, accept either signature at the receiver,
then PUT only the new key after cutover. Receivers verify before decoding, reject
attempt timestamps outside the contract's +/-300-second window, and deduplicate
by `(source, id)`. A 2xx must acknowledge durable acceptance.

The client verifies TLS using system roots, optionally extended by the PEM file
`RAG_WEBHOOK_CA_FILE`. It never follows redirects or ambient HTTP proxies;
responses are bounded to 64 KiB and headers to 16 KiB. Allow outbound HTTPS to the
trusted console in deployment network policy. Authorized mTLS operators control
the destination; do not expose subscription management to tenant users.

## Retries and limits

Transport failures, 408, 429 and 5xx retry with exponential delay from 5 seconds,
capped at 15 minutes plus 0-25% jitter. Other non-2xx responses fail permanently.
Retry-After does not override this bounded schedule. Default limits are:

| Setting (all prefixed `RAG_`) | Default | Validation |
| --- | --- | --- |
| `WEBHOOK_POLL_INTERVAL` | `1s` | positive, at most 1 minute |
| `WEBHOOK_TIMEOUT` | `10s` | positive, at most 1 minute |
| `WEBHOOK_LEASE` | `30s` | greater than timeout, at most 10 minutes |
| `WEBHOOK_MAX_ATTEMPTS` | `24` | 1-100 |
| `WEBHOOK_DELIVERY_LIFETIME` | `24h` | greater than lease |
| `WEBHOOK_DELIVERY_RETENTION` | `168h` | positive |
| `CHANGE_AUDIT_RETENTION` | `2160h` | positive |
| `CHANGE_PUBLICATION_RETENTION` | `168h` | positive |

Attempt and lifetime limits also cover abandoned leases. Cancellation stops
claims and interrupts HTTP; interrupted work becomes available after its lease.
A receiver offline for an hour remains within the default retry schedule. Its
correct recovery still depends on polling the feed, or rebuilding on 410.

## Delivery status

`GET /v1/webhook-subscriptions/{subscriptionID}/delivery-status` exposes pending
and failed counts, unqueued retained event count, oldest pending and unqueued
fact times, last successful delivery time, enqueue sequence (a string), and
`history_lost_at`. It accepts no query parameters. The enqueue sequence is not
the console's replay checkpoint. If retention overtakes an idle subscription,
the worker records `history_lost_at` before advancing to the retained floor;
that sticky marker calls for consumer reconstruction. Monitor it, nonzero failed
counts and increasing oldest-event age. Status reads contain no signing secrets
or event bodies. Counts of terminal failures decrease when retention purges them.

Each attempt logs subscription/event IDs, attempt, fixed result code, duration,
queue age and event age. Aggregate successful `event_age_ms` values for a p95
latency measure; polling interval alone is not an end-to-end SLA under backlog,
retries or slow receivers. The status endpoint exposes lag even when no delivery
succeeds. No metrics dependency or generic job engine is introduced.

## Migration and maintenance

In production, run migrations separately, set `RAG_DATABASE_AUTO_MIGRATE=false`
and keep owner credentials out of runtime processes.
Rolling back `000011_webhooks` destroys subscriptions, secrets, queue rows and checkpoints;
stop workers first. It preserves the event feed and resource data. The managed
worker performs audit/publication, orphan-principal and terminal-delivery
maintenance at startup and hourly. Review retention values for the deployment
before first startup, and protect database backups containing signing secrets.
