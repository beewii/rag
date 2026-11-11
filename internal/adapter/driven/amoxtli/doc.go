// Package amoxtli implements the indexing port with the PostgreSQL index of
// github.com/bornholm/amoxtli, in full-text mode: no model client, so the
// vector leg is off.
//
// Each tenant has its own index schema, named by SchemaName, and its own
// connection pool whose search_path is that schema followed by public. The
// path is set when a connection opens and never changed, and a pool is never
// shared between tenants. amoxtli creates its tables there at first use, as
// the role of the pool. The adapter creates no schema: it refuses a tenant
// whose schema does not exist. A schema dropped right after that check would
// send amoxtli to public, so the adapter relies on the pool role holding no
// CREATE on public. Migration 000021 creates the schema with its tenant and
// enforces that.
//
// A tenant pool holds two connections at most, whatever the size of the
// application pool, and none once its tenant has been idle for a minute. The
// first users of a tenant share one open, so they never hold more than one
// pool between them. A tenant runs two writes at a time: a write holds a
// transaction of the application pool, so the others wait before taking one.
//
// Inside a tenant schema the organizations share the tables, so the adapter
// is the organization boundary. Every document source is
// rag://<organization UUID>/<document identifier>, every passage belongs to
// the amoxtli collection named by the organization UUID, and every search is
// filtered by that collection. amoxtli filters nothing when no collection is
// given, which is why no method works without a scope.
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
// Searches
// and the first use of a tenant, which only creates empty tables, stay
// outside the barrier.
//
// amoxtli creates its tables on the first call of an index value and
// remembers a failure for good, so an index is published only after that
// call succeeded. That call holds an advisory lock on the schema, because
// two of them can collide on CREATE TABLE IF NOT EXISTS.
//
// RetireTenant closes the pool and the index of a tenant whose schema is
// dropped, once its operations in flight have returned. An index still
// opening at that moment is closed instead of published, so a retired tenant
// always gets a fresh index. A tenant whose tables disappear under an open
// pool is reported as storage unavailable and retired. See
// docs/implementation/01-indexing-foundation.md.
package amoxtli
