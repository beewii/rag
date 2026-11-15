//go:build integration

package persistence

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/golang-migrate/migrate/v4"
	"github.com/jackc/pgx/v5"

	collections "github.com/beewii/rag/internal/core/collections/domain"
)

// collectionFixture reuses the tenants, organizations and administrators of
// the source fixture.
type collectionFixture struct {
	*sourceFixture
	collections    *CollectionStore
	a1, a2, b1     collections.Scope
	actorA, actorB collections.Actor
}

func eachCollectionCluster(t *testing.T, test func(t *testing.T, f *collectionFixture)) {
	eachSourceCluster(t, func(t *testing.T, base *sourceFixture) {
		// Collections hold a foreign key on their organization, which the
		// shared cleanup deletes; this cleanup runs first.
		t.Cleanup(func() {
			_, _ = base.owner.Exec(context.Background(), `ALTER TABLE collections NO FORCE ROW LEVEL SECURITY`)
			_, _ = base.owner.Exec(context.Background(), `DELETE FROM collections`)
			_, _ = base.owner.Exec(context.Background(), `ALTER TABLE collections FORCE ROW LEVEL SECURITY`)
		})
		f := &collectionFixture{sourceFixture: base, collections: NewCollectionStore(base.app)}
		f.a1, f.a2, f.b1 = collectionScope(t, sourceTenantA, sourceOrgA1), collectionScope(t, sourceTenantA, sourceOrgA2), collectionScope(t, sourceTenantB, sourceOrgB1)
		f.actorA = collections.Actor{UserID: base.actorA.UserID, RequestID: base.actorA.RequestID}
		f.actorB = collections.Actor{UserID: base.actorB.UserID, RequestID: base.actorB.RequestID}
		test(t, f)
	})
}

func collectionScope(t *testing.T, tenant, organization string) collections.Scope {
	t.Helper()
	scope, err := collections.NewScope(tenant, organization)
	if err != nil {
		t.Fatal(err)
	}
	return scope
}

func (f *collectionFixture) collectionFacts(t *testing.T, tenant, id, action string) int {
	t.Helper()
	var count int
	asTenant(t, f.owner, tenant, func(tx pgx.Tx) error {
		return tx.QueryRow(context.Background(), `SELECT count(*) FROM tenancy_events WHERE tenant_id=$1 AND subject_type='collection' AND subject_id=$2 AND action=$3`, tenant, id, action).Scan(&count)
	})
	return count
}

func (f *collectionFixture) countCollections(t *testing.T, tenant string) int {
	t.Helper()
	var count int
	asTenant(t, f.owner, tenant, func(tx pgx.Tx) error {
		return tx.QueryRow(context.Background(), `SELECT count(*) FROM collections WHERE tenant_id=$1`, tenant).Scan(&count)
	})
	return count
}

func TestCollectionStoreKeepsCollectionsInTheirOrganization(t *testing.T) {
	eachCollectionCluster(t, func(t *testing.T, f *collectionFixture) {
		ctx := t.Context()
		created, err := f.collections.Create(ctx, f.a1, f.actorA, collections.Collection{Name: "Contracts", Description: "Signed contracts"})
		if err != nil {
			t.Fatal(err)
		}
		if created.ID == "" || created.Name != "Contracts" || created.Description != "Signed contracts" || created.UpdatedAt.IsZero() {
			t.Fatalf("created = %+v", created)
		}
		if _, err := f.collections.Create(ctx, f.a1, f.actorA, collections.Collection{Name: "Board"}); err != nil {
			t.Fatal(err)
		}
		for name, scope := range map[string]collections.Scope{"a sibling organization": f.a2, "another tenant": f.b1, "another tenant naming the organization": collectionScope(t, sourceTenantB, sourceOrgA1)} {
			if _, err := f.collections.Get(ctx, scope, created.ID); !errors.Is(err, collections.ErrNotFound) {
				t.Fatalf("%s reads the collection: %v", name, err)
			}
			change := created
			change.Name = "Taken over"
			if _, err := f.collections.Update(ctx, scope, f.actorA, change, created.UpdatedAt); !errors.Is(err, collections.ErrNotFound) && !errors.Is(err, collections.ErrOwnerDeleted) {
				t.Fatalf("%s updates the collection: %v", name, err)
			}
			_ = f.collections.Delete(ctx, scope, f.actorA, created.ID)
			if listed, err := f.collections.List(ctx, scope); err != nil || len(listed) != 0 {
				t.Fatalf("%s lists %+v, %v", name, listed, err)
			}
		}
		if listed, err := f.collections.List(ctx, f.a1); err != nil || len(listed) != 2 || listed[0].Name != "Board" || listed[1].ID != created.ID {
			t.Fatalf("A1 lists %+v, %v, want both of its collections by name", listed, err)
		}
		// A scope naming an organization of another tenant matches no
		// organization row.
		if _, err := f.collections.Create(ctx, collectionScope(t, sourceTenantA, sourceOrgB1), f.actorA, collections.Collection{Name: "Elsewhere"}); !errors.Is(err, collections.ErrNotFound) {
			t.Fatalf("create under an organization of another tenant: %v", err)
		}

		// An unknown audit actor is an integrity failure, not a missing owner.
		stranger := collections.Actor{UserID: "93000000-0000-4000-8000-0000000000ff", RequestID: f.actorA.RequestID}
		if _, err := f.collections.Create(ctx, f.a1, stranger, collections.Collection{Name: "Unattributed"}); err == nil || errors.Is(err, collections.ErrNotFound) {
			t.Fatalf("create by an unknown actor: %v, want an integrity error", err)
		}

		// Names are unique per organization without case.
		if _, err := f.collections.Create(ctx, f.a1, f.actorA, collections.Collection{Name: "CONTRACTS"}); !errors.Is(err, collections.ErrConflict) {
			t.Fatalf("duplicate name: %v", err)
		}
		if _, err := f.collections.Create(ctx, f.a2, f.actorA, collections.Collection{Name: "Contracts"}); err != nil {
			t.Fatalf("same name in another organization: %v", err)
		}

		// The database bounds the fields as the domain does.
		asTenant(t, f.owner, sourceTenantA, func(tx pgx.Tx) error {
			for _, statement := range []string{
				`INSERT INTO collections (tenant_id, organization_id, name) VALUES ($1, $2, '')`,
				`INSERT INTO collections (tenant_id, organization_id, name) VALUES ($1, $2, repeat('a', 101))`,
				`INSERT INTO collections (tenant_id, organization_id, name, description) VALUES ($1, $2, 'Long', repeat('a', 501))`,
			} {
				if _, err := tx.Exec(ctx, `SAVEPOINT bound`); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, statement, sourceTenantA, sourceOrgA1); err == nil {
					t.Errorf("%s was accepted", statement)
				}
				if _, err := tx.Exec(ctx, `ROLLBACK TO SAVEPOINT bound`); err != nil {
					return err
				}
			}
			return nil
		})

		// The data plane role reads nothing without a tenant context.
		var visible int
		if err := f.app.QueryRow(ctx, `SELECT count(*) FROM collections`).Scan(&visible); err != nil || visible != 0 {
			t.Fatalf("collections visible without a tenant: %d %v", visible, err)
		}
	})
}

func TestCollectionStoreUpdatesAndRecordsFacts(t *testing.T) {
	eachCollectionCluster(t, func(t *testing.T, f *collectionFixture) {
		ctx := t.Context()
		created, err := f.collections.Create(ctx, f.a1, f.actorA, collections.Collection{Name: "Contracts", Description: "Signed contracts"})
		if err != nil {
			t.Fatal(err)
		}
		if f.collectionFacts(t, sourceTenantA, created.ID, collections.EventCreated) != 1 {
			t.Fatal("no creation fact")
		}

		same, err := f.collections.Update(ctx, f.a1, f.actorA, created, created.UpdatedAt)
		if err != nil || !same.UpdatedAt.Equal(created.UpdatedAt) || f.collectionFacts(t, sourceTenantA, created.ID, collections.EventUpdated) != 0 {
			t.Fatalf("identical update was not a no-op: %+v %v", same, err)
		}

		// A rename and a new description are one fact of one version.
		change := created
		change.Name, change.Description = "Old contracts", "Archived"
		updated, err := f.collections.Update(ctx, f.a1, f.actorA, change, created.UpdatedAt)
		if err != nil || updated.Name != "Old contracts" || updated.Description != "Archived" || !updated.UpdatedAt.After(created.UpdatedAt) {
			t.Fatalf("updated = %+v %v", updated, err)
		}
		if f.collectionFacts(t, sourceTenantA, created.ID, collections.EventUpdated) != 1 {
			t.Fatal("update fact missing")
		}
		if _, err := f.collections.Update(ctx, f.a1, f.actorA, change, created.UpdatedAt); !errors.Is(err, collections.ErrConflict) {
			t.Fatalf("update from a stale version: %v", err)
		}
		if _, err := f.collections.Create(ctx, f.a1, f.actorA, collections.Collection{Name: "Board"}); err != nil {
			t.Fatal(err)
		}
		taken := updated
		taken.Name = "board"
		if _, err := f.collections.Update(ctx, f.a1, f.actorA, taken, updated.UpdatedAt); !errors.Is(err, collections.ErrConflict) {
			t.Fatalf("rename to a taken name: %v", err)
		}
		missing := updated
		missing.ID = "93000000-0000-4000-8000-0000000000ee"
		if _, err := f.collections.Update(ctx, f.a1, f.actorA, missing, updated.UpdatedAt); !errors.Is(err, collections.ErrNotFound) {
			t.Fatalf("update of an absent collection: %v", err)
		}

		if err := f.collections.Delete(ctx, f.a1, f.actorA, created.ID); err != nil {
			t.Fatal(err)
		}
		if err := f.collections.Delete(ctx, f.a1, f.actorA, created.ID); err != nil {
			t.Fatalf("deleting an absent collection: %v", err)
		}
		if f.collectionFacts(t, sourceTenantA, created.ID, collections.EventDeleted) != 1 {
			t.Fatal("deletion fact missing, or recorded twice")
		}
		if _, err := f.collections.Get(ctx, f.a1, created.ID); !errors.Is(err, collections.ErrNotFound) {
			t.Fatalf("deleted collection read: %v", err)
		}

		// Facts and their publication carry identifiers only: no name, no
		// description.
		var key string
		var leaked int
		asTenant(t, f.owner, sourceTenantA, func(tx pgx.Tx) error {
			if err := tx.QueryRow(ctx, `SELECT resource_key::text FROM change_publication WHERE event_type='collection.created.v1' AND resource_key->>'collection_id'=$1`, created.ID).Scan(&key); err != nil {
				return err
			}
			return tx.QueryRow(ctx, `
				SELECT (SELECT count(*) FROM tenancy_events e WHERE e.subject_type='collection' AND e::text ~ '(ontracts|oard|rchived)')
				     + (SELECT count(*) FROM change_publication p WHERE p.resource_type='collection' AND p::text ~ '(ontracts|oard|rchived)')`).Scan(&leaked)
		})
		if key != `{"tenant_id": "`+sourceTenantA+`", "collection_id": "`+created.ID+`", "organization_id": "`+sourceOrgA1+`"}` || leaked != 0 {
			t.Fatalf("published key=%s, %d facts carry collection metadata", key, leaked)
		}
	})
}

func TestCollectionWritesAreRefusedForADeletedOwner(t *testing.T) {
	eachCollectionCluster(t, func(t *testing.T, f *collectionFixture) {
		ctx := t.Context()
		created, err := f.collections.Create(ctx, f.a1, f.actorA, collections.Collection{Name: "Contracts"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := NewLifecycleStore(f.provision).ScheduleDeletion(ctx, journalActor, "organization", sourceTenantA, sourceOrgA1, nil, time.Hour); err != nil {
			t.Fatal(err)
		}
		change := created
		change.Name = "Renamed"
		if _, err := f.collections.Create(ctx, f.a1, f.actorA, collections.Collection{Name: "Another"}); !errors.Is(err, collections.ErrOwnerDeleted) {
			t.Fatalf("create: %v", err)
		}
		if _, err := f.collections.Update(ctx, f.a1, f.actorA, change, created.UpdatedAt); !errors.Is(err, collections.ErrOwnerDeleted) {
			t.Fatalf("update: %v", err)
		}
		if err := f.collections.Delete(ctx, f.a1, f.actorA, created.ID); !errors.Is(err, collections.ErrOwnerDeleted) {
			t.Fatalf("delete: %v", err)
		}
		// The trigger refuses a direct write of the data plane role too.
		tx, err := f.app.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err := tx.Exec(ctx, `SELECT set_config('app.tenant_id', $1, true)`, sourceTenantA); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `UPDATE collections SET name='Direct' WHERE id=$1`, created.ID); !pgCode(err, "P7501") {
			t.Fatalf("direct write in a deleted organization: %v", err)
		}
		// A frozen collection stays readable, for its export.
		if item, err := f.collections.Get(ctx, f.a1, created.ID); err != nil || item.Name != "Contracts" {
			t.Fatalf("frozen collection = %+v, %v", item, err)
		}
		if _, err := f.collections.Create(ctx, f.a2, f.actorA, collections.Collection{Name: "Contracts"}); err != nil {
			t.Fatalf("sibling organization: %v", err)
		}
	})
}

func TestCollectionPurgeRemovesTheCollectionsOfItsOwner(t *testing.T) {
	eachCollectionCluster(t, func(t *testing.T, f *collectionFixture) {
		ctx := t.Context()
		for _, item := range []struct {
			scope collections.Scope
			actor collections.Actor
		}{{f.a1, f.actorA}, {f.a2, f.actorA}, {f.b1, f.actorB}} {
			if _, err := f.collections.Create(ctx, item.scope, item.actor, collections.Collection{Name: "Contracts"}); err != nil {
				t.Fatal(err)
			}
		}

		// A hook that forgets collections leaves their foreign key in the
		// way: the purge fails and rolls back.
		var hook string
		if err := f.owner.QueryRow(ctx, `SELECT pg_get_functiondef('public.purge_product_resources(text,uuid,uuid)'::regprocedure)`).Scan(&hook); err != nil {
			t.Fatal(err)
		}
		forgetful := strings.ReplaceAll(hook, "DELETE FROM public.collections", "PERFORM 1 FROM public.collections")
		if forgetful == hook {
			t.Fatal("the hook does not delete collections")
		}
		if _, err := f.owner.Exec(ctx, forgetful); err != nil {
			t.Fatal(err)
		}
		if err := f.purgeDue(t, "organization", sourceTenantA, sourceOrgA1); err == nil {
			t.Fatal("a purge that leaves collections behind succeeded")
		}
		if f.countCollections(t, sourceTenantA) != 2 {
			t.Fatal("a failed purge removed collections")
		}
		if _, err := f.owner.Exec(ctx, hook); err != nil {
			t.Fatal(err)
		}
		if count, err := NewLifecycleStore(f.worker).PurgeDue(ctx); err != nil || count != 1 {
			t.Fatalf("retried organization purge=%d %v", count, err)
		}
		if listed, err := f.collections.List(ctx, f.a1); err != nil || len(listed) != 0 {
			t.Fatalf("A1 keeps %d collections after its purge: %v", len(listed), err)
		}
		if listed, err := f.collections.List(ctx, f.a2); err != nil || len(listed) != 1 {
			t.Fatalf("the sibling organization lost its collections: %v", err)
		}

		if err := f.purgeDue(t, "tenant", sourceTenantA, sourceTenantA); err != nil {
			t.Fatalf("tenant purge: %v", err)
		}
		if f.countCollections(t, sourceTenantA) != 0 {
			t.Fatal("a purged tenant kept collections")
		}
		if listed, err := f.collections.List(ctx, f.b1); err != nil || len(listed) != 1 {
			t.Fatalf("the other tenant lost its collections: %v", err)
		}
	})
}

func TestCollectionMigrationExtendsAndRestoresThePurgeHook(t *testing.T) {
	for _, variable := range indexClusterVariables {
		t.Run(variable, func(t *testing.T) {
			databaseURL := os.Getenv(variable)
			if databaseURL == "" {
				t.Skip(variable + " is not set")
			}
			engine, owner, err := newMigrationEngine(context.Background(), databaseURL)
			if err != nil {
				t.Fatal(err)
			}
			if err := engine.Down(); err != nil && !errors.Is(err, migrate.ErrNoChange) && !errors.Is(err, migrate.ErrNilVersion) {
				t.Fatalf("clear database: %v", err)
			}
			t.Cleanup(func() {
				_, _ = owner.Exec(`UPDATE schema_migrations SET version=32, dirty=false WHERE dirty AND version=31`)
				_, _ = owner.Exec(`ALTER TABLE collections NO FORCE ROW LEVEL SECURITY`)
				_, _ = owner.Exec(`DELETE FROM collections`)
				dropIndexSchemas(owner)
				cleanupTenantData(owner)
				if err := engine.Down(); err != nil && !errors.Is(err, migrate.ErrNoChange) && !errors.Is(err, migrate.ErrNilVersion) {
					t.Errorf("cleanup migrations: %v", err)
				}
				_, _ = engine.Close()
				_ = owner.Close()
			})
			hook := func() string {
				t.Helper()
				var body string
				if err := owner.QueryRow(`SELECT prosrc FROM pg_proc WHERE oid = 'public.purge_product_resources(text,uuid,uuid)'::regprocedure`).Scan(&body); err != nil {
					t.Fatal(err)
				}
				return body
			}
			if err := engine.Steps(31); err != nil {
				t.Fatalf("migrate to 31: %v", err)
			}
			before := hook()
			if err := engine.Steps(1); err != nil {
				t.Fatalf("migrate to 32: %v", err)
			}
			after := hook()
			for _, kept := range []string{"DELETE FROM public.collections", "DELETE FROM public.indexing_tasks", "DELETE FROM public.sources", "public.purge_index_resources(kind, scope, target)"} {
				if !strings.Contains(after, kept) {
					t.Fatalf("hook after 000032 lacks %q: %q", kept, after)
				}
			}
			var public bool
			if err := owner.QueryRow(`SELECT has_function_privilege('public', 'public.purge_product_resources(text,uuid,uuid)', 'EXECUTE')`).Scan(&public); err != nil || public {
				t.Fatalf("hook executable by PUBLIC=%t %v", public, err)
			}
			var forced, appGrant, publicGrant bool
			if err := owner.QueryRow(`SELECT relforcerowsecurity, has_table_privilege('rag_app', 'public.collections', 'DELETE'), has_table_privilege('public', 'public.collections', 'SELECT') FROM pg_class WHERE oid = 'public.collections'::regclass`).Scan(&forced, &appGrant, &publicGrant); err != nil || !forced || !appGrant || publicGrant {
				t.Fatalf("forced RLS=%t, rag_app DELETE=%t, PUBLIC SELECT=%t, %v", forced, appGrant, publicGrant, err)
			}

			// A rollback that would discard collections is refused.
			const tenant, organization = "94000000-0000-4000-8000-000000000011", "94000000-0000-4000-8000-000000000012"
			for _, statement := range []string{
				`INSERT INTO tenants (id, slug, name) VALUES ('` + tenant + `', 'collections-rollback', 'Rollback')`,
				`SELECT set_config('app.tenant_id', '` + tenant + `', false)`,
				`INSERT INTO organizations (id, tenant_id, slug, name) VALUES ('` + organization + `', '` + tenant + `', 'main', 'Main')`,
				`INSERT INTO collections (tenant_id, organization_id, name) VALUES ('` + tenant + `', '` + organization + `', 'Kept')`,
				`SELECT set_config('app.tenant_id', '', false)`,
			} {
				if _, err := owner.Exec(statement); err != nil {
					t.Fatalf("%s: %v", statement, err)
				}
			}
			// The composite key refuses an organization of another tenant.
			if _, err := owner.Exec(`SELECT set_config('app.tenant_id', '` + tenant + `', false)`); err != nil {
				t.Fatal(err)
			}
			if _, err := owner.Exec(`INSERT INTO collections (tenant_id, organization_id, name) VALUES ('` + tenant + `', '` + tenant + `', 'Orphan')`); err == nil {
				t.Fatal("a collection without its organization was accepted")
			}
			if _, err := owner.Exec(`SELECT set_config('app.tenant_id', '', false)`); err != nil {
				t.Fatal(err)
			}
			if err := engine.Steps(-1); err == nil || !strings.Contains(err.Error(), "collections exist; migration 000032 cannot be rolled back") {
				t.Fatalf("rollback over a collection = %v", err)
			}
			if _, err := owner.Exec(`UPDATE schema_migrations SET version=32, dirty=false WHERE dirty AND version=31`); err != nil {
				t.Fatal(err)
			}
			if body := hook(); body != after {
				t.Fatal("a refused rollback replaced the hook")
			}
			if _, err := owner.Exec(`ALTER TABLE collections NO FORCE ROW LEVEL SECURITY`); err != nil {
				t.Fatal(err)
			}
			if _, err := owner.Exec(`DELETE FROM collections`); err != nil {
				t.Fatal(err)
			}
			if err := engine.Steps(-1); err != nil {
				t.Fatalf("roll back 000032: %v", err)
			}
			var table bool
			if err := owner.QueryRow(`SELECT to_regclass('public.collections') IS NOT NULL`).Scan(&table); err != nil || table {
				t.Fatalf("collections table after rollback=%t %v", table, err)
			}
			if body := hook(); strings.TrimSpace(body) != strings.TrimSpace(before) {
				t.Fatalf("hook after rollback = %q, want the 000031 hook %q", body, before)
			}
			if err := engine.Steps(1); err != nil {
				t.Fatalf("migrate to 32 again: %v", err)
			}
		})
	}
}
