// Package amoxtli implements the indexing port with the PostgreSQL index of
// github.com/bornholm/amoxtli, one index per tenant and indexing profile.
//
// Each tenant has one index schema per profile, named by SchemaName, and one
// connection pool for each, whose search_path is that schema followed by
// public. The path is set when a connection opens and never changed, and a
// pool is never shared between tenants or profiles. amoxtli creates its
// tables there at first use, as the role of the pool, with a vector column
// of the dimension of the profile. The adapter creates no schema: it refuses
// a tenant whose schema does not exist. A schema dropped right after that
// check would send amoxtli to public, so the adapter relies on the pool role
// holding no CREATE on public. Migrations 000021 and 000029 create the
// schemas with their tenant and profile, and enforce that.
//
// A passage carries the vector the caller computed. A write checks every
// passage against its profile before touching the index: a vector of
// another dimension, or a passage longer than amoxtli stores uncut, is
// refused, so amoxtli never truncates a vector nor cuts a passage. amoxtli
// asks its model client for the vectors inside its write transaction, so
// each pool has three amoxtli indexes: the write index has a client that
// serves only the vectors bound to the write in flight and fails on any
// other text; the search index has none, so a keyword search embeds no query
// and runs the full-text ranking alone; and the hybrid index has a client
// that serves only the vector the caller bound to its query. HybridSearch
// runs both rankings on it, filtered alike and fused by amoxtli by
// reciprocal rank, each ranking 40 chunks deep at least so that a passage
// well placed in both is fused, and flattens the passages of the documents
// it returns with their fused scores, best first, cut to the limit: amoxtli
// scores a document by its best passage, so the best passages always lie
// among the documents it returns. The index never calls a model. A tenant
// pool turns plain index scans off: the HNSW index of amoxtli serves only
// those, and filters the candidates its scan collected, which the nearer
// chunks of other documents of the tenant schema can fill. The vector
// ranking therefore computes an exact distance for every chunk that passes
// the filter, applied through the metadata and collection tables, and sorts
// them; the planner may read every chunk of the tenant schema to do so, so
// its cost follows the corpus of the tenant, not only the readable
// documents. The HNSW index amoxtli maintains serves no query; approximate
// ranking at scale is left to the epic 9 review.
//
// A pool holds two connections at most, whatever the size of the
// application pool, and none once its index has been idle for a minute, so a
// tenant being reindexed under two profiles holds two pools. The first users
// of an index share one open, so they never hold more than one pool between
// them. An index runs two writes at a time: a write holds a transaction of
// the application pool, so the others wait before taking one.
//
// Inside a tenant schema the organizations share the tables, so the adapter
// is the organization boundary. Every document source is
// rag://<organization UUID>/<document identifier>, every passage belongs to
// the amoxtli collection named by the organization UUID, and every search is
// filtered by that collection. amoxtli filters nothing when no collection is
// given, which is why no method works without a scope.
//
// Each document records its identifier, the catalog entry, as the reserved
// metadata _rag_entry, which amoxtli filters by and never publishes. A search
// adds an In filter on it through SearchFiltered, inside the query of both
// legs, so the documents a member may not read never take a place in the
// limit. amoxtli reads an empty filter as no filter: the adapter refuses
// one, and one above domain.MaxSearchDocuments values, since each binds three
// parameters. A document written before the key matches no filter until it
// is indexed again, which migration 000035 queues.
//
// Passages reads the text of passages back from amoxtli_chunks, on the pool
// of the tenant schema, by document source and section and within the
// amoxtli collection of the organization: amoxtli offers no method for it,
// so the query is tied to its tables, and an amoxtli upgrade reviews it as a
// schema change.
//
// The index keeps passage text. This package never logs it and never puts it
// in an error.
//
// amoxtli replaces a document by deleting then inserting its rows, without
// locking it. Each write therefore holds an advisory lock on its document, in
// a transaction of the application pool kept open until amoxtli returns.
//
// That transaction is also the lifecycle write barrier, which amoxtli cannot
// join on its own connections. Before the document lock it takes the shared
// lifecycle lock, then refuses with ErrOwnerDeleted a tenant or an
// organization that is deleted or absent: the index has no foreign key to
// its owners, so a purged organization would otherwise accept passages
// again. Scheduling a deletion and purging take the lock exclusively, so
// they wait for the writes in flight and no write runs beside them. A write
// for a purged tenant, whose schema is gone, reports ErrOwnerDeleted as well.
// Searches and the first use of an index, which creates empty tables and
// runs a delete that matches no row, stay outside the barrier.
//
// amoxtli creates its tables on the first call of an index value and
// remembers a failure for good, so an index is published only after the
// first calls of its write, search and hybrid values succeeded; the first
// call of the hybrid value is a delete that matches no row, since a search
// would ask for the vector of its query. They hold an
// advisory lock on the schema, because two of them can collide on CREATE
// TABLE IF NOT EXISTS.
//
// Apply is the write of an indexing task: in the barrier transaction, before
// the document lock, it locks the row of the task FOR SHARE and refuses with
// ErrFenced a task that is gone, at another revision, or no longer leased by
// the writer. A removal deletes the task first, which waits for a write in
// flight, so a stale worker never undoes a newer revision or a removal. A
// document without passages is deleted.
//
// RetireTenant closes the pools and the indexes of a tenant, under every
// profile, once their operations in flight have returned. An index still
// opening at that moment is closed instead of published, so a retired tenant
// always gets a fresh index. An index whose tables disappear under an open
// pool is reported as storage unavailable and retired. See
// docs/implementation/01-indexing-foundation.md and
// docs/implementation/05-indexing.md.
package amoxtli
