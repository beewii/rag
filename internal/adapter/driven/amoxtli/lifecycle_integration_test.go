//go:build integration

package amoxtli

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/beewii/rag/internal/core/indexing/domain"
)

const (
	lifecycleActor   = "urn:rag:test:index-lifecycle"
	lifecycleRequest = "0123456789abcdef0123456789abcdef"
)

// scheduleDeletion deletes a tenant or an organization the way the
// provisioning API does: the resource is frozen until its purge.
func (f *indexFixture) scheduleDeletion(t *testing.T, kind, tenantID, id string) {
	t.Helper()
	if _, err := f.owner.Exec(context.Background(), `SELECT schedule_resource_deletion($1, $2, $3, $4, $5, 3600)`, kind, tenantID, id, lifecycleActor, lifecycleRequest); err != nil {
		t.Fatalf("schedule the deletion of %s %s: %v", kind, id, err)
	}
}

// purge confirms the export of a deleted resource, ages its deadline and runs
// the purge, in one transaction as the purge worker does.
func (f *indexFixture) purge(kind, tenantID, id string) error {
	ctx := context.Background()
	for _, statement := range []string{
		`SELECT confirm_resource_export($1, $2, $3, repeat('a', 64), '` + lifecycleActor + `', '` + lifecycleRequest + `')`,
		`UPDATE resource_deletions SET deleted_at = clock_timestamp() - interval '2 hours', purge_after = clock_timestamp() - interval '1 hour'
			WHERE resource_type = $1 AND tenant_id = $2 AND resource_id = $3`,
	} {
		if _, err := f.owner.Exec(ctx, statement, kind, tenantID, id); err != nil {
			return fmt.Errorf("prepare the purge: %w", err)
		}
	}
	var purged bool
	if err := f.owner.QueryRow(ctx, `SELECT purge_resource($1, $2, $3)`, kind, tenantID, id).Scan(&purged); err != nil {
		return err
	}
	if !purged {
		return errors.New("the resource was not due for purge")
	}
	return nil
}

// stored counts what the index tables hold for an organization: chunks,
// collection links and document metadata.
func (f *indexFixture) stored(t *testing.T, tenantID, organizationID string) (chunks, links, metadata int) {
	t.Helper()
	schema, err := SchemaName(tenantID, testProfile)
	if err != nil {
		t.Fatal(err)
	}
	prefix := "rag://" + organizationID + "/%"
	err = f.owner.QueryRow(context.Background(), fmt.Sprintf(`
		SELECT (SELECT count(*) FROM %[1]s.amoxtli_chunks WHERE source LIKE $1),
		       (SELECT count(*) FROM %[1]s.amoxtli_chunk_collections WHERE collection_id = $2),
		       (SELECT count(*) FROM %[1]s.amoxtli_document_metadata WHERE source LIKE $1)`, schema), prefix, organizationID).Scan(&chunks, &links, &metadata)
	if err != nil {
		t.Fatal(err)
	}
	return chunks, links, metadata
}

// seed indexes one document for the organization and gives it a metadata
// row, which amoxtli writes only for a document that carries metadata.
func (f *indexFixture) seed(t *testing.T, scope domain.Scope, text string) {
	t.Helper()
	ctx := context.Background()
	document := domain.Document{ID: "handbook", Passages: []domain.Passage{{ID: "p1", Text: text}}}
	if err := f.adapter.Replace(ctx, scope, testProfile, vectored(document)); err != nil {
		t.Fatal(err)
	}
	schema, err := SchemaName(scope.TenantID(), testProfile)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.app.Exec(ctx, fmt.Sprintf(`INSERT INTO %s.amoxtli_document_metadata (source, metadata) VALUES ($1, '{}')`, schema), source(scope.OrganizationID(), document.ID).String()); err != nil {
		t.Fatal(err)
	}
}

func TestIndexRefusesWritesForADeletedOrAbsentOwner(t *testing.T) {
	eachCluster(t, func(t *testing.T, fixture *indexFixture) {
		ctx := context.Background()
		tenantID := fixture.newTenant(t)
		deleted := mustScope(t, tenantID, fixture.newOrganization(t, tenantID))
		neighbour := mustScope(t, tenantID, fixture.newOrganization(t, tenantID))
		absent := mustScope(t, tenantID, randomUUID(t))
		frozenTenant := fixture.newTenant(t)
		frozen := mustScope(t, frozenTenant, fixture.newOrganization(t, frozenTenant))
		for _, scope := range []domain.Scope{deleted, neighbour, frozen} {
			fixture.seed(t, scope, "A maroon ledger.")
		}
		document := domain.Document{ID: "handbook", Passages: []domain.Passage{{ID: "p1", Text: "A rewritten ledger."}, {ID: "p2", Text: "A second page."}}}

		fixture.scheduleDeletion(t, "organization", tenantID, deleted.OrganizationID())
		fixture.scheduleDeletion(t, "tenant", frozenTenant, frozenTenant)
		for name, scope := range map[string]domain.Scope{"deleted organization": deleted, "absent organization": absent, "deleted tenant": frozen} {
			if err := fixture.adapter.Replace(ctx, scope, testProfile, vectored(document)); !errors.Is(err, domain.ErrOwnerDeleted) {
				t.Fatalf("replace for a %s = %v, want ErrOwnerDeleted", name, err)
			}
			if err := fixture.adapter.Delete(ctx, scope, testProfile, document.ID); !errors.Is(err, domain.ErrOwnerDeleted) {
				t.Fatalf("delete for a %s = %v, want ErrOwnerDeleted", name, err)
			}
		}
		// A frozen scope keeps what it held for its export.
		for name, scope := range map[string]domain.Scope{"deleted organization": deleted, "deleted tenant": frozen} {
			if chunks, links, metadata := fixture.stored(t, scope.TenantID(), scope.OrganizationID()); chunks != 1 || links != 1 || metadata != 1 {
				t.Fatalf("%s holds chunks=%d links=%d metadata=%d, want its first version", name, chunks, links, metadata)
			}
		}
		if chunks, _, _ := fixture.stored(t, tenantID, absent.OrganizationID()); chunks != 0 {
			t.Fatalf("an absent organization holds %d chunks", chunks)
		}
		// A refusal is not a storage failure: the tenants keep their pools.
		if len(fixture.adapter.tenants) != 2 {
			t.Fatalf("open tenants = %d, want both", len(fixture.adapter.tenants))
		}

		if err := fixture.adapter.Replace(ctx, neighbour, testProfile, vectored(document)); err != nil {
			t.Fatalf("replace for the live neighbour: %v", err)
		}
		if chunks, _, _ := fixture.stored(t, tenantID, neighbour.OrganizationID()); chunks != 2 {
			t.Fatalf("the live neighbour holds %d chunks, want 2", chunks)
		}
	})
}

func TestIndexPurgeRemovesTheStorageOfItsOwner(t *testing.T) {
	eachCluster(t, func(t *testing.T, fixture *indexFixture) {
		ctx := context.Background()
		tenantID, otherTenant := fixture.newTenant(t), fixture.newTenant(t)
		purged := mustScope(t, tenantID, fixture.newOrganization(t, tenantID))
		neighbour := mustScope(t, tenantID, fixture.newOrganization(t, tenantID))
		other := mustScope(t, otherTenant, fixture.newOrganization(t, otherTenant))
		// The three organizations hold a document under the same identifier.
		for _, scope := range []domain.Scope{purged, neighbour, other} {
			fixture.seed(t, scope, "A turquoise atlas.")
		}
		intact := func(name string, scope domain.Scope) {
			t.Helper()
			if chunks, links, metadata := fixture.stored(t, scope.TenantID(), scope.OrganizationID()); chunks != 1 || links != 1 || metadata != 1 {
				t.Fatalf("%s holds chunks=%d links=%d metadata=%d, want everything it indexed", name, chunks, links, metadata)
			}
			if ids := searchDocuments(t, fixture.adapter, scope, "turquoise"); len(ids) != 1 {
				t.Fatalf("%s finds %v, want its document", name, ids)
			}
		}

		// A member purge removes nothing from the index.
		if _, err := fixture.owner.Exec(ctx, `SELECT purge_product_resources('member', $1, $2)`, tenantID, randomUUID(t)); err != nil {
			t.Fatalf("member purge hook: %v", err)
		}
		intact("the organization before its purge", purged)

		fixture.scheduleDeletion(t, "organization", tenantID, purged.OrganizationID())
		if err := fixture.purge("organization", tenantID, purged.OrganizationID()); err != nil {
			t.Fatalf("purge the organization: %v", err)
		}
		if chunks, links, metadata := fixture.stored(t, tenantID, purged.OrganizationID()); chunks != 0 || links != 0 || metadata != 0 {
			t.Fatalf("a purged organization left chunks=%d links=%d metadata=%d", chunks, links, metadata)
		}
		intact("the neighbouring organization", neighbour)
		intact("the other tenant", other)
		// The purge leaves the tenant-wide BM25 statistics alone. That holds
		// only while they are empty, as they are with BM25 off.
		schema, err := SchemaName(tenantID, testProfile)
		if err != nil {
			t.Fatal(err)
		}
		var lexemes int
		if err := fixture.owner.QueryRow(ctx, fmt.Sprintf(`SELECT (SELECT count(*) FROM %[1]s.amoxtli_lexeme_stats) + (SELECT count(*) FROM %[1]s.amoxtli_lexeme_stats_meta)`, schema)).Scan(&lexemes); err != nil || lexemes != 0 {
			t.Fatalf("BM25 statistics hold %d rows, err=%v: decide what an organization purge does with them", lexemes, err)
		}
		if err := fixture.adapter.Replace(ctx, purged, testProfile, vectored(domain.Document{ID: "handbook", Passages: []domain.Passage{{ID: "p1", Text: "A turquoise atlas."}}})); !errors.Is(err, domain.ErrOwnerDeleted) {
			t.Fatalf("replace for a purged organization = %v, want ErrOwnerDeleted", err)
		}

		// An organization of a tenant the index never opened has no table.
		unusedTenant := fixture.newTenant(t)
		unused := fixture.newOrganization(t, unusedTenant)
		fixture.scheduleDeletion(t, "organization", unusedTenant, unused)
		if err := fixture.purge("organization", unusedTenant, unused); err != nil {
			t.Fatalf("purge an organization without index tables: %v", err)
		}

		fixture.scheduleDeletion(t, "tenant", tenantID, tenantID)
		if err := fixture.purge("tenant", tenantID, tenantID); err != nil {
			t.Fatalf("purge the tenant: %v", err)
		}
		var schemas int
		if err := fixture.owner.QueryRow(ctx, `SELECT count(*) FROM pg_namespace WHERE nspname = $1`, schema).Scan(&schemas); err != nil || schemas != 0 {
			t.Fatalf("a purged tenant left %d index schema: %v", schemas, err)
		}
		intact("the other tenant", other)
		// A replica that still holds the pool of the tenant and one that
		// never opened it refuse a write the same way.
		document := domain.Document{ID: "handbook", Passages: []domain.Passage{{ID: "p1", Text: "A turquoise atlas."}}}
		for _, replica := range []string{"with the pool of the tenant", "without it"} {
			if err := fixture.adapter.Replace(ctx, neighbour, testProfile, vectored(document)); !errors.Is(err, domain.ErrOwnerDeleted) {
				t.Fatalf("replace in a purged tenant, %s = %v, want ErrOwnerDeleted", replica, err)
			}
			if err := fixture.adapter.Delete(ctx, neighbour, testProfile, document.ID); !errors.Is(err, domain.ErrOwnerDeleted) {
				t.Fatalf("delete in a purged tenant, %s = %v, want ErrOwnerDeleted", replica, err)
			}
			fixture.adapter.RetireTenant(tenantID)
		}
		if _, err := fixture.adapter.Search(ctx, neighbour, testProfile, "turquoise", 10); !errors.Is(err, domain.ErrStorageUnavailable) {
			t.Fatalf("search in a purged tenant = %v, want ErrStorageUnavailable", err)
		}
	})
}

// rag_app owns the index tables, so anything it attached to them would run
// as the owner during a purge. The hook refuses such a table, and its failure
// rolls the whole purge back.
func TestIndexPurgeRollsBackWhenTheHookFails(t *testing.T) {
	eachCluster(t, func(t *testing.T, fixture *indexFixture) {
		ctx := context.Background()
		tenantID := fixture.newTenant(t)
		scope := mustScope(t, tenantID, fixture.newOrganization(t, tenantID))
		fixture.seed(t, scope, "An ochre lantern.")
		schema, err := SchemaName(tenantID, testProfile)
		if err != nil {
			t.Fatal(err)
		}
		fixture.scheduleDeletion(t, "organization", tenantID, scope.OrganizationID())

		for _, tc := range []struct{ name, plant, remove string }{
			{
				name: "trigger",
				plant: `CREATE FUNCTION %[1]s.planted() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN OLD; END $$;
					CREATE TRIGGER planted BEFORE DELETE ON %[1]s.amoxtli_chunks FOR EACH ROW EXECUTE FUNCTION %[1]s.planted()`,
				remove: `DROP TRIGGER planted ON %[1]s.amoxtli_chunks; DROP FUNCTION %[1]s.planted()`,
			},
			{
				name:   "rule",
				plant:  `CREATE RULE planted AS ON DELETE TO %[1]s.amoxtli_document_metadata DO ALSO SELECT 1`,
				remove: `DROP RULE planted ON %[1]s.amoxtli_document_metadata`,
			},
			{
				// The deletion of a chunk cascades here as rag_app: the
				// trigger would keep the links of the purged organization.
				name: "trigger on the collection links",
				plant: `CREATE FUNCTION %[1]s.planted() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NULL; END $$;
					CREATE TRIGGER planted BEFORE DELETE ON %[1]s.amoxtli_chunk_collections FOR EACH ROW EXECUTE FUNCTION %[1]s.planted()`,
				remove: `DROP TRIGGER planted ON %[1]s.amoxtli_chunk_collections; DROP FUNCTION %[1]s.planted()`,
			},
			{
				name: "collection links without their cascade",
				plant: `ALTER TABLE %[1]s.amoxtli_chunk_collections DROP CONSTRAINT amoxtli_chunk_collections_chunk_id_fkey,
					ADD CONSTRAINT amoxtli_chunk_collections_chunk_id_fkey FOREIGN KEY (chunk_id) REFERENCES %[1]s.amoxtli_chunks (id)`,
				remove: `ALTER TABLE %[1]s.amoxtli_chunk_collections DROP CONSTRAINT amoxtli_chunk_collections_chunk_id_fkey,
					ADD CONSTRAINT amoxtli_chunk_collections_chunk_id_fkey FOREIGN KEY (chunk_id) REFERENCES %[1]s.amoxtli_chunks (id) ON DELETE CASCADE`,
			},
			{
				// A cascade that validates but follows another column leaves
				// the links of the purged organization in place.
				name: "cascade on another column",
				plant: `ALTER TABLE %[1]s.amoxtli_chunk_collections DROP CONSTRAINT amoxtli_chunk_collections_chunk_id_fkey,
					ADD COLUMN planted bigint REFERENCES %[1]s.amoxtli_chunks (id) ON DELETE CASCADE`,
				remove: `ALTER TABLE %[1]s.amoxtli_chunk_collections DROP COLUMN planted,
					ADD CONSTRAINT amoxtli_chunk_collections_chunk_id_fkey FOREIGN KEY (chunk_id) REFERENCES %[1]s.amoxtli_chunks (id) ON DELETE CASCADE`,
			},
			{
				name:   "another table that reacts to the deletion of a chunk",
				plant:  `CREATE TABLE %[1]s.planted (chunk_id bigint REFERENCES %[1]s.amoxtli_chunks (id) ON DELETE SET NULL)`,
				remove: `DROP TABLE %[1]s.planted`,
			},
			{
				name:   "child table",
				plant:  `CREATE TABLE %[1]s.planted () INHERITS (%[1]s.amoxtli_chunks)`,
				remove: `DROP TABLE %[1]s.planted`,
			},
			{
				name:   "row security",
				plant:  `ALTER TABLE %[1]s.amoxtli_chunks ENABLE ROW LEVEL SECURITY`,
				remove: `ALTER TABLE %[1]s.amoxtli_chunks DISABLE ROW LEVEL SECURITY`,
			},
		} {
			if _, err := fixture.app.Exec(ctx, fmt.Sprintf(tc.plant, schema)); err != nil {
				t.Fatalf("%s: plant as rag_app: %v", tc.name, err)
			}
			err := fixture.purge("organization", tenantID, scope.OrganizationID())
			if err == nil || !strings.Contains(err.Error(), "is not the plain table amoxtli creates") {
				t.Fatalf("%s: purge = %v, want the hook to refuse the table", tc.name, err)
			}
			if chunks, links, metadata := fixture.stored(t, tenantID, scope.OrganizationID()); chunks != 1 || links != 1 || metadata != 1 {
				t.Fatalf("%s: a failed purge left chunks=%d links=%d metadata=%d, want everything", tc.name, chunks, links, metadata)
			}
			var organizations, deletions int
			err = fixture.asTenant(tenantID, func(tx pgx.Tx) error {
				return tx.QueryRow(ctx, `
					SELECT (SELECT count(*) FROM organizations WHERE id = $1),
					       (SELECT count(*) FROM resource_deletions WHERE resource_id = $1)`, scope.OrganizationID()).Scan(&organizations, &deletions)
			})
			if err != nil || organizations != 1 || deletions != 1 {
				t.Fatalf("%s: a failed purge left organizations=%d deletions=%d err=%v, want both rows", tc.name, organizations, deletions, err)
			}
			if _, err := fixture.app.Exec(ctx, fmt.Sprintf(tc.remove, schema)); err != nil {
				t.Fatalf("%s: remove as rag_app: %v", tc.name, err)
			}
		}

		if err := fixture.purge("organization", tenantID, scope.OrganizationID()); err != nil {
			t.Fatalf("purge once the tables are plain again: %v", err)
		}
		if chunks, links, metadata := fixture.stored(t, tenantID, scope.OrganizationID()); chunks != 0 || links != 0 || metadata != 0 {
			t.Fatalf("the retried purge left chunks=%d links=%d metadata=%d", chunks, links, metadata)
		}
	})
}

func TestIndexDeletionWaitsForAWriteInFlight(t *testing.T) {
	eachCluster(t, func(t *testing.T, fixture *indexFixture) {
		ctx := context.Background()
		tenantID := fixture.newTenant(t)
		organizationID := fixture.newOrganization(t, tenantID)
		scope := mustScope(t, tenantID, organizationID)
		document := domain.Document{ID: "doc", Passages: []domain.Passage{{ID: "p1", Text: "A crimson pennant."}}}
		// Open the tenant first: its first use takes a lock of its own.
		if ids := searchDocuments(t, fixture.adapter, scope, "crimson"); len(ids) != 0 {
			t.Fatalf("results = %v", ids)
		}
		schema, err := SchemaName(tenantID, testProfile)
		if err != nil {
			t.Fatal(err)
		}
		// The write takes the barrier, then waits for its document lock,
		// held here.
		key := documentLockKey(schema, organizationID, document.ID)
		if _, err := fixture.owner.Exec(ctx, `SELECT pg_advisory_lock(hashtextextended($1, 0))`, key); err != nil {
			t.Fatal(err)
		}
		unlocked := false
		unlock := func() {
			if unlocked {
				return
			}
			unlocked = true
			if _, err := fixture.owner.Exec(ctx, `SELECT pg_advisory_unlock(hashtextextended($1, 0))`, key); err != nil {
				t.Errorf("unlock: %v", err)
			}
		}
		t.Cleanup(unlock)

		written := make(chan error, 1)
		go func() { written <- fixture.adapter.Replace(ctx, scope, testProfile, vectored(document)) }()
		deadline := time.Now().Add(10 * time.Second)
		for {
			var waiting int
			if err := fixture.owner.QueryRow(ctx, `SELECT count(*) FROM pg_locks WHERE locktype = 'advisory' AND NOT granted`).Scan(&waiting); err != nil {
				t.Fatal(err)
			}
			if waiting > 0 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("the write never waited for the document lock")
			}
			time.Sleep(10 * time.Millisecond)
		}

		deleter, err := pgx.ConnectConfig(ctx, fixture.owner.Config())
		if err != nil {
			t.Fatal(err)
		}
		defer deleter.Close(ctx)
		deleted := make(chan error, 1)
		go func() {
			_, err := deleter.Exec(ctx, `SELECT schedule_resource_deletion('organization', $1, $2, $3, $4, 3600)`, tenantID, organizationID, lifecycleActor, lifecycleRequest)
			deleted <- err
		}()
		select {
		case err := <-deleted:
			t.Fatalf("the organization was deleted while a write was in flight: %v", err)
		case err := <-written:
			t.Fatalf("the write returned before the document lock was released: %v", err)
		case <-time.After(300 * time.Millisecond):
		}

		unlock()
		if err := <-written; err != nil {
			t.Fatalf("write in flight during the deletion: %v", err)
		}
		select {
		case err := <-deleted:
			if err != nil {
				t.Fatalf("delete the organization: %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("the deletion did not go through after the write returned")
		}
		if chunks, _, _ := fixture.stored(t, tenantID, organizationID); chunks != 1 {
			t.Fatalf("the write in flight left %d chunks, want 1", chunks)
		}
		if err := fixture.adapter.Replace(ctx, scope, testProfile, vectored(document)); !errors.Is(err, domain.ErrOwnerDeleted) {
			t.Fatalf("replace after the deletion = %v, want ErrOwnerDeleted", err)
		}
	})
}
