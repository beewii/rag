//go:build integration

package amoxtli

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	amoxtliindex "github.com/bornholm/amoxtli/index"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/beewii/rag/internal/core/indexing/domain"
	"github.com/beewii/rag/internal/core/indexing/port/driven"
)

// These tests are the exit criterion of the indexing foundation: a synthetic
// document indexed for one organization is found by that organization and by
// nobody else. They go through the core port; SQL only checks where the rows
// are. Each one names the isolation layer whose removal makes it fail,
// because a result filter behind the engine hides a missing engine filter
// from a plain "the others find nothing" assertion.

// found searches through the port and returns "document/passage" pairs.
func found(t *testing.T, index driven.Index, scope domain.Scope, query string, limit int) []string {
	t.Helper()
	results, err := index.Search(context.Background(), scope, testProfile, query, limit, indexed(t, index.(*Adapter), scope, testProfile))
	if err != nil {
		t.Fatalf("search %q: %v", query, err)
	}
	var passages []string
	for _, result := range results {
		for _, passage := range result.PassageIDs {
			passages = append(passages, result.DocumentID+"/"+passage)
		}
	}
	return passages
}

// Fails without the tenant schema selection: two tenants would then share
// one set of tables, where the organization filter alone matches.
func TestIsolationDocumentIsFoundOnlyInItsTenantAndOrganization(t *testing.T) {
	eachCluster(t, func(t *testing.T, fixture *indexFixture) {
		ctx := context.Background()
		var index driven.Index = fixture.adapter
		tenantA, tenantB := fixture.newTenant(t), fixture.newTenant(t)
		owner := mustScope(t, tenantA, fixture.newOrganization(t, tenantA))
		sibling := mustScope(t, tenantA, fixture.newOrganization(t, tenantA))
		stranger := mustScope(t, tenantB, fixture.newOrganization(t, tenantB))

		document := domain.Document{ID: "handbook", Passages: []domain.Passage{
			{ID: "p1", Text: "The zephyrine protocol governs the northern relay."},
			{ID: "p2", Text: "Maintenance windows are announced one week ahead."},
		}}
		if err := index.Replace(ctx, owner, testProfile, vectored(document)); err != nil {
			t.Fatalf("index for the owner: %v", err)
		}
		// The same document identifier in the other scopes is another
		// document.
		other := domain.Document{ID: "handbook", Passages: []domain.Passage{{ID: "p1", Text: "Quarterly budget of the southern office."}}}
		for name, scope := range map[string]domain.Scope{"sibling organization": sibling, "other tenant": stranger} {
			if err := index.Replace(ctx, scope, testProfile, vectored(other)); err != nil {
				t.Fatalf("index for the %s: %v", name, err)
			}
		}

		if got := found(t, index, owner, "zephyrine", 10); !slices.Equal(got, []string{"handbook/p1"}) {
			t.Fatalf("the owner finds %v, want handbook/p1", got)
		}
		// The organization of tenant A named under tenant B: only the schema
		// of the tenant keeps this scope away from the rows of the owner.
		impostor := mustScope(t, tenantB, owner.OrganizationID())
		for name, scope := range map[string]domain.Scope{
			"sibling organization":                 sibling,
			"other tenant":                         stranger,
			"same organization under other tenant": impostor,
		} {
			if got := found(t, index, scope, "zephyrine", 10); len(got) != 0 {
				t.Fatalf("the %s finds %v", name, got)
			}
		}
		if got := found(t, index, owner, "budget", 10); len(got) != 0 {
			t.Fatalf("the owner finds the document of another scope: %v", got)
		}
		for name, scope := range map[string]domain.Scope{"sibling organization": sibling, "other tenant": stranger} {
			if got := found(t, index, scope, "budget", 10); !slices.Equal(got, []string{"handbook/p1"}) {
				t.Fatalf("the %s finds %v, want its own handbook/p1", name, got)
			}
		}

		// A tenant cannot write under the organization of another either.
		if err := index.Replace(ctx, impostor, testProfile, vectored(other)); !errors.Is(err, domain.ErrOwnerDeleted) {
			t.Fatalf("replace for an organization of another tenant = %v, want ErrOwnerDeleted", err)
		}
		if err := index.Delete(ctx, impostor, testProfile, document.ID); !errors.Is(err, domain.ErrOwnerDeleted) {
			t.Fatalf("delete for an organization of another tenant = %v, want ErrOwnerDeleted", err)
		}
		if got := found(t, index, owner, "zephyrine", 10); !slices.Equal(got, []string{"handbook/p1"}) {
			t.Fatalf("the owner finds %v after the refused writes, want handbook/p1", got)
		}
	})
}

// Fails without the organization filter of the engine: the passages of the
// other organization rank first, take the only slot, and are then dropped
// from the result, so the organization finds nothing.
func TestIsolationAnotherOrganizationNeverTakesTheResultSlots(t *testing.T) {
	eachCluster(t, func(t *testing.T, fixture *indexFixture) {
		ctx := context.Background()
		var index driven.Index = fixture.adapter
		tenantID := fixture.newTenant(t)
		quiet := mustScope(t, tenantID, fixture.newOrganization(t, tenantID))
		loud := mustScope(t, tenantID, fixture.newOrganization(t, tenantID))

		// One mention in a long passage against many in short ones.
		filler := strings.Repeat("The archive keeps ordinary records of ordinary days. ", 20)
		if err := index.Replace(ctx, quiet, testProfile, vectored(domain.Document{ID: "minutes", Passages: []domain.Passage{
			{ID: "p1", Text: filler + "A single quorvex was noted. " + filler},
		}})); err != nil {
			t.Fatal(err)
		}
		crowd := domain.Document{ID: "bulletin"}
		for position := range 8 {
			crowd.Passages = append(crowd.Passages, domain.Passage{
				ID:   fmt.Sprintf("p%d", position),
				Text: strings.Repeat("quorvex ", 12),
			})
		}
		if err := index.Replace(ctx, loud, testProfile, vectored(crowd)); err != nil {
			t.Fatal(err)
		}

		// The premise of this test, asked of the engine without the
		// organization filter: the other organization takes the only slot.
		fixture.adapter.mu.Lock()
		engine := fixture.adapter.tenants[indexKey{tenantID, testProfile.Storage}].search
		fixture.adapter.mu.Unlock()
		unfiltered, err := engine.Search(ctx, "quorvex", amoxtliindex.SearchOptions{MaxResults: 1})
		if err != nil {
			t.Fatal(err)
		}
		if len(unfiltered) != 1 || unfiltered[0].Source.Host != loud.OrganizationID() {
			t.Fatalf("unfiltered engine search = %+v, want a passage of the organization with many mentions: the ranking changed, rebuild the fixture", unfiltered)
		}

		if got := found(t, index, quiet, "quorvex", 1); !slices.Equal(got, []string{"minutes/p1"}) {
			t.Fatalf("the organization with one mention finds %v, want its own minutes/p1", got)
		}
		if got := found(t, index, loud, "quorvex", 1); len(got) != 1 || !strings.HasPrefix(got[0], "bulletin/p") {
			t.Fatalf("the organization with many mentions finds %v, want one passage of its bulletin", got)
		}
	})
}

// The application pool is the only one that serves several tenants: each
// write runs its lifecycle barrier there. With one connection in that pool,
// every request reuses the connection the previous tenant just used; the
// backend check confirms that the pool did not replace it in between.
func TestIsolationConnectionReusedAfterAnotherTenant(t *testing.T) {
	eachCluster(t, func(t *testing.T, fixture *indexFixture) {
		ctx := context.Background()
		tenantA, tenantB := fixture.newTenant(t), fixture.newTenant(t)
		scopeA := mustScope(t, tenantA, fixture.newOrganization(t, tenantA))
		scopeB := mustScope(t, tenantB, fixture.newOrganization(t, tenantB))

		base := fixture.adapter.base.Copy()
		base.MaxConns = 1
		app, err := pgxpool.NewWithConfig(ctx, base.Copy())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(app.Close)
		adapter, err := New(base, app)
		if err != nil {
			t.Fatal(err)
		}
		// Registered after the tenants, so it closes before their schemas
		// are dropped.
		t.Cleanup(adapter.Close)
		var index driven.Index = adapter

		// connection reads the one application connection between two
		// requests: its backend, and the tenant context a request left.
		connection := func() (backend int, tenant string) {
			t.Helper()
			if err := app.QueryRow(ctx, `SELECT pg_backend_pid(), coalesce(current_setting('app.tenant_id', true), '')`).Scan(&backend, &tenant); err != nil {
				t.Fatal(err)
			}
			return backend, tenant
		}
		first, _ := connection()

		for round := range 3 {
			for _, turn := range []struct {
				name          string
				scope         domain.Scope
				marker, other string
			}{
				{"tenant A", scopeA, "amberline", "bluestem"},
				{"tenant B", scopeB, "bluestem", "amberline"},
			} {
				document := domain.Document{ID: "journal", Passages: []domain.Passage{
					{ID: fmt.Sprintf("p%d", round), Text: fmt.Sprintf("Entry %d mentions the %s.", round, turn.marker)},
				}}
				if err := index.Replace(ctx, turn.scope, testProfile, vectored(document)); err != nil {
					t.Fatalf("round %d, %s: replace: %v", round, turn.name, err)
				}
				backend, tenant := connection()
				if backend != first || tenant != "" {
					t.Fatalf("round %d, %s: application connection backend=%d (first %d) tenant context=%q, want the same connection without a tenant", round, turn.name, backend, first, tenant)
				}
				if got, want := found(t, index, turn.scope, turn.marker, 10), []string{fmt.Sprintf("journal/p%d", round)}; !slices.Equal(got, want) {
					t.Fatalf("round %d, %s finds %v, want %v", round, turn.name, got, want)
				}
				if got := found(t, index, turn.scope, turn.other, 10); len(got) != 0 {
					t.Fatalf("round %d, %s finds the document of the other tenant: %v", round, turn.name, got)
				}
			}
		}

		// A tenant connection resolves names in its own schema for life.
		for _, tenantID := range []string{tenantA, tenantB} {
			schema, err := SchemaName(tenantID, testProfile)
			if err != nil {
				t.Fatal(err)
			}
			adapter.mu.Lock()
			pool := adapter.tenants[indexKey{tenantID, testProfile.Storage}].pool
			adapter.mu.Unlock()
			var path string
			if err := pool.QueryRow(ctx, `SHOW search_path`).Scan(&path); err != nil {
				t.Fatal(err)
			}
			if want := schema + ",public"; path != want {
				t.Fatalf("search_path of tenant %s = %q, want %q", tenantID, path, want)
			}
		}
	})
}

// Fails without the tenant schema selection, at the level of the database:
// the rows of a tenant are in its schema and nowhere else.
func TestIsolationIndexTablesExistOnlyInTenantSchemas(t *testing.T) {
	eachCluster(t, func(t *testing.T, fixture *indexFixture) {
		ctx := context.Background()
		var index driven.Index = fixture.adapter
		tenantA, tenantB := fixture.newTenant(t), fixture.newTenant(t)
		scopes := map[string]domain.Scope{
			tenantA: mustScope(t, tenantA, fixture.newOrganization(t, tenantA)),
			tenantB: mustScope(t, tenantB, fixture.newOrganization(t, tenantB)),
		}
		for _, scope := range scopes {
			if err := index.Replace(ctx, scope, testProfile, vectored(domain.Document{ID: "ledger", Passages: []domain.Passage{{ID: "p1", Text: "A verdigris ledger."}}})); err != nil {
				t.Fatal(err)
			}
		}

		var inPublic, elsewhere int
		if err := fixture.owner.QueryRow(ctx, `
			SELECT count(*) FILTER (WHERE schemaname = 'public'),
			       count(*) FILTER (WHERE schemaname !~ '^idx_[0-9a-f]{32}_p[0-9]+$')
			FROM pg_tables WHERE tablename LIKE 'amoxtli\_%'`).Scan(&inPublic, &elsewhere); err != nil {
			t.Fatal(err)
		}
		if inPublic != 0 || elsewhere != 0 {
			t.Fatalf("amoxtli tables in public=%d, outside tenant index schemas=%d, want none", inPublic, elsewhere)
		}
		for tenantID, scope := range scopes {
			schema, err := SchemaName(tenantID, testProfile)
			if err != nil {
				t.Fatal(err)
			}
			var tables, own, foreign int
			if err := fixture.owner.QueryRow(ctx, fmt.Sprintf(`
				SELECT (SELECT count(*) FROM pg_tables WHERE schemaname = $1 AND tablename LIKE 'amoxtli\_%%'),
				       (SELECT count(*) FROM %[1]s.amoxtli_chunks WHERE source = $2),
				       (SELECT count(*) FROM %[1]s.amoxtli_chunks WHERE source <> $2)`, schema),
				schema, source(scope.OrganizationID(), "ledger").String()).Scan(&tables, &own, &foreign); err != nil {
				t.Fatal(err)
			}
			if tables == 0 || own == 0 || foreign != 0 {
				t.Fatalf("schema %s: amoxtli tables=%d, chunks of its tenant=%d, of another=%d, want its own chunks only", schema, tables, own, foreign)
			}
		}
	})
}
