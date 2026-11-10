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
)

func TestIndexExtensionsAreInstalledInPublic(t *testing.T) {
	for _, variable := range []string{"RAG_TEST_DATABASE_URL", "RAG_TEST_RESTRICTED_DATABASE_URL"} {
		t.Run(variable, func(t *testing.T) {
			databaseURL := os.Getenv(variable)
			if databaseURL == "" {
				t.Skip(variable + " is not set")
			}
			db := openRoleDB(t, databaseURL, "rag", "rag")
			t.Cleanup(func() { _ = db.Close() })
			for _, name := range []string{"unaccent", "vector"} {
				var schema string
				err := db.QueryRowContext(t.Context(), `SELECT n.nspname FROM pg_extension e JOIN pg_namespace n ON n.oid = e.extnamespace WHERE e.extname = $1`, name).Scan(&schema)
				if err != nil {
					t.Fatalf("extension %s: %v", name, err)
				}
				if schema != "public" {
					t.Fatalf("extension %s is in schema %s, want public", name, schema)
				}
			}
		})
	}
}

// This test owns and clears the configured database. It drops and restores an
// extension, so it needs the bootstrap superuser of the main test cluster.
func TestIndexExtensionMigrationRequiresExtensionsInPublic(t *testing.T) {
	databaseURL := os.Getenv("RAG_TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("RAG_TEST_DATABASE_URL is not set")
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
		restoreVectorExtension(t, owner)
		if err := engine.Down(); err != nil && !errors.Is(err, migrate.ErrNoChange) && !errors.Is(err, migrate.ErrNilVersion) {
			t.Errorf("cleanup migrations: %v", err)
		}
		if sourceErr, databaseErr := engine.Close(); sourceErr != nil || databaseErr != nil {
			t.Errorf("close migrator: source=%v database=%v", sourceErr, databaseErr)
		}
		if err := owner.Close(); err != nil {
			t.Errorf("close database: %v", err)
		}
	})
	if err := engine.Steps(19); err != nil {
		t.Fatalf("migrate to 19: %v", err)
	}

	const want = "extension vector must be installed in schema public before migration 000020"
	for name, statements := range map[string][]string{
		"missing":        {`DROP EXTENSION vector`},
		"another schema": {`DROP EXTENSION vector`, `CREATE SCHEMA index_extension_probe`, `CREATE EXTENSION vector WITH SCHEMA index_extension_probe`},
	} {
		for _, statement := range statements {
			if _, err := owner.ExecContext(ctx, statement); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
		}
		err := engine.Steps(1)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%s: migration error = %v, want %q", name, err, want)
		}
		restoreVectorExtension(t, owner)
	}

	if err := engine.Steps(1); err != nil {
		t.Fatalf("migrate to 20 with both extensions in public: %v", err)
	}
}

// restoreVectorExtension puts vector back in public and clears the dirty flag a
// refused migration 000020 leaves behind.
func restoreVectorExtension(t *testing.T, owner *sql.DB) {
	t.Helper()
	for _, statement := range []string{
		`DROP EXTENSION IF EXISTS vector`,
		`DROP SCHEMA IF EXISTS index_extension_probe`,
		`CREATE EXTENSION vector WITH SCHEMA public`,
		`UPDATE schema_migrations SET version=19, dirty=false WHERE dirty AND version=20`,
	} {
		if _, err := owner.ExecContext(context.Background(), statement); err != nil {
			t.Fatalf("restore vector extension: %v", err)
		}
	}
}
