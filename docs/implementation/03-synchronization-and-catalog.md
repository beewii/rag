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
- An entry has a content state, which later epics read: `new`, `changed`,
  `unchanged`, or `failed` when its last change could not be processed. It
  also records the last run that saw it and whether the last complete
  discovery missed it. Being missed is a marker, not a state: an entry seen
  again keeps its content state, so a pending change is never lost. A
  removed entry leaves the catalog.
- An entry has its own identifier, a UUID. Epic 5 indexes it under that
  identifier, which the index accepts; the provider identifier, which can
  hold characters the index refuses, is never an index document identifier.
- The catalog store keeps the content state synchronization gives it and
  derives none. A page is written in one upsert that keeps the UUID of a known
  entry, records the run that saw it and clears the missed marker; it records
  no audit fact. Marking missed and removal come with change detection (#23).
- A catalog write locks its source row `FOR KEY SHARE`, the weakest lock a
  source removal waits for, and source writes lock it `FOR NO KEY UPDATE`: an
  edit of a source never waits for a catalog write, and its removal does.
  Every catalog read requires the source, so the entries a removed source
  leaves are seen only by its cleanup.
- The last run that saw an entry is a required UUID without a foreign key:
  run history is pruned sooner than entries live.
- Text is stored as the provider reports it, in valid UTF-8 without NUL, and
  compared and ordered bytewise. Bounds: provider identifier and path 2048
  bytes, name and version 1024, content type 255, fingerprint 512. A page
  holding an item over a bound is refused whole: synchronization (#23) leaves
  such an item out of the catalog rather than stalling the source.
- The catalog of a source lists by path, then UUID, filtered by content state
  and missed marker. The next-page token is the UUID of the last entry, never
  a path; a token whose entry left the catalog is refused rather than
  skipping entries.

### Change detection

- Synchronization compares what discovery reports for an item with what the
  catalog stored for it:
  - S3: the version identifier on a versioned bucket, the entity tag
    otherwise, with the size. An entity tag is a change indicator, never a
    content hash.
  - SMB: the last write time and the size. A rename is a removal and an
    addition, as the path is the identifier.
- A fingerprint replaces the comparison only when the connector declares
  `ContentFingerprint`; neither connector of the first batch does. An item
  such a connector reports without a fingerprint falls back to the version
  and the size.
- A change of name or path alone updates the entry without marking its content
  changed.
- A change of version, size or fingerprint marks the entry `changed`, which
  later epics reprocess; an entry still `new` stays `new`, as it was never
  processed. An identical item keeps the state the catalog holds: an
  `unchanged` entry is not reprocessed, and a `new`, `changed` or `failed`
  one stays pending until a later epic processes it.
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

- A discovery is reliable when one run walked every page of the source
  without an error. Each page records what it saw as it commits: new,
  changed and unchanged entries, and the run that saw them. A failed,
  cancelled, timed-out or partial run, and an unreachable source, mark
  nothing missed and remove nothing.
- When a run completes a reliable discovery, the entries it did not see,
  those whose last run that saw them is not this one, are marked missed; no
  run keeps a list of what it saw. An entry already missed by the previous reliable discovery,
  and not seen by this one, leaves the catalog. An entry seen again loses
  the marker. The two discoveries are two distinct completed runs, and the
  second starts after the first ended, since a source has one run at a time.
  A run resumed after a lease expiry, or restarted from the first page after
  a refused cursor, is still one run and one discovery.
  Two are needed because the SMB walk is live, not a snapshot: a file moved
  during one walk can be missed by it.
- A reliable discovery of an empty source is a valid result: it marks every
  entry missed, and a second one removes them.
- A run that walked every page records it before its sweep: it first
  removes the entries the previous reliable discovery missed and it did not
  see, then marks missed the ones it did not see and ends, in one
  transaction. Removing first keeps an entry this run marks missed from being
  removed by the same run, even when its sweep is retried; an interrupted
  sweep resumes without walking the source again. A sweep deletes no index
  content once its source is disabled or edited; a removal whose index
  content is already deleted still completes, so no entry outlives it.
  Before deleting the index content of a batch, the sweep marks its entries
  for reprocessing: an entry whose removal stops halfway, and whose
  document comes back unchanged after an edit of the source, is processed
  again rather than kept without its index content.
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
  run starts, a run in progress stops at its next page and ends cancelled,
  and the catalog is kept. Polling resumes on reactivation with a new run. A deleted owner is
  refused by the write barrier and purged.
- A failed run makes its source due again after an exponential backoff,
  starting at one minute and capped at `RAG_SYNC_MAX_BACKOFF`, with jitter. A
  successful run resets it. A source unreachable for days records one failed
  run per attempt and never loses its catalog.
- One worker process runs at most `RAG_SYNC_CONCURRENCY` sources at once, and
  at most `RAG_SYNC_TENANT_CONCURRENCY` sources of one tenant run at once
  across all worker processes, so one tenant cannot hold every slot. A claim
  takes a transaction-scoped advisory lock on its tenant and counts the
  unexpired leases of that tenant in the schedule table before it leases a
  source; a tenant at its cap is skipped until a lease ends.

| Variable | Default | Rule |
| --- | --- | --- |
| `RAG_SYNC_INTERVAL` | `1h` | 5 minutes to 24 hours |
| `RAG_SYNC_CONCURRENCY` | `4` | 1 to 64 |
| `RAG_SYNC_TENANT_CONCURRENCY` | `2` | 1 to `RAG_SYNC_CONCURRENCY` |
| `RAG_SYNC_LEASE` | `5m` | 1 to 30 minutes, longer than `RAG_SOURCE_DIAL_TIMEOUT` |
| `RAG_SYNC_MAX_BACKOFF` | `6h` | 1 minute to 24 hours |
| `RAG_SYNC_RUN_RETENTION` | `720h` | 1 hour to 10 years |

- A run asks for 100 items per page, and one page of discovery lasts at
  most half the lease, so that a page commits, and renews the lease, before
  it expires.
- A manual trigger during a run starts no second run: the source is due again
  as soon as the run ends, and the next run records the manual trigger.

### Run model

- A run is one synchronization of one source. It records its source, tenant
  and organization, its trigger (`scheduled` or `manual`), its state
  (`running`, `succeeded`, `failed`, `cancelled`), its start, end
  and heartbeat times, its counters (items seen, new, changed, unchanged,
  newly missed, which counts the entries this run marked missed for the
  first time, and removed), and, when it failed, a classified reason in the style of
  the connection test outcome. It never records a provider message or a
  credential. A run is created running when a worker claims its source,
  so a due source has no run until then; a run that ends for an inactive
  source is cancelled. The reasons are the failure classes of a connection test,
  `credential_missing` for a source without a credential, and
  `credential_unavailable` for a credential no configured key opens.
- A run counts as changed the entries whose change it detected and as
  unchanged the identical ones, whatever state they keep.
- While a run is in progress, it keeps the cursor of its last committed page,
  so that it can resume. A cursor is opaque but can hold a path, as the SMB
  cursor does: it is document-derived data, cleared when the run ends, never
  shown on a screen and never logged.
- A run processes one discovery page at a time. The catalog changes of a page
  and the cursor after it are committed in one transaction, so a run is
  idempotent page by page.
- A run whose worker stops, or whose lease expires, resumes from its last
  committed cursor. A cursor the provider refuses restarts the discovery from
  the first page; that run counts as reliable only if it then completes. A
  source edited during its run restarts the same way, within the same run,
  since its cursor may describe another location. Both restarts reset the
  counters.
- A run that ends, whatever its outcome, does not resume: a failed source
  gets a new run after its backoff, which starts from the first page.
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
  connection test does. The worker therefore reads the same source
  configuration as `serve`: `RAG_SOURCE_CREDENTIAL_KEY` and
  `RAG_SOURCE_CREDENTIAL_RETIRED_KEYS`, so a rotation in progress opens
  every credential, `RAG_SOURCE_ALLOWED_NETWORKS`, and
  `RAG_SOURCE_DIAL_TIMEOUT`. The plaintext never outlives the call.

### Source removal

- Removing a source deletes its row, its credential and its runs at once,
  and turns its schedule row into a cleanup task in the same transaction,
  taking back the lease of a worker synchronizing it. The worker claims the
  task like a due source, deletes the index content of its entries and then
  the entries, a page at a time, retries it with backoff until done, then
  deletes the schedule row.
- A tenant or organization purge removes its catalog, runs, schedule rows and
  cleanup tasks through `purge_product_resources`, and its index content
  through `purge_index_resources`.

### Personal data

- Document names, paths and keys can identify a person; a cursor can hold a
  path. They appear in the data inventory as document-derived data. The
  catalog keeps them while the document is in the source, until a confirmed
  removal, the removal of the source, or the purge of its owner.
- Run records hold identifiers, counters, times and classified reasons; the
  cursor of a run in progress is cleared when it ends. They leave under
  `RAG_SYNC_RUN_RETENTION` or with their source.
- Logs carry source, run and entry identifiers and classified reasons only:
  never a name, a path, a cursor, a provider message or a credential.
- The catalog is organization data: the Source catalog and Sync runs screens
  require `manage_sources`, like the Sources screens.

### Catalog and Sync runs screens

Settled in #25.

- The page of a source gains a Synchronization section that links to its
  Catalog and Sync runs screens and offers Synchronize now for an active
  source; a disabled source shows that it is not synchronized instead.
  Every route requires `manage_sources`, like the Sources screens.
- The Catalog screen lists 50 documents per page by path, with their name,
  path, size, content type, modification time, content state and missed
  marker, filtered by content state and by the missed marker. The Sync runs
  screen lists 25 runs per page, the latest first, with their start time,
  trigger, state, duration, documents seen and classified reason; a run
  page adds every counter. Both page forward with a link back to the first
  page, and a page whose cursor left the list starts again from the first
  one rather than skipping entries.
- A run shows its classified reason only, never a provider message, and
  never its cursor. The screens do not refresh a run in progress on their
  own.
- Synchronize now makes the source due at once and returns to the Sync runs
  screen, which confirms the request; a run in progress finishes first.

## Deferred

| Topic | Decided in |
| --- | --- |
| Provider change events: receiving, authentication, replay | Post-MVP, #24 |
| A version argument on `Open`, to read the exact version a discovery reported | A later review, when a connector can honour it |
| Incremental change feeds, for a connector that declares them | The review of that connector |
| Export of the catalog and of run history | #59, with the epic 9 review |
| Whether the index of a suspended owner stays searchable | Settled: kept, and searched by nobody while it lasts, [epic 7 review](07-search.md#suspension) |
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
- A failed, partial or unreachable discovery marks nothing missed and
  removes nothing; an entry leaves the catalog after two completed reliable
  discoveries omit it, with its index content (#23).
- Removing a source deletes its catalog and index content through a cleanup
  that survives a restart (#22).
- Each run is visible with its state, counters, duration and classified
  reason, and an administrator browses the catalog of a source (#25).
- Logs hold no name, path, cursor, provider message or credential; a run
  holds no name, path, provider message or credential, and its cursor only
  while it is in progress.
- `make verify` and `make docker-build` pass.
