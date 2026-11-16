# Epic 5: indexing

## Scope

Epic 5 splits, embeds and indexes the text that extraction obtains, and
tracks the indexing state of each document. It covers the embedding port and
its adapter, the indexing profiles and their index storage, the work queue
and the pipeline that runs extraction, chunking, embedding and indexing for
one document, reindexing without a source change, and the Indexing screen.

It adds no search screen (epic 7), no retrieval for Chat (epic 8), no
collection (epic 6), and no quality tuning (epic 10).

## Choices

### Source of embeddings

- Embeddings come from `indecis-serve`, the HTTP server of indecis, over its
  OpenAI-compatible `/v1/embeddings` endpoint. RAG does not call Xolo for
  embeddings: Xolo stays the model gateway of Chat, and may consume the MCP
  server after the MVP ([epic 8 review](08-exposure.md#mcp-server)).
- The embedding port belongs to the indexing context
  (`internal/core/indexing`): a batch of texts in, one vector per text out,
  for the model of a profile. One driven adapter implements it over the
  OpenAI embeddings API, so another endpoint that speaks it can replace
  indecis-serve without touching the core.
- The operator runs indecis-serve in their own infrastructure and serves the
  model of the active profile under the model name the profile records, for
  instance `indecis-serve -model bekko-embedding-v1-a25m=<dir> -api-key ...`.
- The adapter checks every response: as many vectors as texts, the model the
  profile names, and exactly the dimension of the profile. A mismatch is an
  error, never a truncation; amoxtli would otherwise truncate a longer vector
  in silence.

### Service identity and accounting

- Background calls carry no member token. Their identity is the deployment:
  one bearer key, the `-api-key` of indecis-serve, read from
  `RAG_EMBEDDING_API_KEY`. The key is a secret: it never appears in a log, a
  response, an audit fact or an error.
- The endpoint is operator configuration, not tenant input, so the connector
  dialer (`netguard`) does not apply to it. It must use `https`, except for a
  loopback host or in the `development` environment, since the key travels
  in the `Authorization` header.
- The same key embeds search queries when retrieval uses the vector leg
  (epic 8), so documents and queries of one profile always meet the same
  model.
- indecis-serve runs on the operator's CPUs and bills nothing, so there is no
  gateway accounting. RAG logs, for each document it indexes, its tenant,
  organization, passage count, token count (`usage.prompt_tokens`) and
  duration. Counters per organization belong to the epic 9 review.

### Indexing profiles

- A profile fixes everything that changes the passages or their vectors:
  - the extraction pipeline version, raised when an extractor change alters
    the text it yields; it records which extraction a profile was built
    with, and one deployed extractor serves every profile;
  - the chunking strategy and its parameters;
  - the embedding model, its name at the endpoint and its vector dimension;
  - the amoxtli options that shape the index: text search configuration and
    maximum chunk size.
- A profile has an immutable name and version, such as `bekko-a25m-384` and
  `1`, written `bekko-a25m-384-v1`. A profile is never changed in place: any
  change is a new version. Profiles are global, not tenant data: a numbered
  migration registers each one in an `index_profiles` table, with a short
  storage number, and the code holds its definition. A worker refuses to
  start while a registered profile is one its binary does not define, or
  defines with another storage number or dimension, so the release that
  defines a profile ships with, or before, the migration that registers it.
- The first profile is `bekko-a25m-384-v1`: extraction pipeline 1, the
  chunking below, `bekko-embedding-v1-a25m` (MIT) at 384 dimensions, read
  up to 512 tokens a text (`indecis-serve -max-len 512`), and amoxtli in its
  `simple` text configuration with its default `MaxWords` of 2,000, which
  makes it cut a section longer than 12,000 characters. On the indecis
  benchmarks it is the best compromise within one
  language, at about 3,300 tokens a second per core.
- The deployment chooses the target profile with `RAG_INDEX_PROFILE`, among
  the registered ones. Choosing per organization is deferred.

### Index storage per profile

- amoxtli keeps one vector column of a fixed dimension, in tables with fixed
  names. Two profiles therefore never share a schema: each tenant has one
  index schema per profile, `idx_<tenant hex>_p<storage number>`, such as
  `idx_<32 digits>_p1`, within the 63 bytes of a PostgreSQL name. This is the
  profile suffix epic 1 left room for.
- The migration owner creates them, as in epic 1: the migration that
  registers a profile creates its schema for every tenant, and the tenant
  trigger creates one for every registered profile not retired. The
  application role still holds `CREATE` on index schemas only.
- The function that derives a schema name, and the name patterns the purge
  hook and the migrations check, gain the profile suffix (#35).
- The profile-less schema of epic 1 (`idx_<tenant hex>`) holds full-text
  passages with a 768-dimension placeholder column, and nothing has written
  product content to it, since no pipeline existed. Migration 000029 (#35)
  drops it when its chunk, link and metadata tables are absent or empty and
  it holds no table amoxtli does not create, and aborts with a hint
  otherwise.
- The index port takes the profile with the scope. The adapter keeps one
  pool per tenant and profile in use, two connections at most as in epic 1,
  so a tenant being reindexed holds two pools. Its organization boundary,
  write barrier and document lock are unchanged. A delete names its
  profile; the removal of a document from the catalog deletes it under
  every profile schema of the tenant.
- The tenant and organization purges cover every profile schema of their
  scope.

### Active profile and coexistence

- Each organization records the profile its search reads, `serving`, and the
  profile being built for it, `building`, if any. A new organization serves
  the target profile from the start.
- The workers record `RAG_INDEX_PROFILE` as the target of the deployment
  (`index_target`) when they start, which the first catalog page of a new
  organization takes as its served profile, and the indexing worker
  reconciles every organization each minute (#37).
- When `RAG_INDEX_PROFILE` names a profile an organization does not serve,
  the worker starts building it for that organization: every catalog entry
  gets a task for the new profile, at reindex priority. Meanwhile each
  content change is indexed under both profiles, so the serving index stays
  current. A third target replaces a build in progress, which is cancelled.
- When every task of the building profile of an organization is final, the
  organization serves it in one transaction, and the tasks of the old
  profile are deleted. Search therefore reads exactly one profile before,
  during and after the switch.
- A build task that failed because its source did not answer
  (`unreachable`, `address_refused`, `credential_refused`,
  `credential_missing`) is not final for the switch: it is queued again
  after `RAG_INDEXING_MAX_BACKOFF`, with fresh attempts, until its source
  answers or is disabled, so an outage of a source during a build delays the
  switch instead of dropping its documents. A build task that failed for one
  document while its source answers (`permission_missing`,
  `location_missing`, an extraction `timeout`, `embedding_refused`) keeps
  the ordinary policy: it is retried with backoff up to
  `RAG_INDEXING_MAX_ATTEMPTS` attempts in all, then is final. A build task
  failed for a permanent reason is final: that document leaves search at the
  switch, as it would on a new revision, since its final failure deletes it
  from the index of the profile being built, which may hold passages of an
  earlier build; and the Indexing screen lists it as failed with its reason.
  The build progress shows these failures before the switch. The tasks of a
  disabled source do not hold the switch; they run when it is enabled again.
- Naming the serving profile again in `RAG_INDEX_PROFILE` cancels a build:
  `building` is cleared, its tasks are deleted, and what it already wrote
  stays in its schema until the profile is retired. An organization that
  already switched no longer serves the named profile, so it builds it
  again: a cancel after a partial switch rolls those organizations back
  through a build, while search keeps reading their current profile.
- Retiring a profile is a deliberate step, never a side effect: an operator
  command, `rag index retire-profile`, run as the migration owner, deletes
  the tasks of a profile, drops its schemas and marks it retired. It refuses
  the target profile, the target the worker recorded, and a profile that an
  organization serves or builds, and locks the organization states so that
  no build of it starts meanwhile. Workers may run: a profile retired after
  they started has no task to claim, and the removal of a document skips
  its missing schemas; restarting them drops it from their profiles in use.
- A reindex under the same profile, from the Indexing screen, queues every
  entry of the organization again, at reindex priority; the passages of a
  document are replaced document by document, within the same vector space.

### Chunking

Chunking runs in memory, between extraction and embedding, on the pages and
paragraphs extraction returns. The rules of the first profile:

- Paragraphs are read in order across pages. A heading starts a new passage
  and updates the heading path: the headings above it, one per level.
- Paragraphs join the current passage while it holds at most 300 words; the
  paragraph that would pass the bound starts the next passage. Page breaks
  do not cut a passage.
- A paragraph longer than 300 words is cut at sentence ends, or at word
  boundaries when a sentence is longer, into pieces of at most 300 words; two
  pieces of one paragraph overlap by 40 words. Passages that come from
  different paragraphs never overlap.
- The text of a passage, embedded and indexed alike, is its heading path on
  one line, then its paragraphs. A page with only a heading yields no
  passage of its own: the heading joins the path of what follows.
- A CSV record, a code block or an OCR page is a paragraph like any other.
- A passage also holds at most 1,800 bytes, heading path included; the
  heading path keeps the nearest headings within 200 bytes. A passage over
  either bound is cut as a long paragraph is; a piece still over 1,800
  bytes, such as one long token, is cut at the last character boundary
  within the bound. On French or English prose
  that is about 450 tokens, under the 512 the model reads. Text that turns
  into more tokens per byte, such as numbers, symbols or some code, can pass
  512 tokens: indecis-serve then embeds its first 512 tokens, and the stored
  text, which full-text search reads in full, keeps the rest. This bounded
  gap is accepted for the first profile; counting tokens with the model's
  tokenizer is a later profile's choice.
- The largest passage of a profile stays under the cut size of its amoxtli
  options, 12,000 characters for the first one, so amoxtli never cuts it
  again and the stored text, which amoxtli trims of its outer spaces, is the
  embedded text.
- The identifier of a passage is its position in the document followed by
  its first page, such as `12-p3`, so a result can name its page.
- A document with no text, such as a blank scan, has no passage: its task
  deletes the document under its own profile only, which removes the
  passages it had there, and it is indexed with none. The passages of the
  other profile are untouched, since its pipeline may yield text. A document that would
  yield more than `RAG_INDEXING_MAX_PASSAGES` passages fails with
  `too_many_passages`.

### Persisted content

- The index keeps, per passage, its text (epic 1), its vector and its
  identifier, under one profile schema, scoped by the organization as
  in epic 1. Extracted text is never persisted (epic 4): a retry and a
  reindex read the source again.
- A vector is document-derived data: it can reveal its text. It is protected
  like the passage text: never logged, never in a response, removed with its
  document and by the purge of its owner.
- Queue tasks hold identifiers, revisions, profile, state, reason, attempts,
  times and lease: never text, a vector, a credential or a provider message.
- Index content leaves the export of an organization: it is derived from the
  sources and rebuilt by a reindex. The export of the catalog stays with #59
  and the epic 9 review.

### Work queue

- Indexing is a loop of the `worker` command, as `rag_app`, over a PostgreSQL
  table of tasks, as for synchronization. The table has no row-level
  security and holds one task per catalog entry and profile; the worker
  reads and writes the catalog under the tenant context, with the write
  barrier. No job engine and no new role are added.
- A task is queued in the transaction of the catalog change that needs it:
  each committed page queues the task of each of its entries, at the
  revision synchronization gave the entry, for the serving and the building
  profile, and queues again a task whose revision is older. A task at the
  current revision keeps its state. Since every discovery walks the whole
  catalog, the catalog that existed before the queue, or before a profile,
  is queued by the next synchronization of each source; an entry being
  removed is in no page, so nothing queues it again. A page locks the state
  of its organization before its entries, so a build that starts beside it
  never misses its entries.
- The worker claims a due task with `FOR UPDATE SKIP LOCKED` and a lease of
  `RAG_INDEXING_LEASE`, in a short transaction; the work runs outside it.
  While the task runs, the worker renews the lease every third of its length,
  so a 10-minute extraction keeps it; a renewal that fails stops the task.
  Each commit checks that the lease is still its own, so a worker that lost
  its lease commits nothing.
- Changes come before reindex tasks, then the earliest due. One worker runs
  at most `RAG_INDEXING_CONCURRENCY` tasks, and at most
  `RAG_INDEXING_TENANT_CONCURRENCY` tasks of one tenant run at once across
  all workers, counted as for synchronization, so a tenant reindexing a
  large catalog cannot hold every slot.
- A suspended tenant or organization, or a disabled source, pauses its
  tasks: none is indexed. The claim reads the queue without the tenant
  context the sources need, so a paused task can be claimed: its first check
  gives it back, due after `RAG_INDEXING_MAX_BACKOFF`. A task in progress
  stops at its next stage, the
  check running before the extraction, the embedding and the index write,
  and returns to pending, and the index is kept. A pause that lands during
  one stage takes effect at the next: no lock is held across a call to the
  source or to the embedding service. Its index is kept and searched by
  nobody while the suspension lasts
  ([epic 7 review](07-search.md#suspension)).
- Removing a source, or a document after two discoveries omit it, deletes
  its tasks in the transaction that removes it, before its index content is
  deleted.

### Pipeline

For one claimed task:

1. read the entry; a revision other than the task's ends the task, since
   the newer revision has its own;
2. extract that revision through the extraction step (epic 4), which records
   its outcome on the entry and returns the text in memory;
3. chunk the text;
4. embed the passages, in batches of `RAG_EMBEDDING_BATCH_SIZE`, before any
   index write and outside every transaction;
5. replace the passages of the document in the profile's index, with the
   vectors already computed;
6. record the task indexed, and, for the serving profile, the content state
   `unchanged`.

- The index write makes no network call. amoxtli v0.19.0 embeds through its
  model client inside its write transaction and accepts no vector, so the
  adapter gives it a model client that serves the vectors computed at step 4
  for the exact passage texts, trimmed as amoxtli trims them, and fails on
  any other text, which rolls the write back. Its transactions therefore
  last the database work only, and a failed embedding leaves the earlier
  passages in place. amoxtli replaces a document in one transaction, so a
  failed write leaves them too.
- The index port changes accordingly: a passage carries its vector, and a
  document is written under a profile (#35, #36).
- A write is fenced: under the document lock, in the barrier transaction,
  the adapter checks that the task still exists, at the revision written and
  under the lease of the writer. A stale worker therefore cannot overwrite a
  newer revision, and a removal, which deletes the tasks before taking the
  same lock to delete the passages, cannot be undone by a write in flight.
- A task already indexed at its revision does nothing when delivered again,
  so the pipeline run twice on an unchanged document embeds nothing.
- Text lives in the memory of one task, from extraction to the index write,
  and never reaches a log or an error.

### Failure policy

- A failure of the document ends its task:
  - at once when it will not change on its own: an unsupported format, an
    extraction that failed with `too_large`, `too_many_pages`, `corrupted`
    or `ocr_unavailable`, or `too_many_passages`;
  - after `RAG_INDEXING_MAX_ATTEMPTS` attempts, with an exponential backoff
    from one minute to `RAG_INDEXING_MAX_BACKOFF` with jitter, when it can:
    an extraction `timeout`, a connector class, or `embedding_refused`, when
    the endpoint refuses a batch for its content (`413` or `422`). A `400`
    can also mean an unknown model or a request the adapter built wrong, so
    it counts as a configuration failure below, never as a document one.
  A failed task records the classified reason, and, for the serving profile,
  the content state `failed`. A new revision, a retry or a reindex queues it
  again.
- Any other failure of the embedding service never fails a document: an
  unreachable or slow endpoint, a server error, a rate limit, an
  authentication failure, an unknown model, a `400`, or a response with the wrong
  count, model or dimension.
  - The adapter retries a request that can succeed later, after a transport
    error, a timeout, a `408`, a `429` or a server error, up to three times,
    after 1, 2 and 4 seconds, or after the `Retry-After` it receives, 30
    seconds at most. The other failures are not retried.
  - A request lasts at most `RAG_EMBEDDING_TIMEOUT`, and one worker sends at
    most `RAG_EMBEDDING_CONCURRENCY` requests at once.
  - When the retries are spent, the task returns to pending without counting
    an attempt, and the worker stops claiming indexing tasks for a backoff
    from one minute to `RAG_INDEXING_MAX_BACKOFF`, so an outage does not
    churn the queue.
  - Nothing is deleted: the catalog and the earlier passages stay.
  - An authentication failure, an unknown model, a `400`, or a wrong count,
    model or dimension will not clear without the operator: each pause logs it at
    error level with its class. The Indexing screen does not show it, and
    the documents stay pending, until the epic 9 review decides how an
    outage is shown.
- A failure of the deployment, such as a store error, follows epic 4: it is
  returned, never recorded on the document, and the task is retried after
  its lease.
- Without `RAG_EMBEDDING_URL`, indexing is off: no task is claimed, and the
  documents stay pending.

### Indexing states

- A task is `pending`, `indexing` while leased, `indexed` or `failed`, with
  a classified reason when failed: an extraction reason, a connector class,
  `too_many_passages` or `embedding_refused`. No other embedding failure is
  a document reason.
- The Indexing screen requires `manage_sources`, like the Source screens. It
  shows, for the organization, the totals by state of the serving profile,
  the progress of a profile being built, the failed documents with their
  reason, and two actions with confirmation: retry the failed documents of
  the served and of a building profile, which queues those tasks again with
  fresh attempts and nothing else, and reindex the organization under its
  serving profile. While work runs, the progress is refreshed in place in a
  polite live region that holds no control (#38).

### Settings

| Variable | Default | Rule |
| --- | --- | --- |
| `RAG_INDEX_PROFILE` | `bekko-a25m-384-v1` | a registered profile, not retired |
| `RAG_EMBEDDING_URL` | empty (indexing off) | absolute base URL, to which `/v1/embeddings` is added, without userinfo, query or fragment; `https` except for a loopback host or in development |
| `RAG_EMBEDDING_API_KEY` | empty | at most 1 KiB of visible ASCII; requires `RAG_EMBEDDING_URL`; never logged |
| `RAG_EMBEDDING_TIMEOUT` | `60s` | 1 second to 10 minutes |
| `RAG_EMBEDDING_BATCH_SIZE` | `32` | 1 to 2048 |
| `RAG_EMBEDDING_CONCURRENCY` | `2` | 1 to 64 |
| `RAG_INDEXING_CONCURRENCY` | `2`, or `RAG_EXTRACTION_CONCURRENCY` when lower | 1 to `RAG_EXTRACTION_CONCURRENCY` |
| `RAG_INDEXING_TENANT_CONCURRENCY` | `1` | 1 to `RAG_INDEXING_CONCURRENCY` |
| `RAG_INDEXING_LEASE` | `5m` | 1 to 30 minutes |
| `RAG_INDEXING_MAX_ATTEMPTS` | `5` | 1 to 20 |
| `RAG_INDEXING_MAX_BACKOFF` | `1h` | 1 minute to 24 hours |
| `RAG_INDEXING_MAX_PASSAGES` | `10000` | 100 to 100,000 |

The `RAG_EMBEDDING_*` variables come with #34, `RAG_INDEX_PROFILE` with #35,
and the `RAG_INDEXING_*` ones with #36.

### Personal data

- Passage text goes to indecis-serve to be embedded. indecis-serve runs in
  the operator's infrastructure; if a third party runs it, it is a processor
  and appears in the processor inventory. It keeps no request content, and
  the operator deploys it without request logging.
- Vectors are derived personal data, like passage text, and leave with their
  document and their owner.
- Logs carry tenant, organization, entry and task identifiers, profiles,
  states, reasons, counts and durations only.

## Deferred

| Topic | Owner |
| --- | --- |
| Choosing the profile per organization | The review that asks for it, after the MVP |
| Embedding usage counters per organization | Epic 9 review |
| Whether the index of a suspended owner stays searchable | Settled: searched by nobody while it lasts, [epic 7 review](07-search.md#suspension) |
| Use of the vector leg in search and retrieval | Not in the Search screen, [epic 7 review](07-search.md#content-search); hybrid in retrieval, [epic 8 review](08-exposure.md#retrieval) |
| Showing an embedding service outage on the Indexing screen | Epic 9 review |

## Exit criteria

- An extracted document is split, embedded through indecis-serve and
  indexed under the target profile (#34, #35, #36).
- Adapter tests against a fake endpoint cover a success, a timeout, a rate
  limit with `Retry-After`, an authentication failure, an unknown model, a
  `400`, a batch refused for its content, and a wrong count, model or
  dimension; no log or error holds a text or the key (#34).
- Tests index one document under two profiles of different dimensions and
  prove that a search on one never returns passages of the other, and that a
  vector of the wrong dimension is refused (#35).
- Each document carries an indexing state; a failure is visible with its
  reason and retried within the limits (#36, #38).
- Chunking tests cover an empty text, a page with only a heading, a
  paragraph over 300 words, a passage under 300 words but over 1,800 bytes,
  a single token over 1,800 bytes, and a paginated OCR document; no passage passes either bound (#36).
- Tests interrupt the pipeline and resume it without duplicate passages, run
  it twice on an unchanged document and count no second embedding call, and
  prove that a stale worker writes nothing and that a removed document keeps
  no passage (#36).
- A profile change reindexes without any source change; search reads one
  profile before, during and after the switch; an empty extraction under
  the building profile, followed by a cancel, leaves the serving passages in
  place; a build task whose source does not answer holds the switch, and
  one refused for one document, such as `permission_missing` on a source
  that answers, becomes final after its attempts; a build is resumed and
  cancelled; retiring a profile is refused while it is in use (#37).
- The Indexing screen covers its states, an empty organization and a build
  in progress, in the full document and the HTMX fragment (#38).
- Logs hold no document content, no vector and no key.
- `make verify` passes, and `make docker-build` for the changes that touch
  the image.
