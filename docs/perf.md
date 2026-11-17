# Indexing performance audit

## Context

About 1300 documents, mostly text and markdown, take far longer to index in RAG than in a test of the same building blocks on their own, which took about 40 s. This audit answers two questions: does indexing run in parallel, and where does the time go? It ends with the leads for speeding it up.

The diagnosis comes from reading the code. The estimates are inferences, not measurements.

## Short answer: is indexing parallel?

On paper yes; with the default settings, no for a given tenant:

- The indexing loop runs `RAG_INDEXING_CONCURRENCY` = 2 slots, each in a goroutine (`internal/core/indexing/pipeline/worker.go:100-135`).
- The claim caps the tasks leased per tenant at `RAG_INDEXING_TENANT_CONCURRENCY`, which defaults to **1** (`internal/adapter/driven/persistence/indexing_store.go:77`, `internal/config/config.go:141`). One tenant therefore indexes **one document at a time**, across all workers.
- Inside one document the stages run in sequence, with no overlap: Begin, extract, chunk, Begin, embed, Begin, write, Complete (`pipeline/worker.go:229-265`).
- The only multi-core computation is OCR within one page (`linalg.Parallel` over GOMAXPROCS), which does not apply to markdown. indecis-serve runs in its own process.

## Diagnosis, by decreasing impact

1. **A 1 s pause per document: the main cause.**
   - While one task holds slot 1, the loop takes slot 2 and claims. The tenant cap refuses the claim with `ErrNothingDue`.
   - The loop then sleeps `RAG_WORKER_POLL_INTERVAL` = 1 s (`pipeline/worker.go:117-128`). Nothing wakes it when the running task ends: there is no channel and no LISTEN/NOTIFY.
   - A markdown document takes a few tens of milliseconds, so throughput is about 1 document per second: **about 22 min for 1300 documents** instead of about 1 min of real work.
2. **The tenant cap of 1** serializes everything, however many cores the host has.
3. **Secondary caps of 2**, which will bind as soon as parallelism goes up:
   - the amoxtli pool of a tenant, `tenantPoolMaxConns = 2`, hard-coded (`internal/adapter/driven/amoxtli/adapter.go:32`), plus a semaphore of 2 writes per tenant;
   - `RAG_EMBEDDING_CONCURRENCY` = 2;
   - `MaxIdleConnsPerHost`, left at the Go default of 2 in `internal/adapter/driven/indecisserve/client.go:66-68`.
4. **One embedding call per document, never batched across documents** (`pipeline/worker.go:269-293`). For short markdown, each request carries only 1 to 5 texts, which leaves indecis-serve underused. A standalone test sends it large batches.
5. **Discovery runs in sequence:**
   - S3 sends one `HeadObject` per object, one after another (`internal/adapter/driven/s3/connector.go:107-117`): 1300 serial HEAD requests.
   - SMB opens a new session for every page and every document, and lists the tree again from the root on every page (`internal/adapter/driven/smb/connector.go:270-330`).
6. **Fixed costs per document.** These are minor today, but they will count once the pause is gone:
   - about 80 SQL round trips over about 13 transactions: three `Begin` checks, four extraction transactions, Apply and Complete;
   - amoxtli inserts passages one at a time, 2 INSERT statements per passage (external dependency).
7. **An incident can freeze a tenant for 5 min.** A deployment failure takes the `default` branch of `finish` (`pipeline/worker.go:323-327`), which keeps the lease. With a cap of 1, the tenant is blocked until the lease expires (`RAG_INDEXING_LEASE`, 5 min).

## Confirming without code changes

- Compare the `duration_ms` of the "document indexed" log line (`pipeline/worker.go:204`) with the time between two consecutive lines. About 50 ms of work with about 1 s between lines confirms the pause.
- `RAG_INDEXING_CONCURRENCY=1` already removes the pause: with as many slots as the cap, the loop waits for a free slot instead of sleeping.
- Try `RAG_INDEXING_CONCURRENCY=4 RAG_INDEXING_TENANT_CONCURRENCY=4 RAG_EMBEDDING_CONCURRENCY=4`. The amoxtli pool will still cap index writes at 2.

## Optimization plan

### Batch 1: wake the loop when a task ends

This is the main gain, for a small change:

- In `pipeline/worker.go`, `Run` creates a `finished` channel with a buffer of 1. Each task goroutine sends to it, without blocking, when `Process` returns.
- The idle wait selects on `ctx.Done()`, the `Poll` timer, or `finished`. This replaces `sleep(ctx, w.options.Poll)` at line 125 with a variant that also takes the channel.
- Tests go in the worker test file, with a capped fake store:
  - the next claim follows the end of the running task at once, not after `Poll`;
  - a genuine "nothing due" still waits `Poll`.

### Batch 2: useful parallelism by default

- New defaults for `RAG_INDEXING_CONCURRENCY` and `RAG_INDEXING_TENANT_CONCURRENCY` (`internal/config/config.go:141,303-305`), with config tests. The values are still open (see "Decisions before batch 2").
- `tenantPoolMaxConns` (`amoxtli/adapter.go:32`) becomes an adapter option derived from the tenant concurrency, instead of a hard-coded 2. Wire it through `internal/cli/indexing_worker.go` and `internal/cli/search.go`.
- `MaxIdleConnsPerHost` follows `Concurrency` in `indecisserve/client.go`.
- Check that indecis-serve actually serves concurrent requests in parallel. If it does not, raising `RAG_EMBEDDING_CONCURRENCY` gains nothing.
- Update `README.md`, `docs/implementation/05-indexing.md:241-245,364`, and every affected `doc.go`.

### Batch 3: batch embeddings across documents, after measuring batches 1 and 2

- In the `indecisserve` adapter, concurrent `Embed` calls are pooled into one request of up to `BatchSize` texts. The request is sent once it is full, or after a short delay.
- Only worth doing when parallelism is above 1 and measurements show embedding as the bottleneck.

### Batch 4: discovery

- S3: either send the `HeadObject` requests of one page in parallel, with a bound, or drop them: the extraction router already routes by extension (`internal/core/sources/extraction/router.go`).
- SMB: reuse the session across discovery and across document opens, and stop listing from the root on every page. This is a larger change, to handle separately.

### Batch 5: fixed costs per document, later

- Cut down the three `Begin` checks and the four extraction transactions. The invariant must hold: a pause is still checked before any content is sent or written.
- Batched inserts in amoxtli, to propose upstream to Bornholm/amoxtli.

## Decisions before batch 2

- The new defaults for `RAG_INDEXING_CONCURRENCY` and `RAG_INDEXING_TENANT_CONCURRENCY`. They must keep the documented fairness rule: a tenant reindexing a large catalog cannot hold every slot.
- Batches 3 and 4: decide on measurements.

## Verification

- A reproducible benchmark: 1300 markdown files in the local S3 (versitygw from `compose.yaml`) or Samba, under `make dev`.
- Measure the time from the start of synchronization to the last "document indexed" line, before and after each batch.
- Focused tests:
  - `go test ./internal/core/indexing/pipeline -run TestWorker`
  - `go test ./internal/config`
  - `go test ./internal/adapter/driven/indecisserve`
- Run `make verify` before closing each batch.
