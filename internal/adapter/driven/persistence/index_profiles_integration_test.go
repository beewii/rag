//go:build integration

package persistence

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/golang-migrate/migrate/v4"
)

func TestIndexProfileMigrationReplacesTheProfileLessSchema(t *testing.T) {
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
				_, _ = owner.Exec(`UPDATE schema_migrations SET version=28, dirty=false WHERE dirty AND version=29`)
				_, _ = owner.Exec(`UPDATE schema_migrations SET version=29, dirty=false WHERE dirty AND version=28`)
				dropIndexSchemas(owner)
				cleanupTenantData(owner)
				if err := engine.Down(); err != nil && !errors.Is(err, migrate.ErrNoChange) && !errors.Is(err, migrate.ErrNilVersion) {
					t.Errorf("cleanup migrations: %v", err)
				}
				_, _ = engine.Close()
				_ = owner.Close()
			})
			if err := engine.Steps(28); err != nil {
				t.Fatalf("migrate to 28: %v", err)
			}
			const tenantID = "00000000-0000-4000-8000-0000000029a1"
			provisioner := openRoleDB(t, databaseURL, "rag_provisioner", "rag_provisioner")
			defer provisioner.Close()
			if _, err := provisioner.Exec(`INSERT INTO tenants (id, slug, name) VALUES ($1, 'profile-a', 'Before 000029')`, tenantID); err != nil {
				t.Fatal(err)
			}
			legacy := legacyIndexSchemaName(tenantID)
			app := openRoleDB(t, databaseURL, "rag_app", "rag_app")
			defer app.Close()

			// A profile-less schema that holds passages is never dropped.
			if _, err := app.Exec(`CREATE TABLE ` + legacy + `.amoxtli_chunks (source text)`); err != nil {
				t.Fatal(err)
			}
			if _, err := app.Exec(`INSERT INTO ` + legacy + `.amoxtli_chunks VALUES ('rag://organization/document')`); err != nil {
				t.Fatal(err)
			}
			const refusal = "holds passages; migration 000029 will not drop it"
			if err := engine.Steps(1); err == nil || !strings.Contains(err.Error(), refusal) {
				t.Fatalf("migration over a schema with passages = %v, want %q", err, refusal)
			}
			if _, err := owner.Exec(`UPDATE schema_migrations SET version=28, dirty=false WHERE dirty AND version=29`); err != nil {
				t.Fatal(err)
			}
			var kept int
			if err := owner.QueryRow(`SELECT count(*) FROM ` + legacy + `.amoxtli_chunks`).Scan(&kept); err != nil || kept != 1 {
				t.Fatalf("a refused migration lost passages: %d %v", kept, err)
			}

			// Nor is one that holds a table amoxtli does not create.
			if _, err := owner.Exec(`DELETE FROM ` + legacy + `.amoxtli_chunks`); err != nil {
				t.Fatal(err)
			}
			if _, err := app.Exec(`CREATE TABLE ` + legacy + `.copied (source text)`); err != nil {
				t.Fatal(err)
			}
			const foreign = "holds a table amoxtli does not create; migration 000029 will not drop it"
			if err := engine.Steps(1); err == nil || !strings.Contains(err.Error(), foreign) {
				t.Fatalf("migration over a schema with another table = %v, want %q", err, foreign)
			}
			if _, err := owner.Exec(`UPDATE schema_migrations SET version=28, dirty=false WHERE dirty AND version=29`); err != nil {
				t.Fatal(err)
			}
			if _, err := owner.Exec(`DROP TABLE ` + legacy + `.copied`); err != nil {
				t.Fatal(err)
			}

			// An empty one is replaced by the schema of the first profile.
			if err := engine.Steps(1); err != nil {
				t.Fatalf("migrate to 29: %v", err)
			}
			if indexSchemaCount(t, owner, legacy) != 0 {
				t.Fatal("the profile-less schema survived migration 000029")
			}
			assertIndexSchema(t, owner, indexSchemaName(tenantID))
			var id string
			var storage, dimension int
			if err := owner.QueryRow(`SELECT id, storage_number, dimension FROM index_profiles`).Scan(&id, &storage, &dimension); err != nil {
				t.Fatal(err)
			}
			if id != "bekko-a25m-384-v1" || storage != 1 || dimension != 384 {
				t.Fatalf("registered profile = %s %d %d", id, storage, dimension)
			}
			// rag_app reads the registry and never writes it.
			if _, err := app.Exec(`SELECT id FROM index_profiles`); err != nil {
				t.Fatalf("read the registry as rag_app: %v", err)
			}
			if _, err := app.Exec(`INSERT INTO index_profiles (storage_number, id, dimension) VALUES (9, 'probe-v1', 8)`); !pgCode(err, "42501") {
				t.Fatalf("register a profile as rag_app err=%v, want 42501", err)
			}

			// The rollback refuses a profile schema that holds a table, then
			// brings the empty profile-less schema back.
			table := indexSchemaName(tenantID) + ".passages"
			if _, err := app.Exec(`CREATE TABLE ` + table + ` (source text)`); err != nil {
				t.Fatal(err)
			}
			const rollbackRefusal = "index profile schemas hold data; migration 000029 cannot be rolled back"
			if err := engine.Steps(-1); err == nil || !strings.Contains(err.Error(), rollbackRefusal) {
				t.Fatalf("rollback over a profile table = %v, want %q", err, rollbackRefusal)
			}
			if _, err := owner.Exec(`UPDATE schema_migrations SET version=29, dirty=false WHERE dirty AND version=28`); err != nil {
				t.Fatal(err)
			}
			if _, err := owner.Exec(`DROP TABLE ` + table); err != nil {
				t.Fatal(err)
			}
			if err := engine.Steps(-1); err != nil {
				t.Fatalf("roll back 000029: %v", err)
			}
			assertIndexSchema(t, owner, legacy)
			if indexSchemaCount(t, owner, indexSchemaName(tenantID)) != 0 {
				t.Fatal("the rollback kept the profile schema")
			}
			const another = "00000000-0000-4000-8000-0000000029b2"
			if _, err := provisioner.Exec(`INSERT INTO tenants (id, slug, name) VALUES ($1, 'profile-b', 'After the rollback')`, another); err != nil {
				t.Fatal(err)
			}
			assertIndexSchema(t, owner, legacyIndexSchemaName(another))
			if err := engine.Steps(1); err != nil {
				t.Fatalf("migrate to 29 again: %v", err)
			}
			assertIndexSchema(t, owner, indexSchemaName(tenantID))
			assertIndexSchema(t, owner, indexSchemaName(another))
		})
	}
}
