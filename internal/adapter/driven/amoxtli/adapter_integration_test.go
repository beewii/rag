//go:build integration

package amoxtli

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/url"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/beewii/rag/internal/core/indexing/domain"
)

// indexFixture is one cluster seen as the migration owner, who creates tenant
// index schemas, and as the application role, who runs the adapter. Until the
// provisioning migration exists, the tests create the schemas themselves.
type indexFixture struct {
	owner   *pgx.Conn
	adapter *Adapter
}

func eachCluster(t *testing.T, test func(t *testing.T, fixture *indexFixture)) {
	for _, variable := range []string{"RAG_TEST_DATABASE_URL", "RAG_TEST_RESTRICTED_DATABASE_URL"} {
		t.Run(variable, func(t *testing.T) {
			databaseURL := os.Getenv(variable)
			if databaseURL == "" {
				t.Skip(variable + " is not set")
			}
			ctx := context.Background()
			owner, err := pgx.Connect(ctx, databaseURL)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = owner.Close(ctx) })

			parsed, err := url.Parse(databaseURL)
			if err != nil {
				t.Fatal(err)
			}
			parsed.User = url.UserPassword("rag_app", "rag_app")
			base, err := pgxpool.ParseConfig(parsed.String())
			if err != nil {
				t.Fatal(err)
			}
			base.MaxConns = 4
			adapter := New(base)
			t.Cleanup(adapter.Close)
			test(t, &indexFixture{owner: owner, adapter: adapter})
		})
	}
}

func (f *indexFixture) newTenant(t *testing.T) string {
	t.Helper()
	tenantID := randomUUID(t)
	f.createSchema(t, tenantID)
	t.Cleanup(func() {
		f.adapter.RetireTenant(tenantID)
		f.dropSchema(t, tenantID)
	})
	return tenantID
}

func (f *indexFixture) createSchema(t *testing.T, tenantID string) {
	t.Helper()
	schema, err := SchemaName(tenantID)
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		fmt.Sprintf(`CREATE SCHEMA %s`, schema),
		fmt.Sprintf(`GRANT USAGE, CREATE ON SCHEMA %s TO rag_app`, schema),
	} {
		if _, err := f.owner.Exec(context.Background(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
}

func (f *indexFixture) dropSchema(t *testing.T, tenantID string) {
	t.Helper()
	schema, err := SchemaName(tenantID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.owner.Exec(context.Background(), fmt.Sprintf(`DROP SCHEMA IF EXISTS %s CASCADE`, schema)); err != nil {
		t.Errorf("drop schema %s: %v", schema, err)
	}
}

func randomUUID(t *testing.T) string {
	t.Helper()
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		t.Fatal(err)
	}
	raw[6] = raw[6]&0x0f | 0x40
	raw[8] = raw[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", raw[0:4], raw[4:6], raw[6:8], raw[8:10], raw[10:16])
}

func mustScope(t *testing.T, tenantID, organizationID string) domain.Scope {
	t.Helper()
	scope, err := domain.NewScope(tenantID, organizationID)
	if err != nil {
		t.Fatal(err)
	}
	return scope
}

func searchDocuments(t *testing.T, adapter *Adapter, scope domain.Scope, query string) []string {
	t.Helper()
	found, err := adapter.Search(context.Background(), scope, query, 10)
	if err != nil {
		t.Fatalf("search %q: %v", query, err)
	}
	ids := make([]string, 0, len(found))
	for _, result := range found {
		ids = append(ids, result.DocumentID)
	}
	return ids
}

func TestIndexFindsADocumentOnlyInItsOrganizationAndTenant(t *testing.T) {
	eachCluster(t, func(t *testing.T, fixture *indexFixture) {
		ctx := context.Background()
		tenantA, tenantB := fixture.newTenant(t), fixture.newTenant(t)
		organizationA1, organizationA2, organizationB1 := randomUUID(t), randomUUID(t), randomUUID(t)
		a1 := mustScope(t, tenantA, organizationA1)
		a2 := mustScope(t, tenantA, organizationA2)
		b1 := mustScope(t, tenantB, organizationB1)

		document := domain.Document{ID: "handbook", Passages: []domain.Passage{
			{ID: "p1", Text: "The zephyrine protocol governs the northern relay."},
			{ID: "p2", Text: "Maintenance windows are announced one week ahead."},
		}}
		if err := fixture.adapter.Replace(ctx, a1, document); err != nil {
			t.Fatalf("index for a1: %v", err)
		}
		// The same identifiers in another organization and another tenant
		// must stay separate documents.
		other := domain.Document{ID: "handbook", Passages: []domain.Passage{{ID: "p1", Text: "Quarterly budget of the southern office."}}}
		for _, scope := range []domain.Scope{a2, b1} {
			if err := fixture.adapter.Replace(ctx, scope, other); err != nil {
				t.Fatalf("index for %s: %v", scope.OrganizationID(), err)
			}
		}

		found, err := fixture.adapter.Search(ctx, a1, "zephyrine", 10)
		if err != nil {
			t.Fatal(err)
		}
		if len(found) != 1 || found[0].DocumentID != "handbook" || len(found[0].PassageIDs) != 1 || found[0].PassageIDs[0] != "p1" {
			t.Fatalf("a1 results = %+v, want passage p1 of handbook", found)
		}
		for name, scope := range map[string]domain.Scope{"another organization": a2, "another tenant": b1} {
			if ids := searchDocuments(t, fixture.adapter, scope, "zephyrine"); len(ids) != 0 {
				t.Fatalf("%s found %v", name, ids)
			}
		}
		if ids := searchDocuments(t, fixture.adapter, a2, "budget"); len(ids) != 1 {
			t.Fatalf("a2 budget results = %v, want its own document", ids)
		}
		if ids := searchDocuments(t, fixture.adapter, a1, "budget"); len(ids) != 0 {
			t.Fatalf("a1 found the document of a2: %v", ids)
		}
	})
}

func TestIndexReplaceAndDeleteStayInTheirScope(t *testing.T) {
	eachCluster(t, func(t *testing.T, fixture *indexFixture) {
		ctx := context.Background()
		tenantID := fixture.newTenant(t)
		first := mustScope(t, tenantID, randomUUID(t))
		second := mustScope(t, tenantID, randomUUID(t))
		for _, scope := range []domain.Scope{first, second} {
			document := domain.Document{ID: "notes", Passages: []domain.Passage{{ID: "p1", Text: "The obsidian ledger is archived."}}}
			if err := fixture.adapter.Replace(ctx, scope, document); err != nil {
				t.Fatal(err)
			}
		}

		replacement := domain.Document{ID: "notes", Passages: []domain.Passage{{ID: "p9", Text: "The cobalt register replaces it."}}}
		if err := fixture.adapter.Replace(ctx, first, replacement); err != nil {
			t.Fatal(err)
		}
		if ids := searchDocuments(t, fixture.adapter, first, "obsidian"); len(ids) != 0 {
			t.Fatalf("replaced passages are still found: %v", ids)
		}
		if ids := searchDocuments(t, fixture.adapter, first, "cobalt"); len(ids) != 1 {
			t.Fatalf("replacement not found: %v", ids)
		}
		if ids := searchDocuments(t, fixture.adapter, second, "obsidian"); len(ids) != 1 {
			t.Fatalf("replacing in one organization changed another: %v", ids)
		}

		if err := fixture.adapter.Delete(ctx, first, "notes"); err != nil {
			t.Fatal(err)
		}
		if err := fixture.adapter.Delete(ctx, first, "notes"); err != nil {
			t.Fatalf("deleting an absent document: %v", err)
		}
		if ids := searchDocuments(t, fixture.adapter, first, "cobalt"); len(ids) != 0 {
			t.Fatalf("deleted document is still found: %v", ids)
		}
		if ids := searchDocuments(t, fixture.adapter, second, "obsidian"); len(ids) != 1 {
			t.Fatalf("deleting in one organization changed another: %v", ids)
		}
	})
}

func TestIndexTablesLiveInTheTenantSchemaOwnedByTheApplicationRole(t *testing.T) {
	eachCluster(t, func(t *testing.T, fixture *indexFixture) {
		ctx := context.Background()
		tenantID := fixture.newTenant(t)
		scope := mustScope(t, tenantID, randomUUID(t))
		document := domain.Document{ID: "doc", Passages: []domain.Passage{{ID: "p1", Text: "A vermilion marker."}}}
		if err := fixture.adapter.Replace(ctx, scope, document); err != nil {
			t.Fatal(err)
		}
		schema, err := SchemaName(tenantID)
		if err != nil {
			t.Fatal(err)
		}

		var inTenant, inPublic, foreignOwner int
		err = fixture.owner.QueryRow(ctx, `
			SELECT count(*) FILTER (WHERE schemaname = $1),
			       count(*) FILTER (WHERE schemaname = 'public'),
			       count(*) FILTER (WHERE schemaname = $1 AND tableowner <> 'rag_app')
			FROM pg_tables WHERE tablename LIKE 'amoxtli\_%'`, schema).Scan(&inTenant, &inPublic, &foreignOwner)
		if err != nil {
			t.Fatal(err)
		}
		if inTenant == 0 || inPublic != 0 || foreignOwner != 0 {
			t.Fatalf("amoxtli tables: tenant schema=%d public=%d not owned by rag_app=%d", inTenant, inPublic, foreignOwner)
		}

		var path string
		if err := fixture.adapter.tenants[tenantID].pool.QueryRow(ctx, `SHOW search_path`).Scan(&path); err != nil {
			t.Fatal(err)
		}
		if want := schema + ",public"; path != want {
			t.Fatalf("search_path = %q, want %q", path, want)
		}
	})
}

func TestIndexRefusesATenantWithoutSchema(t *testing.T) {
	eachCluster(t, func(t *testing.T, fixture *indexFixture) {
		scope := mustScope(t, randomUUID(t), randomUUID(t))
		_, err := fixture.adapter.Search(context.Background(), scope, "anything", 10)
		if !errors.Is(err, domain.ErrStorageUnavailable) {
			t.Fatalf("error = %v, want ErrStorageUnavailable", err)
		}
		if len(fixture.adapter.tenants) != 0 {
			t.Fatal("a refused tenant must not keep a pool")
		}
	})
}

func TestIndexStartsFreshAfterATenantIsRetired(t *testing.T) {
	eachCluster(t, func(t *testing.T, fixture *indexFixture) {
		ctx := context.Background()
		tenantID := fixture.newTenant(t)
		scope := mustScope(t, tenantID, randomUUID(t))
		document := domain.Document{ID: "doc", Passages: []domain.Passage{{ID: "p1", Text: "A saffron beacon."}}}
		if err := fixture.adapter.Replace(ctx, scope, document); err != nil {
			t.Fatal(err)
		}

		// A purge drops the schema; the tenant UUID can then be provisioned
		// again and must get new tables, not the dropped ones.
		fixture.adapter.RetireTenant(tenantID)
		fixture.dropSchema(t, tenantID)
		fixture.createSchema(t, tenantID)

		if ids := searchDocuments(t, fixture.adapter, scope, "saffron"); len(ids) != 0 {
			t.Fatalf("a purged document came back: %v", ids)
		}
		if err := fixture.adapter.Replace(ctx, scope, document); err != nil {
			t.Fatalf("index after the schema was recreated: %v", err)
		}
		if ids := searchDocuments(t, fixture.adapter, scope, "saffron"); len(ids) != 1 {
			t.Fatalf("results after reindexing = %v", ids)
		}
	})
}

// amoxtli remembers a failed table creation for the life of an index value.
// The adapter must not keep such an index once the schema is repaired.
func TestIndexRecoversAfterAFailedFirstUse(t *testing.T) {
	eachCluster(t, func(t *testing.T, fixture *indexFixture) {
		ctx := context.Background()
		tenantID := randomUUID(t)
		schema, err := SchemaName(tenantID)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			fixture.adapter.RetireTenant(tenantID)
			fixture.dropSchema(t, tenantID)
		})
		for _, statement := range []string{
			fmt.Sprintf(`CREATE SCHEMA %s`, schema),
			fmt.Sprintf(`GRANT USAGE ON SCHEMA %s TO rag_app`, schema),
		} {
			if _, err := fixture.owner.Exec(ctx, statement); err != nil {
				t.Fatal(err)
			}
		}
		scope := mustScope(t, tenantID, randomUUID(t))
		document := domain.Document{ID: "doc", Passages: []domain.Passage{{ID: "p1", Text: "An indigo lantern."}}}

		if err := fixture.adapter.Replace(ctx, scope, document); err == nil {
			t.Fatal("indexing without CREATE on the schema must fail")
		}
		if len(fixture.adapter.tenants) != 0 {
			t.Fatal("an index that never worked must be discarded")
		}

		if _, err := fixture.owner.Exec(ctx, fmt.Sprintf(`GRANT CREATE ON SCHEMA %s TO rag_app`, schema)); err != nil {
			t.Fatal(err)
		}
		if err := fixture.adapter.Replace(ctx, scope, document); err != nil {
			t.Fatalf("index after the grant: %v", err)
		}
		if ids := searchDocuments(t, fixture.adapter, scope, "indigo"); len(ids) != 1 {
			t.Fatalf("results = %v", ids)
		}
	})
}
