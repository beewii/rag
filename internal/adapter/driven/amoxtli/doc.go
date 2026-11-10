// Package amoxtli implements the indexing port with the PostgreSQL index of
// github.com/bornholm/amoxtli, in full-text mode: no model client, so the
// vector leg is off.
//
// Each tenant has its own index schema, named by SchemaName, and its own
// connection pool whose search_path is that schema followed by public. The
// path is set when a connection opens and never changed, and a pool is never
// shared between tenants. amoxtli creates its tables there at first use, as
// the role of the pool. The adapter creates no schema: it refuses a tenant
// whose schema does not exist.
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
// RetireTenant closes the pool and the index of a tenant whose schema is
// dropped. amoxtli creates its tables once per index value, so a retired
// tenant always gets a fresh one. See
// docs/implementation/01-indexing-foundation.md.
package amoxtli
