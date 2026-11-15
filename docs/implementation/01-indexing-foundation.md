# Epic 1: indexing foundation

## Scope

Epic 1 integrates amoxtli and vector-capable PostgreSQL into the multi-tenant
foundation: where index data lives, who owns its tables, how it is isolated,
and how it follows the resource lifecycle.

It adds no source, no extraction, no embedding provider, and no screen. Those
belong to epics 2 to 9.

## Choices

### Index isolation

- Each tenant has one PostgreSQL schema for its index. Its name is `idx_`
  followed by the 32 hexadecimal digits of the tenant UUID, in lower case. The
  name is derived, never read from a request. The index adapter and the purge
  hook apply the same rule, and one integration test covers both.
- Migration `000021` creates the schema with its tenant, in the same
  transaction, through a trigger on the tenant insert, and backfills the
  tenants that already exist. A schema already present under the name is
  replaced when it is empty; when it still holds objects the tenant creation
  fails, so a tenant never inherits the passages of an earlier one.
- Rolling migration `000021` back is refused while an index schema holds a
  table. It then drops the empty schemas.
- amoxtli reaches a tenant through a connection pool whose `search_path` is
  that schema followed by `public`. The path is set when a connection is
  opened and never changed afterwards, and a pool is never shared between
  tenants, so a connection never carries the scope of another request.
- Inside a tenant schema, the organizations of the tenant share the tables.
  The index adapter is the organization boundary. Every document source is
  `rag://<organization UUID>/<document identifier>`, and every passage belongs
  to the amoxtli collection whose identifier is the organization UUID, both in
  canonical lower case. Every search is filtered by that collection. amoxtli
  applies no collection filter when none is given, so the port offers no
  search without an organization. The purge hook selects the rows of an
  organization by the same source prefix, under the same integration test as
  the schema name.
- The tables carry no `tenant_id` or `organization_id` and no row-level
  security. Isolation of the index is enforced by the adapter and proven by
  integration tests on both test clusters, not by PostgreSQL policies.

amoxtli isolates instances through `search_path` only and takes a connection
pool, not a caller transaction. One schema per organization and shared tables
under row-level security were considered. The first multiplies schemas and
pools; the second needs changes in amoxtli.

### Schema ownership

- amoxtli creates its own tables at first use, in the tenant schema. The
  application role owns them. It holds `USAGE` and `CREATE` on each tenant
  index schema, and `CREATE` neither on `public` nor on the database.
  Migration `000021` revokes both from `PUBLIC` and from the application role,
  and aborts if the role still holds one, for instance through another role.
  Temporary objects stay allowed: PostgreSQL grants `TEMPORARY` to `PUBLIC`,
  they are local to a session, and revoking it would bind every role.
- The migration owner owns each index schema, and no other role holds a
  privilege on it.
- Besides its chunk, collection link, and document metadata tables, amoxtli
  always creates three BM25 statistics tables. With BM25 off, as in this epic,
  they hold only a change counter. Enabling BM25 later first requires deciding
  what an organization purge does with those tenant-wide statistics.
- This is the single exception to the rule that the database changes only
  through numbered migrations. Migrations still own the schema, its grants,
  the provisioning trigger, and the purge hook.
- The exception exists because amoxtli v0.19.0 always runs its DDL and cannot
  skip it. On PostgreSQL 18, a role limited to DML fails on that DDL even when
  the tables exist: `CREATE TABLE IF NOT EXISTS` needs `CREATE` on the schema,
  and `CREATE INDEX IF NOT EXISTS` and `ALTER TABLE ... ADD COLUMN IF NOT
  EXISTS` need ownership of the table.
- An amoxtli upgrade can change these tables at first use. Each upgrade is a
  dedicated change: read its schema changes, run the integration tests, and
  record the new version here.

### amoxtli surface

- Only `github.com/bornholm/amoxtli/index/postgres` is imported, with the
  `index` and `model` packages that carry its contract, pinned at v0.19.0.
  The facade, the GORM document store, the task runner, the
  converters, and every feature that calls a model are left out.
- That import compiles amoxtli, `bornholm/genai` (the model client interface),
  `whatlanggo`, `json-repair`, `pkg/errors`, and `rs/xid`. GORM, bleve, the
  SQLite build, tree-sitter, OpenTelemetry, and the MCP SDK stay out of the
  binary. pgx stays at v5.12.
- amoxtli is in its 0.x series: a minor version may break the API.
- This epic runs in full-text mode, without a model client. amoxtli still
  creates a `VECTOR(768)` column; it is a placeholder, not an indexing profile.

### Persisted text

The index stores the text of each indexed passage. This is the explicit
decision the document handling constraint asks for: full-text search and
snippets need it. That text never appears in logs and is removed by the purge
of its tenant or organization.

### Database platform

- Development, tests, and CI run `pgvector/pgvector:0.8.7-pg18`, pinned by
  digest.
- `vector` and `unaccent` are installed in `public` by an administrator before
  migrations run. `vector` is not a trusted extension, and the migration owner
  may not be a superuser. The migration checks that both are installed in
  `public` and fails with a clear message otherwise. amoxtli also runs
  `CREATE EXTENSION IF NOT EXISTS` for both at first use, as the application
  role: it does nothing when they exist and fails when they do not.
- In production, the operator installs pgvector and creates both extensions,
  as the deployment section of `README.md` describes.

### Resource lifecycle

- A tenant purge drops the tenant index schema inside the purge transaction.
  The pool and the amoxtli index of a purged tenant are closed and never
  reused: amoxtli creates its tables once per index value, and a tenant UUID
  can be provisioned again.
- An organization purge deletes the rows of that organization from the tenant
  schema, inside the purge transaction: its chunks, which cascade to their
  collection links, and its document metadata, which no foreign key ties to
  the chunks. The purge runs as the migration owner while the tables belong
  to the application role. The owner therefore inherits the application role:
  an administrator runs `GRANT rag_app TO rag WITH INHERIT TRUE, SET FALSE`
  before migration `000021`, which aborts without it. The membership covers
  the tables amoxtli creates later and gives runtime roles nothing. On
  PostgreSQL 18 a role without it can neither delete from those tables nor
  set default privileges for their owner, and the right to `SET ROLE` alone
  is not enough.
- The purge hook runs with `search_path` set to `pg_catalog`, so it qualifies
  the tenant schema and every amoxtli table it touches. Migration `000022`
  installs it. A tenant the index never opened has no table yet, and its
  organization purge skips them.
- The hook runs as `rag` on tables `rag_app` owns. On the two tables it
  deletes from, anything `rag_app` attached would run as `rag`. On the
  collection links, which the deletion of a chunk cascades to as `rag_app`,
  it could keep the links of a purged organization. The hook locks the three
  tables, then refuses one that is not the plain table amoxtli creates: a
  trigger, a rule, a row security policy, a child table, a `source` column
  that is not text, a cascade other than the one from the links to their
  chunk, or another foreign key onto these tables makes the purge fail and
  roll back.
- That check keeps code of `rag_app` from running as `rag` and catches a
  table shape the hook was not written for, such as one a later amoxtli
  version creates. It does not contain a hostile `rag_app`: that role creates
  tables in the schema and could copy passages into one. Only a tenant purge,
  which drops the schema, removes everything whatever the schema holds.
- A member purge removes nothing from the index.
- amoxtli writes on its own connections, so an index write cannot run inside
  the transaction of the lifecycle write barrier. The adapter therefore holds
  the barrier around it: it opens a transaction on the application pool, takes
  the shared lifecycle lock, checks that the tenant and the organization are
  live, and keeps that transaction open until the amoxtli write has returned,
  including when the request is canceled.
  Scheduling a deletion takes the exclusive lock, so it waits for index writes
  in flight, and no write starts once the owner is deleted. A purge therefore
  never runs beside a write for the scope it removes.
- The index has no foreign key to its owners, so the barrier also refuses a
  tenant or an organization that does not exist: a purged organization would
  otherwise accept passages nothing removes. A refused write reports
  `ErrOwnerDeleted` and leaves the tenant pool open. A write for a purged
  tenant reports it too, whether or not the replica still holds a pool for
  the dropped schema.
- Searches and the first use of a tenant stay outside the barrier. The first
  use only creates empty tables, and PostgreSQL serializes it with the drop
  of the schema.

### Connection budget

- Each tenant in use has one pool of two connections at most, whatever the
  size of the application pool. The pool keeps no minimum and closes a
  connection idle for one minute, so a tenant without index activity holds
  none. Both values are constants of the adapter until a consumer needs to
  tune them.
- The first users of a tenant share one open, so a burst on a tenant not yet
  opened holds one pool, not one per request.
- Each index write also holds one connection of the application pool for its
  duration, and so does the first use of a tenant. A tenant runs two writes
  at a time and the others wait before taking that connection, so one tenant
  holds two connections of the application pool at most.
- One replica therefore holds at most two connections per tenant with index
  activity in the last minute, plus its application pool, which must leave
  room for the index writes in flight. Nothing caps the number of tenants in
  use at once: the indexing queue of epic 5 bounds the writers.

## Deferred

| Topic | Decided in |
| --- | --- |
| Index identity per indexing profile and vector dimension. The schema name leaves room for a profile suffix. | Settled: one index schema per tenant and profile, [epic 5 review](05-indexing.md#index-storage-per-profile) |
| Export coverage of index content, before real content is indexed. | Settled: index content leaves the export, [epic 5 review](05-indexing.md#persisted-content) |
| Suspension. This epic adds no rule: the index data of a suspended tenant or organization is kept, and the write barrier refuses deleted owners only. Synchronization pauses for a suspended owner ([epic 3 review](03-synchronization-and-catalog.md#scheduling)); whether indexing continues and whether its index stays searchable. | Indexing pauses, [epic 5 review](05-indexing.md#work-queue); nobody searches it while it lasts, [epic 7 review](07-search.md#suspension) |

## Exit criteria

- The development stack, the test clusters, and CI run a PostgreSQL that
  provides pgvector and unaccent.
- A synthetic document indexed for one organization is found by that
  organization, and by no other organization or tenant, in an integration test
  that also runs on the restricted-owner cluster.
- The port offers no search without an organization, and a test proves it.
- A deletion waits for an index write in flight, and a write for a deleted
  tenant or organization is refused, in an integration test.
- Purging a tenant or an organization removes its index data, and a failure
  rolls the purge back.
- `make verify` and `make docker-build` pass.

The isolation criteria are the tests of
`internal/adapter/driven/amoxtli/isolation_integration_test.go`. They go
through the core port, and each names the isolation layer whose removal makes
it fail: the organization filter of the engine, or the schema of the tenant.
