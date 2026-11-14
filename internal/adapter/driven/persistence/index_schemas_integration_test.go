//go:build integration

package persistence

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/golang-migrate/migrate/v4"

	platformdomain "github.com/beewii/rag/internal/core/platform/domain"
	tenantdomain "github.com/beewii/rag/internal/core/tenancy/domain"
)

var indexClusterVariables = []string{"RAG_TEST_DATABASE_URL", "RAG_TEST_RESTRICTED_DATABASE_URL"}

// legacyIndexSchemaName repeats the rule of migration 000021, before
// profiles.
func legacyIndexSchemaName(tenantID string) string {
	return "idx_" + strings.ReplaceAll(tenantID, "-", "")
}

// indexSchemaName repeats the rule of migration 000029 and of the index
// adapter for the first profile, so a drift of the migration fails these
// tests.
func indexSchemaName(tenantID string) string {
	return legacyIndexSchemaName(tenantID) + "_p1"
}

func indexSchemaCount(t *testing.T, db *sql.DB, schema string) int {
	t.Helper()
	var count int
	if err := db.QueryRow(`SELECT count(*) FROM pg_namespace WHERE nspname = $1`, schema).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

// assertIndexSchema checks an index schema: owned by rag, usable by rag_app
// only.
func assertIndexSchema(t *testing.T, owner *sql.DB, schema string) {
	t.Helper()
	var schemaOwner string
	var public bool
	err := owner.QueryRow(`
		SELECT nspowner::regrole::text, EXISTS (SELECT 1 FROM aclexplode(nspacl) WHERE grantee = 0)
		FROM pg_namespace WHERE nspname = $1`, schema).Scan(&schemaOwner, &public)
	if err != nil {
		t.Fatalf("index schema %s: %v", schema, err)
	}
	if schemaOwner != "rag" || public {
		t.Fatalf("schema %s: owner=%s granted to PUBLIC=%t, want rag and nothing for PUBLIC", schema, schemaOwner, public)
	}
	for role, want := range map[string]bool{"rag_app": true, "rag_provisioner": false, "rag_webhook": false} {
		var usage, create bool
		if err := owner.QueryRow(`SELECT has_schema_privilege($1, $2, 'USAGE'), has_schema_privilege($1, $2, 'CREATE')`, role, schema).Scan(&usage, &create); err != nil {
			t.Fatal(err)
		}
		if usage != want || create != want {
			t.Fatalf("schema %s: %s usage=%t create=%t, want %t", schema, role, usage, create, want)
		}
	}
}

// dropIndexSchemas removes what a test left in index schemas, so the rollback
// of migrations 000029 and 000021 is not refused during cleanup.
func dropIndexSchemas(db *sql.DB) {
	rows, err := db.Query(`SELECT nspname FROM pg_namespace WHERE nspname ~ '^idx_[0-9a-f]{32}(_p[0-9]+)?$'`)
	if err != nil {
		return
	}
	var schemas []string
	for rows.Next() {
		var schema string
		if rows.Scan(&schema) == nil {
			schemas = append(schemas, schema)
		}
	}
	_ = rows.Close()
	for _, schema := range schemas {
		_, _ = db.Exec(`DROP SCHEMA ` + schema + ` CASCADE`)
	}
}

func TestIndexSchemaMigrationBackfillsTenantsAndProtectsPassages(t *testing.T) {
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
				_, _ = owner.Exec(`UPDATE schema_migrations SET version=21, dirty=false WHERE dirty AND version=20`)
				dropIndexSchemas(owner)
				cleanupTenantData(owner)
				if err := engine.Down(); err != nil && !errors.Is(err, migrate.ErrNoChange) && !errors.Is(err, migrate.ErrNilVersion) {
					t.Errorf("cleanup migrations: %v", err)
				}
				_, _ = engine.Close()
				_ = owner.Close()
			})
			if err := engine.Steps(20); err != nil {
				t.Fatalf("migrate to 20: %v", err)
			}

			const tenantA = "00000000-0000-4000-8000-0000000021a1"
			const tenantB = "00000000-0000-4000-8000-0000000021b2"
			provisioner := openRoleDB(t, databaseURL, "rag_provisioner", "rag_provisioner")
			defer provisioner.Close()
			for tenantID, slug := range map[string]string{tenantA: "index-a", tenantB: "index-b"} {
				if _, err := provisioner.Exec(`INSERT INTO tenants (id, slug, name) VALUES ($1, $2, 'Before 000021')`, tenantID, slug); err != nil {
					t.Fatal(err)
				}
			}
			if err := engine.Steps(1); err != nil {
				t.Fatalf("migrate to 21: %v", err)
			}
			assertIndexSchema(t, owner, legacyIndexSchemaName(tenantA))
			assertIndexSchema(t, owner, legacyIndexSchemaName(tenantB))

			app := openRoleDB(t, databaseURL, "rag_app", "rag_app")
			defer app.Close()
			passages := legacyIndexSchemaName(tenantA) + ".passages"
			if _, err := app.Exec(`CREATE TABLE ` + passages + ` (source text)`); err != nil {
				t.Fatalf("create a table as rag_app: %v", err)
			}
			const refusal = "index schemas hold data; migration 000021 cannot be rolled back"
			if err := engine.Steps(-1); err == nil || !strings.Contains(err.Error(), refusal) {
				t.Fatalf("rollback over an index table = %v, want %q", err, refusal)
			}
			if _, err := owner.Exec(`UPDATE schema_migrations SET version=21, dirty=false WHERE dirty AND version=20`); err != nil {
				t.Fatal(err)
			}
			var trigger bool
			if err := owner.QueryRow(`SELECT EXISTS (SELECT 1 FROM pg_trigger WHERE tgname = 'provision_tenant_index')`).Scan(&trigger); err != nil || !trigger {
				t.Fatalf("a refused rollback removed the provisioning trigger: %t %v", trigger, err)
			}
			assertIndexSchema(t, owner, legacyIndexSchemaName(tenantA))
			assertIndexSchema(t, owner, legacyIndexSchemaName(tenantB))

			// The rollback also drops the empty schema of a tenant whose row
			// is gone.
			if _, err := owner.Exec(`DROP TABLE ` + passages); err != nil {
				t.Fatalf("drop the table of rag_app as the owner: %v", err)
			}
			if _, err := owner.Exec(`DELETE FROM tenants WHERE id = $1`, tenantB); err != nil {
				t.Fatal(err)
			}
			if err := engine.Steps(-1); err != nil {
				t.Fatalf("rollback with empty index schemas: %v", err)
			}
			var schemas, functions int
			if err := owner.QueryRow(`
				SELECT (SELECT count(*) FROM pg_namespace WHERE nspname LIKE 'idx\_%'),
				       (SELECT count(*) FROM pg_proc WHERE proname IN ('index_schema_name', 'create_index_schema', 'provision_tenant_index'))`).Scan(&schemas, &functions); err != nil {
				t.Fatal(err)
			}
			if schemas != 0 || functions != 0 {
				t.Fatalf("after rollback: %d index schemas and %d functions remain", schemas, functions)
			}
			if _, err := provisioner.Exec(`INSERT INTO tenants (id, slug, name) VALUES ($1, 'index-b', 'Without 000021')`, tenantB); err != nil {
				t.Fatalf("insert a tenant after rollback: %v", err)
			}
			if indexSchemaCount(t, owner, legacyIndexSchemaName(tenantB)) != 0 {
				t.Fatal("a tenant got an index schema without migration 000021")
			}

			if err := engine.Steps(1); err != nil {
				t.Fatalf("migrate to 21 again: %v", err)
			}
			assertIndexSchema(t, owner, legacyIndexSchemaName(tenantA))
			assertIndexSchema(t, owner, legacyIndexSchemaName(tenantB))
		})
	}
}

func TestTenantCreationProvisionsItsIndexSchema(t *testing.T) {
	for _, variable := range indexClusterVariables {
		t.Run(variable, func(t *testing.T) {
			databaseURL := os.Getenv(variable)
			if databaseURL == "" {
				t.Skip(variable + " is not set")
			}
			fixture := newPlatformStoreFixtureAt(t, databaseURL)
			ctx := t.Context()
			owner := fixture.owner
			t.Cleanup(func() { dropIndexSchemas(owner) })
			app := openRoleDB(t, databaseURL, "rag_app", "rag_app")
			defer app.Close()
			provisioner := openRoleDB(t, databaseURL, "rag_provisioner", "rag_provisioner")
			defer provisioner.Close()

			// Standalone mode creates the tenant as rag_app.
			standalone, err := fixture.store.CreateTenant(ctx, platformdomain.Actor{PrincipalID: fixture.actor.ID, PlatformRole: fixture.actor.PlatformRole}, platformdomain.CreateTenant{
				Slug: "index-standalone", Name: "Standalone", Domain: "index-standalone.localhost", OwnerEmail: "owner@example.com",
			})
			if err != nil {
				t.Fatalf("create tenant: %v", err)
			}
			assertIndexSchema(t, owner, indexSchemaName(standalone.ID))

			// Managed mode upserts it as rag_provisioner.
			const managed = "00000000-0000-4000-8000-0000000021c3"
			provisionPool, err := Open(ctx, roleDatabaseURL(t, databaseURL, "rag_provisioner", "rag_provisioner"), 2)
			if err != nil {
				t.Fatal(err)
			}
			defer provisionPool.Close()
			store := NewTenancyStore(provisionPool)
			actor := tenantdomain.ProvisioningActor{URI: "spiffe://control.example/provisioner", RequestID: "0123456789abcdef0123456789abcdef"}
			if _, err := store.EnsureTenant(ctx, actor, tenantdomain.Tenant{ID: managed, Slug: "index-managed", Name: "Managed", Status: tenantdomain.StatusActive}, nil); err != nil {
				t.Fatalf("ensure tenant: %v", err)
			}
			assertIndexSchema(t, owner, indexSchemaName(managed))
			table := indexSchemaName(managed) + ".passages"
			if _, err := app.Exec(`CREATE TABLE ` + table + ` (source text)`); err != nil {
				t.Fatalf("create a table as rag_app: %v", err)
			}
			if _, err := store.EnsureTenant(ctx, actor, tenantdomain.Tenant{ID: managed, Slug: "index-managed", Name: "Renamed", Status: tenantdomain.StatusActive}, nil); err != nil {
				t.Fatalf("update tenant: %v", err)
			}
			var kept bool
			if err := owner.QueryRow(`SELECT to_regclass($1) IS NOT NULL`, table).Scan(&kept); err != nil || !kept {
				t.Fatalf("a tenant update touched its index schema: kept=%t err=%v", kept, err)
			}

			// The schema belongs to the transaction that creates the tenant.
			const abandoned = "00000000-0000-4000-8000-0000000021d4"
			tx, err := provisioner.Begin()
			if err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(`INSERT INTO tenants (id, slug, name) VALUES ($1, 'index-abandoned', 'Abandoned')`, abandoned); err != nil {
				t.Fatal(err)
			}
			var inside int
			if err := tx.QueryRow(`SELECT count(*) FROM pg_namespace WHERE nspname = $1`, indexSchemaName(abandoned)).Scan(&inside); err != nil || inside != 1 {
				t.Fatalf("schema inside the creating transaction=%d err=%v", inside, err)
			}
			if err := tx.Rollback(); err != nil {
				t.Fatal(err)
			}
			if indexSchemaCount(t, owner, indexSchemaName(abandoned)) != 0 {
				t.Fatal("a rolled back tenant left an index schema")
			}

			// rag_app creates objects in index schemas only.
			for _, statement := range []string{`CREATE TABLE public.index_probe (id int)`, `CREATE SCHEMA index_probe`} {
				if _, err := app.Exec(statement); !pgCode(err, "42501") {
					t.Fatalf("%s as rag_app err=%v, want 42501", statement, err)
				}
			}
			var elsewhere int
			var database bool
			if err := owner.QueryRow(`
				SELECT (SELECT count(*) FROM pg_namespace WHERE nspname !~ '^idx_[0-9a-f]{32}_p[0-9]+$' AND nspname !~ '^pg_(toast_)?temp_' AND has_schema_privilege('rag_app', oid, 'CREATE')),
				       has_database_privilege('rag_app', current_database(), 'CREATE')`).Scan(&elsewhere, &database); err != nil {
				t.Fatal(err)
			}
			if elsewhere != 0 || database {
				t.Fatalf("rag_app holds CREATE on %d schemas outside the index and on the database=%t", elsewhere, database)
			}

			// The owner purges tables rag_app owns, whenever they were created;
			// the other runtime roles reach nothing.
			later := indexSchemaName(managed) + ".created_later"
			if _, err := app.Exec(`CREATE TABLE ` + later + ` (source text)`); err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{table, later} {
				if _, err := app.Exec(`INSERT INTO ` + name + ` VALUES ('rag://organization/document')`); err != nil {
					t.Fatal(err)
				}
				result, err := owner.Exec(`DELETE FROM ` + name + ` WHERE source LIKE 'rag://organization/%'`)
				if err != nil {
					t.Fatalf("delete from %s as the owner: %v", name, err)
				}
				if deleted, _ := result.RowsAffected(); deleted != 1 {
					t.Fatalf("the owner deleted %d rows from %s, want 1", deleted, name)
				}
				for _, role := range []string{"rag_provisioner", "rag_webhook"} {
					db := openRoleDB(t, databaseURL, role, role)
					_, err := db.Exec(`DELETE FROM ` + name)
					_ = db.Close()
					if !pgCode(err, "42501") {
						t.Fatalf("delete from %s as %s err=%v, want 42501", name, role, err)
					}
				}
			}

			// A schema that still holds passages is never handed to a tenant
			// created again under the same identifier.
			const reused = "00000000-0000-4000-8000-0000000021e5"
			insert := `INSERT INTO tenants (id, slug, name) VALUES ($1, 'index-reused', 'Reused')`
			if _, err := provisioner.Exec(insert, reused); err != nil {
				t.Fatal(err)
			}
			leftover := indexSchemaName(reused) + ".passages"
			if _, err := app.Exec(`CREATE TABLE ` + leftover + ` (source text)`); err != nil {
				t.Fatal(err)
			}
			if _, err := owner.Exec(`DELETE FROM tenants WHERE id = $1`, reused); err != nil {
				t.Fatal(err)
			}
			if _, err := provisioner.Exec(insert, reused); !pgCode(err, "2BP01") {
				t.Fatalf("tenant created over a schema that holds a table err=%v, want 2BP01", err)
			}
			if _, err := owner.Exec(`DROP TABLE ` + leftover); err != nil {
				t.Fatal(err)
			}
			if _, err := provisioner.Exec(insert, reused); err != nil {
				t.Fatalf("tenant created over an empty schema: %v", err)
			}
			assertIndexSchema(t, owner, indexSchemaName(reused))
		})
	}
}

// The prerequisites of migration 000021 are checked on the restricted
// cluster: the owner of the main cluster is a superuser and passes them all.
// Changing a prerequisite needs the bootstrap superuser of that cluster.
func TestIndexSchemaMigrationRequiresItsPrerequisites(t *testing.T) {
	databaseURL := os.Getenv("RAG_TEST_RESTRICTED_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("RAG_TEST_RESTRICTED_DATABASE_URL is not set")
	}
	ctx := context.Background()
	engine, owner, err := newMigrationEngine(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	admin := openRoleDB(t, databaseURL, "postgres", "postgres")
	restore := func() error {
		for _, statement := range []string{
			`REVOKE rag_app FROM rag`,
			`GRANT rag_app TO rag WITH INHERIT TRUE, SET FALSE`,
			`REVOKE CREATE ON SCHEMA public FROM PUBLIC`,
			`DO $$ BEGIN IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'index_probe') THEN DROP OWNED BY index_probe; DROP ROLE index_probe; END IF; END $$`,
			`UPDATE schema_migrations SET version=20, dirty=false WHERE dirty AND version=21`,
		} {
			if _, err := admin.Exec(statement); err != nil {
				return errors.New(statement + ": " + err.Error())
			}
		}
		return nil
	}
	if err := engine.Down(); err != nil && !errors.Is(err, migrate.ErrNoChange) && !errors.Is(err, migrate.ErrNilVersion) {
		t.Fatalf("clear database: %v", err)
	}
	t.Cleanup(func() {
		if err := restore(); err != nil {
			t.Errorf("restore prerequisites: %v", err)
		}
		if err := engine.Down(); err != nil && !errors.Is(err, migrate.ErrNoChange) && !errors.Is(err, migrate.ErrNilVersion) {
			t.Errorf("cleanup migrations: %v", err)
		}
		_, _ = engine.Close()
		_ = owner.Close()
		_ = admin.Close()
	})
	if err := engine.Steps(20); err != nil {
		t.Fatalf("migrate to 20: %v", err)
	}

	const membership = "role rag must inherit the privileges of rag_app before migration 000021"
	const creation = "role rag_app must not hold CREATE on schema public or on the database before migration 000021"
	for _, tc := range []struct {
		name       string
		statements []string
		want       string
	}{
		{name: "owner not a member of rag_app", statements: []string{`REVOKE rag_app FROM rag`}, want: membership},
		{
			name:       "owner may only SET ROLE rag_app",
			statements: []string{`REVOKE rag_app FROM rag`, `GRANT rag_app TO rag WITH INHERIT FALSE, SET TRUE`},
			want:       membership,
		},
		{
			name:       "rag_app creates in public through another role",
			statements: []string{`CREATE ROLE index_probe`, `GRANT CREATE ON SCHEMA public TO index_probe`, `GRANT index_probe TO rag_app`},
			want:       creation,
		},
	} {
		for _, statement := range tc.statements {
			if _, err := admin.Exec(statement); err != nil {
				t.Fatalf("%s: %s: %v", tc.name, statement, err)
			}
		}
		if err := engine.Steps(1); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: migration error = %v, want %q", tc.name, err, tc.want)
		}
		if err := restore(); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
	}

	// A CREATE on public left to PUBLIC, as before PostgreSQL 15, is revoked.
	if _, err := admin.Exec(`GRANT CREATE ON SCHEMA public TO PUBLIC`); err != nil {
		t.Fatal(err)
	}
	if err := engine.Steps(1); err != nil {
		t.Fatalf("migrate to 21 with CREATE on public granted to PUBLIC: %v", err)
	}
	var create bool
	if err := owner.QueryRow(`SELECT has_schema_privilege('rag_app', 'public', 'CREATE')`).Scan(&create); err != nil || create {
		t.Fatalf("rag_app still holds CREATE on public: %t %v", create, err)
	}
}
