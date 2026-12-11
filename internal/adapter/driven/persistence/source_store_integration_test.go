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
	"github.com/jackc/pgx/v5/pgxpool"

	authdomain "github.com/beewii/rag/internal/core/auth/domain"
	sources "github.com/beewii/rag/internal/core/sources/domain"
	"github.com/beewii/rag/internal/core/tenancy/domain"
)

// sourceFixture is one migrated cluster with two tenants: tenant A holds the
// organizations A1 and A2, tenant B the organization B1. Each organization
// has an administrator who acts on its sources.
type sourceFixture struct {
	platformStoreFixture
	app, provision, owner, worker *pgxpool.Pool
	store                         *SourceStore
	catalog                       *CatalogStore
	a1, a2, b1                    sources.Scope
	actorA, actorB                sources.Actor
}

const (
	sourceTenantA = "93000000-0000-4000-8000-0000000000a0"
	sourceTenantB = "93000000-0000-4000-8000-0000000000b0"
	sourceOrgA1   = "93000000-0000-4000-8000-0000000000a1"
	sourceOrgA2   = "93000000-0000-4000-8000-0000000000a2"
	sourceOrgB1   = "93000000-0000-4000-8000-0000000000b1"
	sourceUserA   = "93000000-0000-4000-8000-00000000000a"
	sourceUserB   = "93000000-0000-4000-8000-00000000000b"
)

func eachSourceCluster(t *testing.T, test func(t *testing.T, f *sourceFixture)) {
	for _, variable := range indexClusterVariables {
		t.Run(variable, func(t *testing.T) {
			databaseURL := os.Getenv(variable)
			if databaseURL == "" {
				t.Skip(variable + " is not set")
			}
			base := newPlatformStoreFixtureAt(t, databaseURL)
			t.Cleanup(func() {
				// Sources, catalog entries and collections hold a foreign
				// key on their organization, which the shared cleanup deletes.
				_, _ = base.owner.Exec(`DELETE FROM indexing_tasks`)
				for _, table := range []string{"collection_grants", "collection_documents", "collections", "source_runs", "source_schedules", "catalog_entries", "source_credentials", "sources"} {
					_, _ = base.owner.Exec(`ALTER TABLE ` + table + ` NO FORCE ROW LEVEL SECURITY`)
					_, _ = base.owner.Exec(`DELETE FROM ` + table)
					_, _ = base.owner.Exec(`ALTER TABLE ` + table + ` FORCE ROW LEVEL SECURITY`)
				}
				dropIndexSchemas(base.owner)
			})
			f := &sourceFixture{platformStoreFixture: base}
			f.app, f.provision = journalPool(t, base, "rag_app"), journalPool(t, base, "rag_provisioner")
			f.owner, f.worker = journalPool(t, base, "rag"), journalPool(t, base, "rag_webhook")
			f.store, f.catalog = NewSourceStore(f.app), NewCatalogStore(f.app)
			ctx := t.Context()
			tenancy, users := NewTenancyStore(f.provision), NewUserStore(f.provision)
			for _, tenant := range []string{sourceTenantA, sourceTenantB} {
				if _, err := tenancy.EnsureTenant(ctx, journalActor, domain.Tenant{ID: tenant, Slug: "sources-" + tenant[len(tenant)-2:], Name: "Sources", Status: domain.StatusActive}, nil); err != nil {
					t.Fatal(err)
				}
			}
			for _, org := range [][2]string{{sourceTenantA, sourceOrgA1}, {sourceTenantA, sourceOrgA2}, {sourceTenantB, sourceOrgB1}} {
				if _, err := tenancy.EnsureOrganization(ctx, journalActor, domain.Organization{TenantID: org[0], ID: org[1], Slug: "org-" + org[1][len(org[1])-2:], Name: "Organization", Status: domain.StatusActive}, nil); err != nil {
					t.Fatal(err)
				}
			}
			for _, user := range [][2]string{{sourceTenantA, sourceUserA}, {sourceTenantB, sourceUserB}} {
				if _, err := users.EnsureUser(ctx, authdomain.ProvisioningActor(journalActor), authdomain.AccountProvisioning{TenantID: user[0], UserID: user[1], Email: user[1] + "@example.test", TenantRole: "member", Status: authdomain.AccountActive}, nil); err != nil {
					t.Fatal(err)
				}
			}
			f.a1, f.a2, f.b1 = sourceScope(t, sourceTenantA, sourceOrgA1), sourceScope(t, sourceTenantA, sourceOrgA2), sourceScope(t, sourceTenantB, sourceOrgB1)
			f.actorA = sources.Actor{UserID: sourceUserA, RequestID: "a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0"}
			f.actorB = sources.Actor{UserID: sourceUserB, RequestID: "b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0"}
			test(t, f)
		})
	}
}

func sourceScope(t *testing.T, tenant, organization string) sources.Scope {
	t.Helper()
	scope, err := sources.NewScope(tenant, organization)
	if err != nil {
		t.Fatal(err)
	}
	return scope
}

func s3Draft(name string) sources.Source {
	return sources.Source{Provider: sources.ProviderS3, Name: name, State: sources.StateActive,
		S3: &sources.S3Location{Endpoint: "https://s3.internal.example", Region: "eu-west-3", Bucket: "archives", Prefix: "reports"}}
}

// asTenant runs statements on a pool under the row security context of a
// tenant, which also binds the restricted owner.
func asTenant(t *testing.T, pool *pgxpool.Pool, tenant string, statements func(pgx.Tx) error) {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT set_config('app.tenant_id', $1, true)`, tenant); err != nil {
		t.Fatal(err)
	}
	if err := statements(tx); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

func (f *sourceFixture) facts(t *testing.T, tenant, sourceID, action string) int {
	t.Helper()
	var count int
	asTenant(t, f.owner, tenant, func(tx pgx.Tx) error {
		return tx.QueryRow(context.Background(), `SELECT count(*) FROM tenancy_events WHERE tenant_id=$1 AND subject_type='source' AND subject_id=$2 AND action=$3`, tenant, sourceID, action).Scan(&count)
	})
	return count
}

func TestSourceStoreKeepsSourcesInTheirOrganization(t *testing.T) {
	eachSourceCluster(t, func(t *testing.T, f *sourceFixture) {
		ctx := t.Context()
		created, err := f.store.Create(ctx, f.a1, f.actorA, s3Draft("Archives"))
		if err != nil {
			t.Fatal(err)
		}
		if created.ID == "" || created.State != sources.StateActive || created.LastTest != nil || *created.S3 != *s3Draft("").S3 {
			t.Fatalf("created = %+v %+v", created, created.S3)
		}
		share := sources.Source{Provider: sources.ProviderSMB, Name: "Share", State: sources.StateDisabled,
			SMB: &sources.SMBLocation{Host: "files.internal.example", Port: 445, Share: "documents", Path: "legal"}}
		smb, err := f.store.Create(ctx, f.a1, f.actorA, share)
		if err != nil || smb.State != sources.StateDisabled || *smb.SMB != *share.SMB {
			t.Fatalf("SMB source = %+v, %v", smb, err)
		}

		// A plugin source keeps the plugin, the reference and the label of
		// its location, and nothing else.
		drive := sources.Source{Provider: sources.ProviderPlugin, Name: "Drive", State: sources.StateActive,
			Plugin: &sources.PluginLocation{Plugin: "drive", Reference: "loc-1", Label: "Team folder"}}
		plugin, err := f.store.Create(ctx, f.a1, f.actorA, drive)
		if err != nil || plugin.Provider != sources.ProviderPlugin || plugin.Plugin == nil || *plugin.Plugin != *drive.Plugin || plugin.S3 != nil || plugin.SMB != nil || plugin.CredentialSetAt != nil {
			t.Fatalf("plugin source = %+v, %v", plugin, err)
		}
		if read, err := f.store.Get(ctx, f.a1, plugin.ID); err != nil || *read.Plugin != *drive.Plugin {
			t.Fatalf("read plugin source = %+v, %v", read, err)
		}
		if err := f.store.Delete(ctx, f.a1, f.actorA, plugin.ID); err != nil {
			t.Fatal(err)
		}

		// Another organization of the tenant and another tenant see nothing,
		// and change nothing.
		for name, scope := range map[string]sources.Scope{"sibling organization": f.a2, "other tenant": f.b1, "organization of A under tenant B": sourceScope(t, sourceTenantB, sourceOrgA1)} {
			if _, err := f.store.Get(ctx, scope, created.ID); !errors.Is(err, sources.ErrNotFound) {
				t.Fatalf("%s reads the source: %v", name, err)
			}
			if listed, err := f.store.List(ctx, scope); err != nil || len(listed) != 0 {
				t.Fatalf("%s lists %d sources: %v", name, len(listed), err)
			}
			changed := s3Draft("Taken over")
			changed.ID = created.ID
			if _, err := f.store.Update(ctx, scope, f.actorA, changed, created.UpdatedAt); !errors.Is(err, sources.ErrNotFound) && !errors.Is(err, sources.ErrOwnerDeleted) {
				t.Fatalf("%s updates the source: %v", name, err)
			}
			if err := f.store.RecordTest(ctx, scope, created.ID, created.UpdatedAt, sources.TestResult{Outcome: sources.TestSucceeded, TestedAt: time.Now()}); !errors.Is(err, sources.ErrNotFound) && !errors.Is(err, sources.ErrOwnerDeleted) {
				t.Fatalf("%s records a test of the source: %v", name, err)
			}
			_ = f.store.Delete(ctx, scope, f.actorA, created.ID)
		}
		if listed, err := f.store.List(ctx, f.a1); err != nil || len(listed) != 2 || listed[0].ID != created.ID {
			t.Fatalf("A1 lists %+v, %v, want both of its sources", listed, err)
		}
		// A scope naming an organization of another tenant matches no
		// organization row.
		if _, err := f.store.Create(ctx, sourceScope(t, sourceTenantA, sourceOrgB1), f.actorA, s3Draft("Elsewhere")); !errors.Is(err, sources.ErrNotFound) {
			t.Fatalf("create under an organization of another tenant: %v", err)
		}

		// An unknown audit actor is an integrity failure, not a missing owner.
		stranger := sources.Actor{UserID: "93000000-0000-4000-8000-0000000000ff", RequestID: f.actorA.RequestID}
		if _, err := f.store.Create(ctx, f.a1, stranger, s3Draft("Unattributed")); err == nil || errors.Is(err, sources.ErrNotFound) {
			t.Fatalf("create by an unknown actor: %v, want an integrity error", err)
		}

		// Names are unique per organization without case.
		if _, err := f.store.Create(ctx, f.a1, f.actorA, s3Draft("ARCHIVES")); !errors.Is(err, sources.ErrConflict) {
			t.Fatalf("duplicate name: %v", err)
		}
		if _, err := f.store.Create(ctx, f.a2, f.actorA, s3Draft("Archives")); err != nil {
			t.Fatalf("same name in another organization: %v", err)
		}

		// The data plane role reads nothing without a tenant context.
		var visible int
		if err := f.app.QueryRow(ctx, `SELECT count(*) FROM sources`).Scan(&visible); err != nil || visible != 0 {
			t.Fatalf("unscoped read sees %d sources: %v", visible, err)
		}
		if err := f.provision.QueryRow(ctx, `SELECT count(*) FROM sources`).Scan(&visible); err == nil {
			t.Fatal("the provisioning role reads sources")
		}
	})
}

func TestSourceStoreUpdatesAndRecordsFacts(t *testing.T) {
	eachSourceCluster(t, func(t *testing.T, f *sourceFixture) {
		ctx := t.Context()
		created, err := f.store.Create(ctx, f.a1, f.actorA, s3Draft("Archives"))
		if err != nil {
			t.Fatal(err)
		}
		if f.facts(t, sourceTenantA, created.ID, sources.EventCreated) != 1 {
			t.Fatal("no creation fact")
		}

		same, err := f.store.Update(ctx, f.a1, f.actorA, created, created.UpdatedAt)
		if err != nil || !same.UpdatedAt.Equal(created.UpdatedAt) || f.facts(t, sourceTenantA, created.ID, sources.EventUpdated) != 0 {
			t.Fatalf("identical update was not a no-op: %+v %v", same, err)
		}

		tested := sources.TestResult{Outcome: sources.TestCredentialRefused, TestedAt: time.Now().UTC().Truncate(time.Microsecond)}
		if err := f.store.RecordTest(ctx, f.a1, created.ID, created.UpdatedAt, tested); err != nil {
			t.Fatal(err)
		}
		withTest, err := f.store.Get(ctx, f.a1, created.ID)
		if err != nil || withTest.LastTest == nil || withTest.LastTest.Outcome != tested.Outcome || !withTest.LastTest.TestedAt.Equal(tested.TestedAt) || !withTest.UpdatedAt.Equal(created.UpdatedAt) {
			t.Fatalf("after a test = %+v %v, want the result and the same version", withTest, err)
		}

		// A rename and a state change are two facts of one version; the test
		// result survives, since the location did not change.
		change := withTest
		change.Name, change.State = "Old archives", sources.StateDisabled
		updated, err := f.store.Update(ctx, f.a1, f.actorA, change, created.UpdatedAt)
		if err != nil || updated.Name != "Old archives" || updated.State != sources.StateDisabled || updated.LastTest == nil || !updated.UpdatedAt.After(created.UpdatedAt) {
			t.Fatalf("updated = %+v %v", updated, err)
		}
		if f.facts(t, sourceTenantA, created.ID, sources.EventUpdated) != 1 || f.facts(t, sourceTenantA, created.ID, sources.EventStatusChanged) != 1 {
			t.Fatal("rename and state change facts missing")
		}
		if _, err := f.store.Update(ctx, f.a1, f.actorA, change, created.UpdatedAt); !errors.Is(err, sources.ErrConflict) {
			t.Fatalf("update from a stale version: %v", err)
		}
		if err := f.store.RecordTest(ctx, f.a1, created.ID, created.UpdatedAt, tested); !errors.Is(err, sources.ErrConflict) {
			t.Fatalf("test result of a stale version: %v", err)
		}

		// A new location clears the result of the previous one.
		moved := updated
		location := *moved.S3
		location.Bucket = "new-archives"
		moved.S3 = &location
		relocated, err := f.store.Update(ctx, f.a1, f.actorA, moved, updated.UpdatedAt)
		if err != nil || relocated.S3.Bucket != "new-archives" || relocated.LastTest != nil {
			t.Fatalf("relocated = %+v %v", relocated, err)
		}
		smb := sources.Source{ID: created.ID, Provider: sources.ProviderSMB, Name: "Share", State: sources.StateActive, SMB: &sources.SMBLocation{Host: "files", Port: 445, Share: "docs"}}
		if _, err := f.store.Update(ctx, f.a1, f.actorA, smb, relocated.UpdatedAt); !errors.Is(err, sources.ErrInvalidSource) {
			t.Fatalf("provider change: %v", err)
		}

		if err := f.store.Delete(ctx, f.a1, f.actorA, created.ID); err != nil {
			t.Fatal(err)
		}
		if err := f.store.Delete(ctx, f.a1, f.actorA, created.ID); err != nil {
			t.Fatalf("deleting an absent source: %v", err)
		}
		if f.facts(t, sourceTenantA, created.ID, sources.EventDeleted) != 1 {
			t.Fatal("deletion fact missing")
		}
		if _, err := f.store.Get(ctx, f.a1, created.ID); !errors.Is(err, sources.ErrNotFound) {
			t.Fatalf("deleted source read: %v", err)
		}

		// Facts and their publication carry identifiers only: no name, no
		// endpoint, no bucket, no prefix.
		var key string
		var leaked int
		asTenant(t, f.owner, sourceTenantA, func(tx pgx.Tx) error {
			if err := tx.QueryRow(ctx, `SELECT resource_key::text FROM change_publication WHERE event_type='source.created.v1' AND resource_key->>'source_id'=$1`, created.ID).Scan(&key); err != nil {
				return err
			}
			return tx.QueryRow(ctx, `
				SELECT (SELECT count(*) FROM tenancy_events e WHERE e.subject_type='source' AND e::text ~ '(rchives|internal\.example|reports)')
				     + (SELECT count(*) FROM change_publication p WHERE p.resource_type='source' AND p::text ~ '(rchives|internal\.example|reports)')`).Scan(&leaked)
		})
		if key != `{"source_id": "`+created.ID+`", "tenant_id": "`+sourceTenantA+`", "organization_id": "`+sourceOrgA1+`"}` || leaked != 0 {
			t.Fatalf("published key=%s, %d facts carry source metadata", key, leaked)
		}
	})
}

func TestSourceWritesAreRefusedForADeletedOwner(t *testing.T) {
	eachSourceCluster(t, func(t *testing.T, f *sourceFixture) {
		ctx := t.Context()
		created, err := f.store.Create(ctx, f.a1, f.actorA, s3Draft("Archives"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := NewLifecycleStore(f.provision).ScheduleDeletion(ctx, journalActor, "organization", sourceTenantA, sourceOrgA1, nil, time.Hour); err != nil {
			t.Fatal(err)
		}
		change := created
		change.Name = "Renamed"
		if _, err := f.store.Create(ctx, f.a1, f.actorA, s3Draft("Another")); !errors.Is(err, sources.ErrOwnerDeleted) {
			t.Fatalf("create: %v", err)
		}
		if _, err := f.store.Update(ctx, f.a1, f.actorA, change, created.UpdatedAt); !errors.Is(err, sources.ErrOwnerDeleted) {
			t.Fatalf("update: %v", err)
		}
		if err := f.store.RecordTest(ctx, f.a1, created.ID, created.UpdatedAt, sources.TestResult{Outcome: sources.TestSucceeded, TestedAt: time.Now()}); !errors.Is(err, sources.ErrOwnerDeleted) {
			t.Fatalf("record test: %v", err)
		}
		if err := f.store.Delete(ctx, f.a1, f.actorA, created.ID); !errors.Is(err, sources.ErrOwnerDeleted) {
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
		if _, err := tx.Exec(ctx, `UPDATE sources SET name='Direct' WHERE id=$1`, created.ID); !pgCode(err, "P7501") {
			t.Fatalf("direct write in a deleted organization: %v", err)
		}
		// A frozen source stays readable, for its export.
		if item, err := f.store.Get(ctx, f.a1, created.ID); err != nil || item.Name != "Archives" {
			t.Fatalf("frozen source = %+v, %v", item, err)
		}
		// The sibling organization is not frozen.
		if _, err := f.store.Create(ctx, f.a2, f.actorA, s3Draft("Archives")); err != nil {
			t.Fatalf("sibling organization: %v", err)
		}
	})
}

// purgeDue schedules, confirms and ages a deletion, then runs the purge worker.
func (f *sourceFixture) purgeDue(t *testing.T, kind, tenant, id string) error {
	t.Helper()
	ctx := t.Context()
	life := NewLifecycleStore(f.provision)
	deletion, err := life.ScheduleDeletion(ctx, journalActor, kind, tenant, id, nil, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := life.ConfirmExport(ctx, journalActor, kind, tenant, id, &domain.WriteCondition{UpdatedAtMicros: []int64{deletion.DeletedAt.UnixMicro()}}, strings.Repeat("c", 64)); err != nil {
		t.Fatal(err)
	}
	asTenant(t, f.owner, tenant, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE resource_deletions SET deleted_at=clock_timestamp()-interval '2 hours', purge_after=clock_timestamp()-interval '1 hour' WHERE tenant_id=$1 AND resource_id=$2`, tenant, id)
		return err
	})
	count, err := NewLifecycleStore(f.worker).PurgeDue(ctx)
	if err == nil && count != 1 {
		t.Fatalf("purged %d resources, want 1", count)
	}
	return err
}

func (f *sourceFixture) countSources(t *testing.T, tenant string) int {
	t.Helper()
	var count int
	asTenant(t, f.owner, tenant, func(tx pgx.Tx) error {
		return tx.QueryRow(context.Background(), `SELECT count(*) FROM sources WHERE tenant_id=$1`, tenant).Scan(&count)
	})
	return count
}

func TestSourcePurgeRemovesTheSourcesOfItsOwner(t *testing.T) {
	eachSourceCluster(t, func(t *testing.T, f *sourceFixture) {
		ctx := t.Context()
		for _, item := range []struct {
			scope sources.Scope
			actor sources.Actor
		}{{f.a1, f.actorA}, {f.a2, f.actorA}, {f.b1, f.actorB}} {
			if _, err := f.store.Create(ctx, item.scope, item.actor, s3Draft("Archives")); err != nil {
				t.Fatal(err)
			}
		}

		// A hook that forgets sources leaves their foreign key in the way: the
		// purge fails and rolls back.
		var hook string
		if err := f.owner.QueryRow(ctx, `SELECT pg_get_functiondef('public.purge_product_resources(text,uuid,uuid)'::regprocedure)`).Scan(&hook); err != nil {
			t.Fatal(err)
		}
		if _, err := f.owner.Exec(ctx, `CREATE OR REPLACE FUNCTION purge_product_resources(kind text, scope uuid, target uuid) RETURNS void
			LANGUAGE plpgsql SET search_path = pg_catalog AS $$ BEGIN PERFORM public.purge_index_resources(kind, scope, target); END $$`); err != nil {
			t.Fatal(err)
		}
		if err := f.purgeDue(t, "organization", sourceTenantA, sourceOrgA1); err == nil {
			t.Fatal("a purge that leaves sources behind succeeded")
		}
		if f.countSources(t, sourceTenantA) != 2 {
			t.Fatal("a failed purge removed sources")
		}
		if _, err := f.owner.Exec(ctx, hook); err != nil {
			t.Fatal(err)
		}
		if count, err := NewLifecycleStore(f.worker).PurgeDue(ctx); err != nil || count != 1 {
			t.Fatalf("retried organization purge=%d %v", count, err)
		}
		if listed, err := f.store.List(ctx, f.a1); err != nil || len(listed) != 0 {
			t.Fatalf("A1 keeps %d sources after its purge: %v", len(listed), err)
		}
		if listed, err := f.store.List(ctx, f.a2); err != nil || len(listed) != 1 {
			t.Fatalf("the sibling organization lost its sources: %v", err)
		}

		if err := f.purgeDue(t, "tenant", sourceTenantA, sourceTenantA); err != nil {
			t.Fatalf("tenant purge: %v", err)
		}
		if f.countSources(t, sourceTenantA) != 0 {
			t.Fatal("a purged tenant kept sources")
		}
		var schemas int
		if err := f.owner.QueryRow(ctx, `SELECT count(*) FROM pg_namespace WHERE nspname = $1`, indexSchemaName(sourceTenantA)).Scan(&schemas); err != nil || schemas != 0 {
			t.Fatalf("the index cleanup did not run: %d schemas, %v", schemas, err)
		}
		if listed, err := f.store.List(ctx, f.b1); err != nil || len(listed) != 1 {
			t.Fatalf("the other tenant lost its sources: %v", err)
		}
	})
}

func TestSourceMigrationExtendsAndRestoresThePurgeHook(t *testing.T) {
	for _, variable := range indexClusterVariables {
		t.Run(variable, func(t *testing.T) {
			databaseURL := os.Getenv(variable)
			if databaseURL == "" {
				t.Skip(variable + " is not set")
			}
			ctx := context.Background()
			engine, owner, err := newMigrationEngine(ctx, databaseURL)
			if err != nil {
				t.Fatal(err)
			}
			if err := engine.Down(); err != nil && !errors.Is(err, migrate.ErrNoChange) && !errors.Is(err, migrate.ErrNilVersion) {
				t.Fatalf("clear database: %v", err)
			}
			t.Cleanup(func() {
				_, _ = owner.Exec(`UPDATE schema_migrations SET version=23, dirty=false WHERE dirty AND version=22`)
				_, _ = owner.Exec(`ALTER TABLE sources NO FORCE ROW LEVEL SECURITY`)
				_, _ = owner.Exec(`DELETE FROM sources`)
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
			if err := engine.Steps(22); err != nil {
				t.Fatalf("migrate to 22: %v", err)
			}
			before := hook()
			if err := engine.Steps(1); err != nil {
				t.Fatalf("migrate to 23: %v", err)
			}
			if body := hook(); !strings.Contains(body, "DELETE FROM public.sources") || !strings.Contains(body, "public.purge_index_resources(kind, scope, target)") {
				t.Fatalf("hook after 000023 = %q", body)
			}
			var public bool
			if err := owner.QueryRow(`SELECT has_function_privilege('public', 'public.purge_product_resources(text,uuid,uuid)', 'EXECUTE')`).Scan(&public); err != nil || public {
				t.Fatalf("hook executable by PUBLIC=%t %v", public, err)
			}

			// A rollback that would discard sources is refused.
			const tenant, organization = "94000000-0000-4000-8000-000000000001", "94000000-0000-4000-8000-000000000002"
			for _, statement := range []string{
				`INSERT INTO tenants (id, slug, name) VALUES ('` + tenant + `', 'rollback', 'Rollback')`,
				`SELECT set_config('app.tenant_id', '` + tenant + `', false)`,
				`INSERT INTO organizations (id, tenant_id, slug, name) VALUES ('` + organization + `', '` + tenant + `', 'main', 'Main')`,
				`INSERT INTO sources (tenant_id, organization_id, provider, name, location) VALUES ('` + tenant + `', '` + organization + `', 's3', 'Kept', '{}')`,
				`SELECT set_config('app.tenant_id', '', false)`,
			} {
				if _, err := owner.Exec(statement); err != nil {
					t.Fatalf("%s: %v", statement, err)
				}
			}
			if err := engine.Steps(-1); err == nil || !strings.Contains(err.Error(), "sources exist; migration 000023 cannot be rolled back") {
				t.Fatalf("rollback over a source = %v", err)
			}
			if _, err := owner.Exec(`UPDATE schema_migrations SET version=23, dirty=false WHERE dirty AND version=22`); err != nil {
				t.Fatal(err)
			}
			if body := hook(); !strings.Contains(body, "DELETE FROM public.sources") {
				t.Fatal("a refused rollback replaced the hook")
			}
			if _, err := owner.Exec(`ALTER TABLE sources NO FORCE ROW LEVEL SECURITY`); err != nil {
				t.Fatal(err)
			}
			if _, err := owner.Exec(`DELETE FROM sources`); err != nil {
				t.Fatal(err)
			}
			if err := engine.Steps(-1); err != nil {
				t.Fatalf("roll back 000023: %v", err)
			}
			var table bool
			if err := owner.QueryRow(`SELECT to_regclass('public.sources') IS NOT NULL`).Scan(&table); err != nil || table {
				t.Fatalf("sources table after rollback=%t %v", table, err)
			}
			if body := hook(); strings.TrimSpace(body) != strings.TrimSpace(before) {
				t.Fatalf("hook after rollback = %q, want the 000022 hook %q", body, before)
			}
			if err := engine.Steps(1); err != nil {
				t.Fatalf("migrate to 23 again: %v", err)
			}
		})
	}
}
