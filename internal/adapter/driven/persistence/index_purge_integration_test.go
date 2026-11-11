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

// The purge of index storage itself is tested with the index adapter, on the
// tables amoxtli creates. This test covers the hook across both directions of
// migration 000022.
func TestIndexPurgeMigrationReplacesAndRestoresTheProductHook(t *testing.T) {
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
				if err := engine.Down(); err != nil && !errors.Is(err, migrate.ErrNoChange) && !errors.Is(err, migrate.ErrNilVersion) {
					t.Errorf("cleanup migrations: %v", err)
				}
				_, _ = engine.Close()
				_ = owner.Close()
			})
			hook := func() (body string, indexPurge, public bool) {
				t.Helper()
				err := owner.QueryRow(`
					SELECT p.prosrc,
					       to_regprocedure('public.purge_index_resources(text,uuid,uuid)') IS NOT NULL,
					       has_function_privilege('public', p.oid, 'EXECUTE')
					FROM pg_proc p WHERE p.oid = 'public.purge_product_resources(text,uuid,uuid)'::regprocedure`).Scan(&body, &indexPurge, &public)
				if err != nil {
					t.Fatal(err)
				}
				return body, indexPurge, public
			}

			if err := engine.Steps(21); err != nil {
				t.Fatalf("migrate to 21: %v", err)
			}
			foundation, _, _ := hook()
			if err := engine.Steps(1); err != nil {
				t.Fatalf("migrate to 22: %v", err)
			}
			if body, indexPurge, public := hook(); !strings.Contains(body, "public.purge_index_resources(kind, scope, target)") || !indexPurge || public {
				t.Fatalf("hook after 000022: body=%q index purge=%t executable by PUBLIC=%t", body, indexPurge, public)
			}
			var indexPurgePublic bool
			if err := owner.QueryRow(`SELECT has_function_privilege('public', 'public.purge_index_resources(text,uuid,uuid)', 'EXECUTE')`).Scan(&indexPurgePublic); err != nil || indexPurgePublic {
				t.Fatalf("purge_index_resources executable by PUBLIC=%t err=%v", indexPurgePublic, err)
			}

			if err := engine.Steps(-1); err != nil {
				t.Fatalf("roll back 000022: %v", err)
			}
			if body, indexPurge, public := hook(); strings.TrimSpace(body) != strings.TrimSpace(foundation) || indexPurge || public {
				t.Fatalf("hook after rollback: body=%q index purge=%t executable by PUBLIC=%t, want the foundation hook", body, indexPurge, public)
			}
			if err := engine.Steps(1); err != nil {
				t.Fatalf("migrate to 22 again: %v", err)
			}
		})
	}
}
