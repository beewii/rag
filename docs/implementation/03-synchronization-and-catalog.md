# Epic 3: synchronization and catalog

## Scope

Epic 3 keeps the document catalog of each source up to date. It covers the
catalog model, synchronization runs and their scheduling, the detection of
creations, modifications and deletions, the removal rule, and the Source
catalog and Sync runs screens.

It reads no document content (epic 4), indexes nothing (epic 5), and adds no
collection (epic 6) and no search (epic 7). It ingests no provider event.

## Choices

### Placement

- The catalog and synchronization belong to the sources context, as
  subpackages of `internal/core/sources`, next to the connector port they
  consume. A core context imports its own bounded context only, so a separate
  catalog context would need the connector port moved out of sources.
- The worker composes synchronization in `internal/cli`, like the other loops
  of the `worker` command.

### Catalog

- A catalog entry is one document of one source: the identifier the
  provider reports (the S3 key, the SMB path), its name, its path, its size,
  its content type when known, its modification time, its version, its
  fingerprint when the provider declares a reliable one, and its state. It
  holds metadata only: never content, extracted text, or a provider message.
- Entries carry `tenant_id`, `organization_id` and the source identifier,
  with composite foreign keys to the organization, forced row-level security,
  and tenant-leading indexes, and go through the tenant transaction helper.
  An entry is unique per source and provider identifier.
- Entries carry no foreign key to their source: a removed source leaves them
  to its cleanup (see Source removal). Every catalog write locks its source
  row and refuses an absent source, so no write lands after a removal.
- Every write takes the lifecycle write barrier and refuses a deleted owner
  (`LockLifecycleWrites`, `RequireLiveResource`). The catalog tables join
  `purge_product_resources`, which keeps its call to `purge_index_resources`.
- An entry has one of these states, which later epics read: `new`,
  `changed`, `unchanged`, `missing` (absent from one complete discovery), and
  `failed` when its last change could not be processed. A removed entry
  leaves the catalog.

### Change detection

- Synchronization compares what discovery reports for an item with what the
  catalog stored for it:
  - S3: the version identifier on a versioned bucket, the entity tag
    otherwise, with the size. An entity tag is a change indicator, never a
    content hash.
  - SMB: the last write time and the size. A rename is a removal and an
    addition, as the path is the identifier.
- A fingerprint replaces the comparison only when the connector declares
  `ContentFingerprint`; neither connector of the first batch does.
- A change of name or path alone updates the entry without marking its content
  changed. A change of version, size or fingerprint marks it `changed`, which
  later epics reprocess; an identical item stays `unchanged` and is not
  reprocessed.
- A connector that declares `IncrementalChanges` may later replace the full
  discovery with its change feed; neither connector of the first batch does,
  and no adapter emulates one.
- Reading a document keeps reading its current content: the port names no
  version. Content read after a change that discovery has not seen yet
  converges at the next discovery, which reports the new version and marks the
  entry changed again. A version argument on `Open` is deferred: SMB cannot read
  a past version.

### Provider notifications

- The MVP ingests no provider event. No connector declares `ChangeEvents`;
  S3-compatible services expose notifications unevenly, and SMB change notify
  needs a long-lived session per directory tree, which the SMB connector
  never keeps.
- Periodic discovery is the only detection path. An event, when one is added,
  only brings the next discovery forward and never replaces it. #24 keeps the
  receiving, authentication and replay design and is post-MVP.
- Provider events are inbound; the managed webhooks RAG already delivers are
  outbound and unrelated.

### Removal rule

- A discovery is reliable when it walked every page of the source without an
  error. A failed, cancelled, timed-out or partial run, and an unreachable
  source, remove nothing and change no entry state but their own run.
- A reliable discovery that omits an entry marks it `missing`. The entry
  leaves the catalog when the next reliable discovery omits it too; an entry
  seen again returns to its previous state. Two discoveries are needed
  because the SMB walk is live, not a snapshot: a file moved during one walk
  can be missed by it.
- A reliable discovery of an empty source is a valid result: it marks every
  entry missing, and a second one removes them.
- An entry leaves the catalog only after its index content is deleted
  (`Index.Delete` in the same tenant and organization scope), so a failure in
  between leaves an entry that the next run deletes again. Both deletions are
  idempotent.

### Scheduling

- Each active source of a live, active tenant and organization is synchronized
  every `RAG_SYNC_INTERVAL`, by the `worker` command. A source has at most one
  run in progress. A manual trigger from the Sync runs screen makes a source
  due at once; it never starts a second run.
- A disabled source is not synchronized and keeps its catalog. A suspended
  tenant or organization pauses the synchronization of its sources: no new
  run starts, a run in progress stops at its next page, and the catalog and
  cursors are kept. Polling resumes on reactivation. A deleted owner is
  refused by the write barrier and purged.
- A failed run makes its source due again after an exponential backoff,
  starting at one minute and capped at `RAG_SYNC_MAX_BACKOFF`, with jitter. A
  successful run resets it. A source unreachable for days records one failed
  run per attempt and never loses its catalog.
- One worker process runs at most `RAG_SYNC_CONCURRENCY` sources at once, and
  at most `RAG_SYNC_TENANT_CONCURRENCY` sources of one tenant at once across
  all worker processes, so one tenant cannot hold every slot.

| Variable | Default | Rule |
| --- | --- | --- |
| `RAG_SYNC_INTERVAL` | `1h` | 5 minutes to 24 hours |
| `RAG_SYNC_CONCURRENCY` | `4` | 1 to 64 |
| `RAG_SYNC_TENANT_CONCURRENCY` | `2` | 1 to `RAG_SYNC_CONCURRENCY` |
| `RAG_SYNC_LEASE` | `5m` | 1 to 30 minutes, longer than `RAG_SOURCE_DIAL_TIMEOUT` |
| `RAG_SYNC_MAX_BACKOFF` | `6h` | 1 minute to 24 hours |
| `RAG_SYNC_RUN_RETENTION` | `720h` | 1 hour to 10 years |

These variables do not exist yet: #22 adds them with these defaults and
rules.

### Run model

- A run is one synchronization of one source. It records its source, tenant
  and organization, its trigger (`scheduled` or `manual`), its state
  (`queued`, `running`, `succeeded`, `failed`, `cancelled`), its start, end
  and heartbeat times, its counters (items seen, new, changed, unchanged,
  missing, removed), the cursor of its last committed page, and, when it
  failed, a classified reason in the style of the connection test outcome.
  It never records a provider message, a credential, or a document name or
  path.
- A run processes one discovery page at a time. The catalog changes of a page
  and the cursor after it are committed in one transaction, so a run is
  idempotent page by page.
- A run whose worker stops, or whose lease expires, resumes from its last
  committed cursor. A cursor the provider refuses restarts the discovery from
  the first page; that run counts as reliable only if it then completes.
- Run history is kept `RAG_SYNC_RUN_RETENTION`, 30 days by default, and pruned
  by the worker. A run records counters, not one outcome per document: the
  catalog holds the state of each document.

### Run identity

- Synchronization is a fourth loop of the `worker` command, a process apart
  from `serve`. It runs as `rag_app`, never as the owner `rag` and never with
  `BYPASSRLS`. No new database role is added.
- Due sources are found through a schedule table without row-level
  security, as for the access email queue: it holds the source, tenant and
  organization identifiers, the next due time, the backoff state, and the
  lease. The worker claims a due source with `FOR UPDATE SKIP LOCKED` and a
  lease of `RAG_SYNC_LEASE`, renewed with each page, then reads and writes the
  source and its catalog under the tenant context, with the write barrier.
  #22 adds this table and its grants.
- A worker whose lease expired commits nothing more: each page commit checks
  that the lease is still its own, so a late worker cannot undo a newer run.
- The worker opens a credential only for the source it synchronizes, for the
  connector call, through the keyring of the composition root, as the
  connection test does. The worker therefore needs `RAG_SOURCE_CREDENTIAL_KEY`
  and `RAG_SOURCE_ALLOWED_NETWORKS`. The plaintext never outlives the call.

### Source removal

- Removing a source deletes its row and its credential at once, as epic 2
  decided, and records a cleanup task for it in the same transaction. The
  cleanup deletes the index content of its entries and then the entries, a
  page at a time, and is retried until done. Its runs and its schedule row go
  with it.
- A tenant or organization purge removes its catalog, runs, schedule rows and
  cleanup tasks through `purge_product_resources`, and its index content
  through `purge_index_resources`.

### Personal data

- Document names, paths and keys can identify a person; a cursor can hold a
  path. They appear in the data inventory as document-derived data. The
  catalog keeps them while the document is in the source, until a confirmed
  removal, the removal of the source, or the purge of its owner.
- Run records hold identifiers, counters, times and classified reasons only;
  they leave under `RAG_SYNC_RUN_RETENTION` or with their source.
- Logs carry source, run and entry identifiers and classified reasons only:
  never a name, a path, a cursor, a provider message or a credential.
- The catalog is organization data: the Source catalog and Sync runs screens
  require `manage_sources`, like the Sources screens.

## Deferred

| Topic | Decided in |
| --- | --- |
| Provider change events: receiving, authentication, replay | Post-MVP, #24 |
| A version argument on `Open`, to read the exact version a discovery reported | A later review, when a connector can honour it |
| Incremental change feeds, for a connector that declares them | The review of that connector |
| Export of the catalog and of run history | #59, with the epic 9 review |
| Whether the index of a suspended owner stays searchable | Epic 7 review |
| Whether indexing continues for a suspended owner | Epic 5 review |
| Inheriting native permissions from sources | A later extension |

## Exit criteria

- Catalog entries of another tenant or organization can be neither read nor
  changed, and a write for a deleted owner or a removed source is refused
  (#21).
- A connected source is synchronized every `RAG_SYNC_INTERVAL` by the worker,
  one run at a time, and a disabled source or a suspended owner is not
  synchronized (#22).
- An interrupted run resumes from its last committed page without duplicate or
  lost entries, and two runs of the same discovery give the same catalog
  (#22).
- An unchanged document is not marked changed; a change of version or size
  is (#23).
- A failed, partial or unreachable discovery removes nothing; an entry leaves
  the catalog after two reliable discoveries omit it, with its index content
  (#23).
- Removing a source deletes its catalog and index content through a cleanup
  that survives a restart (#22, #23).
- Each run is visible with its state, counters, duration and classified
  reason, and an administrator browses the catalog of a source (#25).
- Logs and run records hold no name, path, cursor, provider message or
  credential.
- `make verify` and `make docker-build` pass.
