//go:build integration

package persistence

import (
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/beewii/rag/internal/adapter/driven/persistence/migrations"
)

func TestPluginGrantStoreSeedsWithoutRemoving(t *testing.T) {
	f := newPlatformStoreFixture(t)
	ctx := t.Context()
	app := journalPool(t, f, "rag_app")
	owner := journalPool(t, f, "rag")
	store := NewPluginGrantStore(app)

	// Concurrent and repeated seeds converge.
	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for range 4 {
		wg.Go(func() {
			errs <- store.SeedDefaultGrants(ctx, "billing", map[string][]string{"invoices.read": {"tenant:owner", "organization:member"}})
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	// Servers seeding several new keys at once never wait on each other:
	// every seed inserts in the same order.
	defaults := map[string][]string{}
	for _, key := range []string{"a.read", "b.read", "c.read", "d.read", "e.read", "f.read"} {
		defaults[key] = []string{"organization:member", "tenant:owner", "organization:admin"}
	}
	for round := range 5 {
		plugin := "race-" + strconv.Itoa(round)
		var seeds sync.WaitGroup
		failures := make(chan error, 8)
		for range 8 {
			seeds.Go(func() { failures <- store.SeedDefaultGrants(ctx, plugin, defaults) })
		}
		seeds.Wait()
		close(failures)
		for err := range failures {
			if err != nil {
				t.Fatalf("concurrent seed of %s: %v", plugin, err)
			}
		}
	}

	// A later manifest drops invoices.read and adds a key: the old grant stays.
	if err := store.SeedDefaultGrants(ctx, "billing", map[string][]string{"invoices.pay": {"tenant:owner"}}); err != nil {
		t.Fatal(err)
	}
	// Another plugin with the same key stays apart.
	if err := store.SeedDefaultGrants(ctx, "other", map[string][]string{"invoices.read": {"organization:admin"}}); err != nil {
		t.Fatal(err)
	}
	if err := store.SeedDefaultGrants(ctx, "billing", nil); err != nil {
		t.Fatal(err)
	}

	granted, err := store.GrantedPermissions(ctx, []string{"tenant:owner"})
	if err != nil {
		t.Fatal(err)
	}
	if got := granted["billing"]; !slices.Equal(got, []string{"invoices.pay", "invoices.read"}) || len(granted["other"]) != 0 || len(granted["race-0"]) != 6 {
		t.Fatalf("tenant:owner grants = %v", granted)
	}
	granted, err = store.GrantedPermissions(ctx, []string{"organization:member", "organization:admin"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(granted["billing"], []string{"invoices.read"}) || !slices.Equal(granted["other"], []string{"invoices.read"}) {
		t.Fatalf("organization grants = %v", granted)
	}
	if granted, err := store.GrantedPermissions(ctx, nil); err != nil || len(granted) != 0 {
		t.Fatalf("grants without a role = %v, %v", granted, err)
	}

	// The table refuses a role the host does not grant, and the application
	// role cannot remove or change a grant.
	if err := store.SeedDefaultGrants(ctx, "billing", map[string][]string{"invoices.read": {"tenant:admin"}}); err == nil {
		t.Fatal("an unknown role was stored")
	}
	if _, err := app.Exec(ctx, `DELETE FROM plugin_role_grants`); err == nil {
		t.Fatal("the application role removed a grant")
	}
	if _, err := app.Exec(ctx, `UPDATE plugin_role_grants SET role='admin:platform'`); err == nil {
		t.Fatal("the application role changed a grant")
	}

	// The down migration refuses while grants remain.
	tx, err := owner.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	down, err := migrations.Files.ReadFile("000039_plugin_role_grants.down.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, string(down)); err == nil || !strings.Contains(err.Error(), "plugin role grants exist") {
		t.Fatalf("down migration with rows: %v", err)
	}
}

func TestPluginGrantsMigrationRoundTrip(t *testing.T) {
	databaseURL := os.Getenv("RAG_TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("RAG_TEST_DATABASE_URL is not set")
	}
	f := newPlatformStoreFixture(t)
	ctx := t.Context()
	engine, _, err := newMigrationEngine(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = engine.Close() })
	owner := journalPool(t, f, "rag")
	tables := func() int {
		var count int
		if err := owner.QueryRow(ctx, `SELECT count(*) FROM pg_tables WHERE schemaname='public' AND tablename='plugin_role_grants'`).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	// Later migrations are rolled back first, so the round trip covers 000039.
	if version, _, err := engine.Version(); err != nil {
		t.Fatal(err)
	} else if version > 39 {
		if err := engine.Steps(39 - int(version)); err != nil {
			t.Fatalf("roll back to 000039: %v", err)
		}
	}
	for step, want := range []int{0, 1} {
		direction := -1
		if step == 1 {
			direction = 1
		}
		if err := engine.Steps(direction); err != nil {
			t.Fatalf("migration step %d: %v", direction, err)
		}
		if version, _, _ := engine.Version(); version != uint(38+step) {
			t.Fatalf("version = %d, want %d", version, 38+step)
		}
		if got := tables(); got != want {
			t.Fatalf("grant tables at %d = %d, want %d", 38+step, got, want)
		}
	}
	if err := NewPluginGrantStore(journalPool(t, f, "rag_app")).SeedDefaultGrants(ctx, "billing", map[string][]string{"invoices.read": {"tenant:owner"}}); err != nil {
		t.Fatalf("the application role cannot write after up, down, up: %v", err)
	}
}
