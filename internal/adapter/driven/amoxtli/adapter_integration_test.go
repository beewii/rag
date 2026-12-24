//go:build integration

package amoxtli

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/url"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/beewii/rag/internal/adapter/driven/persistence"
	"github.com/beewii/rag/internal/core/indexing/domain"
)

var clusterVariables = []string{"RAG_TEST_DATABASE_URL", "RAG_TEST_RESTRICTED_DATABASE_URL"}

// TestMain rolls the migrations back once the tests are done, so the clusters
// are left as the persistence tests expect them.
func TestMain(m *testing.M) {
	code := m.Run()
	for _, variable := range clusterVariables {
		databaseURL := os.Getenv(variable)
		if databaseURL == "" {
			continue
		}
		if _, err := persistence.Migrate(context.Background(), databaseURL, persistence.MigrationDownAll); err != nil {
			fmt.Fprintf(os.Stderr, "roll back %s: %v\n", variable, err)
			code = 1
		}
	}
	os.Exit(code)
}

// indexFixture is one migrated cluster seen as the migration owner, who
// creates tenants, and as the application role, who runs the adapter.
type indexFixture struct {
	owner   *pgx.Conn
	app     *pgxpool.Pool
	adapter *Adapter
}

func eachCluster(t *testing.T, test func(t *testing.T, fixture *indexFixture)) {
	for _, variable := range clusterVariables {
		t.Run(variable, func(t *testing.T) {
			databaseURL := os.Getenv(variable)
			if databaseURL == "" {
				t.Skip(variable + " is not set")
			}
			ctx := context.Background()
			if _, err := persistence.Migrate(ctx, databaseURL, persistence.MigrationUp); err != nil {
				t.Fatal(err)
			}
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
			app, err := pgxpool.NewWithConfig(ctx, base.Copy())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(app.Close)
			adapter, err := New(base, app)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(adapter.Close)
			test(t, &indexFixture{owner: owner, app: app, adapter: adapter})
		})
	}
}

// newTenant inserts a tenant: migration 000021 creates its index schema.
func (f *indexFixture) newTenant(t *testing.T) string {
	t.Helper()
	tenantID := randomUUID(t)
	ctx := context.Background()
	if _, err := f.owner.Exec(ctx, `INSERT INTO tenants (id, slug, name) VALUES ($1, $2, 'Index tenant')`, tenantID, "index-"+tenantID); err != nil {
		t.Fatalf("insert tenant: %v", err)
	}
	t.Cleanup(func() {
		f.adapter.RetireTenant(tenantID)
		for _, profile := range domain.Profiles() {
			f.dropProfileSchema(t, tenantID, profile)
		}
		// A purged tenant is already gone; these statements then delete
		// nothing.
		err := f.asTenant(tenantID, func(tx pgx.Tx) error {
			for _, statement := range []string{
				`DELETE FROM organization_index_profiles WHERE tenant_id = $1`,
				`DELETE FROM resource_deletions WHERE tenant_id = $1`,
				`DELETE FROM tenancy_events WHERE tenant_id = $1`,
				`DELETE FROM organizations WHERE tenant_id = $1`,
				`DELETE FROM tenants WHERE id = $1`,
			} {
				if _, err := tx.Exec(ctx, statement, tenantID); err != nil {
					return fmt.Errorf("%s: %w", statement, err)
				}
			}
			return nil
		})
		if err != nil {
			t.Errorf("delete tenant %s: %v", tenantID, err)
		}
	})
	return tenantID
}

// newOrganization inserts an organization of the tenant: the write barrier
// refuses a scope whose organization does not exist.
func (f *indexFixture) newOrganization(t *testing.T, tenantID string) string {
	t.Helper()
	organizationID := randomUUID(t)
	err := f.asTenant(tenantID, func(tx pgx.Tx) error {
		_, err := tx.Exec(context.Background(), `INSERT INTO organizations (id, tenant_id, slug, name) VALUES ($1, $2, $3, 'Index organization')`, organizationID, tenantID, "index-"+organizationID)
		return err
	})
	if err != nil {
		t.Fatalf("insert organization: %v", err)
	}
	return organizationID
}

// asTenant runs statements as the owner under the row security context of a
// tenant, which binds the restricted owner too.
func (f *indexFixture) asTenant(tenantID string, statements func(pgx.Tx) error) error {
	ctx := context.Background()
	tx, err := f.owner.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT set_config('app.tenant_id', $1, true)`, tenantID); err != nil {
		return err
	}
	if err := statements(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// createSchema recreates by hand the schema of a tenant whose schema a test
// dropped, with the grants of migration 000021.
func (f *indexFixture) createSchema(t *testing.T, tenantID string) {
	t.Helper()
	schema, err := SchemaName(tenantID, testProfile)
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
	f.dropProfileSchema(t, tenantID, testProfile)
}

func (f *indexFixture) dropProfileSchema(t *testing.T, tenantID string, profile domain.Profile) {
	t.Helper()
	schema, err := SchemaName(tenantID, profile)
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
	found, err := adapter.Search(context.Background(), scope, testProfile, query, 10, indexed(t, adapter, scope, testProfile))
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
		organizationA1, organizationA2, organizationB1 := fixture.newOrganization(t, tenantA), fixture.newOrganization(t, tenantA), fixture.newOrganization(t, tenantB)
		a1 := mustScope(t, tenantA, organizationA1)
		a2 := mustScope(t, tenantA, organizationA2)
		b1 := mustScope(t, tenantB, organizationB1)

		document := domain.Document{ID: "handbook", Passages: []domain.Passage{
			{ID: "p1", Text: "The zephyrine protocol governs the northern relay."},
			{ID: "p2", Text: "Maintenance windows are announced one week ahead."},
		}}
		if err := fixture.adapter.Replace(ctx, a1, testProfile, vectored(document)); err != nil {
			t.Fatalf("index for a1: %v", err)
		}
		// The same identifiers in another organization and another tenant
		// must stay separate documents.
		other := domain.Document{ID: "handbook", Passages: []domain.Passage{{ID: "p1", Text: "Quarterly budget of the southern office."}}}
		for _, scope := range []domain.Scope{a2, b1} {
			if err := fixture.adapter.Replace(ctx, scope, testProfile, vectored(other)); err != nil {
				t.Fatalf("index for %s: %v", scope.OrganizationID(), err)
			}
		}

		found, err := fixture.adapter.Search(ctx, a1, testProfile, "zephyrine", 10, indexed(t, fixture.adapter, a1, testProfile))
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
		first := mustScope(t, tenantID, fixture.newOrganization(t, tenantID))
		second := mustScope(t, tenantID, fixture.newOrganization(t, tenantID))
		for _, scope := range []domain.Scope{first, second} {
			document := domain.Document{ID: "notes", Passages: []domain.Passage{{ID: "p1", Text: "The obsidian ledger is archived."}}}
			if err := fixture.adapter.Replace(ctx, scope, testProfile, vectored(document)); err != nil {
				t.Fatal(err)
			}
		}

		replacement := domain.Document{ID: "notes", Passages: []domain.Passage{{ID: "p9", Text: "The cobalt register replaces it."}}}
		if err := fixture.adapter.Replace(ctx, first, testProfile, vectored(replacement)); err != nil {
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

		if err := fixture.adapter.Delete(ctx, first, testProfile, "notes"); err != nil {
			t.Fatal(err)
		}
		if err := fixture.adapter.Delete(ctx, first, testProfile, "notes"); err != nil {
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
		scope := mustScope(t, tenantID, fixture.newOrganization(t, tenantID))
		document := domain.Document{ID: "doc", Passages: []domain.Passage{{ID: "p1", Text: "A vermilion marker."}}}
		if err := fixture.adapter.Replace(ctx, scope, testProfile, vectored(document)); err != nil {
			t.Fatal(err)
		}
		schema, err := SchemaName(tenantID, testProfile)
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
		if err := fixture.adapter.tenants[indexKey{tenantID, testProfile.Storage}].pool.QueryRow(ctx, `SHOW search_path`).Scan(&path); err != nil {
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
		_, err := fixture.adapter.Search(context.Background(), scope, testProfile, "anything", 10, indexed(t, fixture.adapter, scope, testProfile))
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
		scope := mustScope(t, tenantID, fixture.newOrganization(t, tenantID))
		document := domain.Document{ID: "doc", Passages: []domain.Passage{{ID: "p1", Text: "A saffron beacon."}}}
		if err := fixture.adapter.Replace(ctx, scope, testProfile, vectored(document)); err != nil {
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
		if err := fixture.adapter.Replace(ctx, scope, testProfile, vectored(document)); err != nil {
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
		tenantID := fixture.newTenant(t)
		schema, err := SchemaName(tenantID, testProfile)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fixture.owner.Exec(ctx, fmt.Sprintf(`REVOKE CREATE ON SCHEMA %s FROM rag_app`, schema)); err != nil {
			t.Fatal(err)
		}
		scope := mustScope(t, tenantID, fixture.newOrganization(t, tenantID))
		document := domain.Document{ID: "doc", Passages: []domain.Passage{{ID: "p1", Text: "An indigo lantern."}}}

		if err := fixture.adapter.Replace(ctx, scope, testProfile, vectored(document)); err == nil {
			t.Fatal("indexing without CREATE on the schema must fail")
		}
		if len(fixture.adapter.tenants) != 0 {
			t.Fatal("an index that never worked must be discarded")
		}

		if _, err := fixture.owner.Exec(ctx, fmt.Sprintf(`GRANT CREATE ON SCHEMA %s TO rag_app`, schema)); err != nil {
			t.Fatal(err)
		}
		if err := fixture.adapter.Replace(ctx, scope, testProfile, vectored(document)); err != nil {
			t.Fatalf("index after the grant: %v", err)
		}
		if ids := searchDocuments(t, fixture.adapter, scope, "indigo"); len(ids) != 1 {
			t.Fatalf("results = %v", ids)
		}
	})
}

func TestIndexConcurrentReplaceKeepsOneVersion(t *testing.T) {
	eachCluster(t, func(t *testing.T, fixture *indexFixture) {
		ctx := context.Background()
		tenantID := fixture.newTenant(t)
		organizationID := fixture.newOrganization(t, tenantID)
		scope := mustScope(t, tenantID, organizationID)
		schema, err := SchemaName(tenantID, testProfile)
		if err != nil {
			t.Fatal(err)
		}
		query := fmt.Sprintf(`SELECT array_agg(section_id ORDER BY section_id) FROM %s.amoxtli_chunks WHERE source = $1`, schema)

		// Without the document lock, writes that overlap leave the passages
		// of both versions. Each round releases its writers together so that
		// the last write of a document overlaps the others.
		for round := range 10 {
			id := fmt.Sprintf("contract-%d", round)
			versions := []domain.Document{
				{ID: id, Passages: []domain.Passage{{ID: "a1", Text: "The tangerine clause."}, {ID: "a2", Text: "The tangerine annex."}}},
				{ID: id, Passages: []domain.Passage{{ID: "b1", Text: "The ultramarine clause."}, {ID: "b2", Text: "The ultramarine annex."}}},
			}
			release := make(chan struct{})
			failures := make(chan error, 8)
			var writers sync.WaitGroup
			for writer := range 8 {
				writers.Add(1)
				go func() {
					defer writers.Done()
					<-release
					if err := fixture.adapter.Replace(ctx, scope, testProfile, vectored(versions[writer%2])); err != nil {
						failures <- err
					}
				}()
			}
			close(release)
			writers.Wait()
			close(failures)
			for err := range failures {
				t.Fatalf("concurrent replace: %v", err)
			}

			var passages []string
			// The application role owns the tables; the restricted owner cannot read them.
			if err := fixture.app.QueryRow(ctx, query, source(organizationID, id).String()).Scan(&passages); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(passages, []string{"a1", "a2"}) && !slices.Equal(passages, []string{"b1", "b2"}) {
				t.Fatalf("round %d: indexed passages = %v, want exactly one version", round, passages)
			}
		}
	})
}

func TestIndexSearchLimitBoundsPassages(t *testing.T) {
	eachCluster(t, func(t *testing.T, fixture *indexFixture) {
		ctx := context.Background()
		tenantID := fixture.newTenant(t)
		scope := mustScope(t, tenantID, fixture.newOrganization(t, tenantID))
		large := domain.Document{ID: "large"}
		for position := range 6 {
			large.Passages = append(large.Passages, domain.Passage{
				ID:   fmt.Sprintf("p%d", position),
				Text: fmt.Sprintf("The quasar survey, chapter %d.", position),
			})
		}
		small := domain.Document{ID: "small", Passages: []domain.Passage{{ID: "p0", Text: "One note on a quasar."}}}
		for _, document := range []domain.Document{large, small} {
			if err := fixture.adapter.Replace(ctx, scope, testProfile, vectored(document)); err != nil {
				t.Fatal(err)
			}
		}
		passages := func(found []domain.SearchResult) int {
			total := 0
			for _, result := range found {
				total += len(result.PassageIDs)
			}
			return total
		}

		for _, limit := range []int{1, 3} {
			found, err := fixture.adapter.Search(ctx, scope, testProfile, "quasar", limit, indexed(t, fixture.adapter, scope, testProfile))
			if err != nil {
				t.Fatal(err)
			}
			if got := passages(found); got != limit {
				t.Fatalf("limit %d returned %d passages in %+v", limit, got, found)
			}
		}
		found, err := fixture.adapter.Search(ctx, scope, testProfile, "quasar", 20, indexed(t, fixture.adapter, scope, testProfile))
		if err != nil {
			t.Fatal(err)
		}
		if len(found) != 2 || passages(found) != 7 {
			t.Fatalf("results = %+v, want the 7 matching passages of both documents", found)
		}
	})
}

func TestIndexReportsStorageDroppedUnderAnOpenPool(t *testing.T) {
	eachCluster(t, func(t *testing.T, fixture *indexFixture) {
		ctx := context.Background()
		tenantID := fixture.newTenant(t)
		scope := mustScope(t, tenantID, fixture.newOrganization(t, tenantID))
		document := domain.Document{ID: "doc", Passages: []domain.Passage{{ID: "p1", Text: "A malachite seal."}}}
		if err := fixture.adapter.Replace(ctx, scope, testProfile, vectored(document)); err != nil {
			t.Fatal(err)
		}

		fixture.dropSchema(t, tenantID)
		if _, err := fixture.adapter.Search(ctx, scope, testProfile, "malachite", 10, indexed(t, fixture.adapter, scope, testProfile)); !errors.Is(err, domain.ErrStorageUnavailable) {
			t.Fatalf("search after the schema was dropped: %v, want ErrStorageUnavailable", err)
		}
		if err := fixture.adapter.Replace(ctx, scope, testProfile, vectored(document)); !errors.Is(err, domain.ErrStorageUnavailable) {
			t.Fatalf("replace after the schema was dropped: %v, want ErrStorageUnavailable", err)
		}
		if len(fixture.adapter.tenants) != 0 {
			t.Fatal("a tenant without storage must not keep a pool")
		}

		fixture.createSchema(t, tenantID)
		if err := fixture.adapter.Replace(ctx, scope, testProfile, vectored(document)); err != nil {
			t.Fatalf("replace after the schema was recreated: %v", err)
		}
		if ids := searchDocuments(t, fixture.adapter, scope, "malachite"); len(ids) != 1 {
			t.Fatalf("results = %v", ids)
		}
	})
}

func TestIndexRetireWaitsForAWriteInFlight(t *testing.T) {
	eachCluster(t, func(t *testing.T, fixture *indexFixture) {
		ctx := context.Background()
		tenantID := fixture.newTenant(t)
		organizationID := fixture.newOrganization(t, tenantID)
		scope := mustScope(t, tenantID, organizationID)
		document := domain.Document{ID: "doc", Passages: []domain.Passage{{ID: "p1", Text: "A cerulean ribbon."}}}
		// Open the tenant first, so the write below is in flight on a
		// published pool.
		if ids := searchDocuments(t, fixture.adapter, scope, "cerulean"); len(ids) != 0 {
			t.Fatalf("results = %v", ids)
		}
		schema, err := SchemaName(tenantID, testProfile)
		if err != nil {
			t.Fatal(err)
		}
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

		retired := make(chan struct{})
		go func() {
			fixture.adapter.RetireTenant(tenantID)
			close(retired)
		}()
		select {
		case <-retired:
			t.Fatal("the tenant was retired while a write was in flight")
		case err := <-written:
			t.Fatalf("the write returned before the document lock was released: %v", err)
		case <-time.After(300 * time.Millisecond):
		}

		unlock()
		if err := <-written; err != nil {
			t.Fatalf("write in flight during retirement: %v", err)
		}
		select {
		case <-retired:
		case <-time.After(10 * time.Second):
			t.Fatal("the tenant was not retired after its write returned")
		}
		if ids := searchDocuments(t, fixture.adapter, scope, "cerulean"); len(ids) != 1 {
			t.Fatalf("results after retirement = %v", ids)
		}
	})
}

// A purge can retire a tenant while a first use is still opening its index.
// That first use must end on an index opened after the retirement.
func TestIndexFirstUseSurvivesARetirement(t *testing.T) {
	eachCluster(t, func(t *testing.T, fixture *indexFixture) {
		ctx := context.Background()
		tenantID := fixture.newTenant(t)
		scope := mustScope(t, tenantID, fixture.newOrganization(t, tenantID))
		schema, err := SchemaName(tenantID, testProfile)
		if err != nil {
			t.Fatal(err)
		}
		// The first use of a schema waits for this lock.
		if _, err := fixture.owner.Exec(ctx, `SELECT pg_advisory_lock(hashtextextended($1, 0))`, schema); err != nil {
			t.Fatal(err)
		}
		unlocked := false
		unlock := func() {
			if unlocked {
				return
			}
			unlocked = true
			if _, err := fixture.owner.Exec(ctx, `SELECT pg_advisory_unlock(hashtextextended($1, 0))`, schema); err != nil {
				t.Errorf("unlock: %v", err)
			}
		}
		t.Cleanup(unlock)

		searched := make(chan error, 1)
		go func() {
			_, err := fixture.adapter.Search(ctx, scope, testProfile, "anything", 10, indexed(t, fixture.adapter, scope, testProfile))
			searched <- err
		}()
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
				t.Fatal("the first use never waited for the schema lock")
			}
			time.Sleep(10 * time.Millisecond)
		}

		before := fixture.adapter.retirements[tenantID]
		fixture.adapter.RetireTenant(tenantID)
		unlock()
		if err := <-searched; err != nil {
			t.Fatalf("first use across a retirement: %v", err)
		}
		if fixture.adapter.retirements[tenantID] == before || fixture.adapter.tenants[indexKey{tenantID, testProfile.Storage}] == nil {
			t.Fatal("the tenant must end with an index opened after its retirement")
		}
	})
}

// A purge can drop a schema while its index is still opening. The caller must
// learn that the storage is gone, not get an opaque engine error.
func TestIndexReportsStorageDroppedDuringFirstUse(t *testing.T) {
	eachCluster(t, func(t *testing.T, fixture *indexFixture) {
		ctx := context.Background()
		tenantID := fixture.newTenant(t)
		scope := mustScope(t, tenantID, fixture.newOrganization(t, tenantID))
		schema, err := SchemaName(tenantID, testProfile)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fixture.owner.Exec(ctx, `SELECT pg_advisory_lock(hashtextextended($1, 0))`, schema); err != nil {
			t.Fatal(err)
		}
		unlocked := false
		unlock := func() {
			if unlocked {
				return
			}
			unlocked = true
			if _, err := fixture.owner.Exec(ctx, `SELECT pg_advisory_unlock(hashtextextended($1, 0))`, schema); err != nil {
				t.Errorf("unlock: %v", err)
			}
		}
		t.Cleanup(unlock)

		searched := make(chan error, 1)
		go func() {
			_, err := fixture.adapter.Search(ctx, scope, testProfile, "anything", 10, indexed(t, fixture.adapter, scope, testProfile))
			searched <- err
		}()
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
				t.Fatal("the first use never waited for the schema lock")
			}
			time.Sleep(10 * time.Millisecond)
		}

		fixture.dropSchema(t, tenantID)
		unlock()
		if err := <-searched; !errors.Is(err, domain.ErrStorageUnavailable) {
			t.Fatalf("first use on a dropped schema: %v, want ErrStorageUnavailable", err)
		}
		if len(fixture.adapter.tenants) != 0 {
			t.Fatal("a tenant without storage must not keep a pool")
		}
		var inPublic int
		if err := fixture.owner.QueryRow(ctx, `SELECT count(*) FROM pg_tables WHERE schemaname = 'public' AND tablename LIKE 'amoxtli\_%'`).Scan(&inPublic); err != nil {
			t.Fatal(err)
		}
		if inPublic != 0 {
			t.Fatalf("amoxtli created %d tables in public", inPublic)
		}
	})
}

// Each pool a first use opens holds connections, so the first users of one
// tenant must share a single open.
func TestIndexFirstUsersShareOneOpen(t *testing.T) {
	eachCluster(t, func(t *testing.T, fixture *indexFixture) {
		ctx := context.Background()
		tenantID := fixture.newTenant(t)
		scope := mustScope(t, tenantID, fixture.newOrganization(t, tenantID))
		schema, err := SchemaName(tenantID, testProfile)
		if err != nil {
			t.Fatal(err)
		}
		// The first use of a schema waits for this lock.
		if _, err := fixture.owner.Exec(ctx, `SELECT pg_advisory_lock(hashtextextended($1, 0))`, schema); err != nil {
			t.Fatal(err)
		}
		unlocked := false
		unlock := func() {
			if unlocked {
				return
			}
			unlocked = true
			if _, err := fixture.owner.Exec(ctx, `SELECT pg_advisory_unlock(hashtextextended($1, 0))`, schema); err != nil {
				t.Errorf("unlock: %v", err)
			}
		}
		t.Cleanup(unlock)

		const users = 4
		searched := make(chan error, users)
		for range users {
			go func() {
				_, err := fixture.adapter.Search(ctx, scope, testProfile, "anything", 10, indexed(t, fixture.adapter, scope, testProfile))
				searched <- err
			}()
		}
		// Every open in flight waits for the schema lock on a connection of
		// its own: more than one waiter means more than one pool.
		observed := false
		settled := time.Now().Add(300 * time.Millisecond)
		deadline := time.Now().Add(10 * time.Second)
		for !observed || time.Now().Before(settled) {
			var waiting int
			if err := fixture.owner.QueryRow(ctx, `SELECT count(*) FROM pg_locks WHERE locktype = 'advisory' AND NOT granted`).Scan(&waiting); err != nil {
				t.Fatal(err)
			}
			if waiting > 1 {
				t.Fatalf("%d first uses are opening the tenant, want one", waiting)
			}
			if waiting == 1 && !observed {
				observed = true
				settled = time.Now().Add(300 * time.Millisecond)
			}
			if time.Now().After(deadline) {
				t.Fatal("the first use never waited for the schema lock")
			}
			time.Sleep(10 * time.Millisecond)
		}

		unlock()
		for range users {
			if err := <-searched; err != nil {
				t.Fatalf("first use: %v", err)
			}
		}
		if len(fixture.adapter.tenants) != 1 || len(fixture.adapter.opening) != 0 {
			t.Fatalf("tenants=%d opening=%d, want one published index", len(fixture.adapter.tenants), len(fixture.adapter.opening))
		}
	})
}

// The purge runs as the migration owner on tables the application role owns.
// On the restricted cluster the owner is not a superuser: it reaches them
// through its membership in rag_app.
func TestIndexRowsCanBeDeletedByTheMigrationOwner(t *testing.T) {
	eachCluster(t, func(t *testing.T, fixture *indexFixture) {
		ctx := context.Background()
		tenantID := fixture.newTenant(t)
		organizationID := fixture.newOrganization(t, tenantID)
		scope := mustScope(t, tenantID, organizationID)
		document := domain.Document{ID: "doc", Passages: []domain.Passage{{ID: "p1", Text: "A cobalt anchor."}}}
		if err := fixture.adapter.Replace(ctx, scope, testProfile, vectored(document)); err != nil {
			t.Fatal(err)
		}
		schema, err := SchemaName(tenantID, testProfile)
		if err != nil {
			t.Fatal(err)
		}
		prefix := "rag://" + organizationID + "/%"
		// The document carries its entry key, so its metadata has a row too.
		for table, rows := range map[string]int64{"amoxtli_chunks": 1, "amoxtli_document_metadata": 1} {
			tag, err := fixture.owner.Exec(ctx, fmt.Sprintf(`DELETE FROM %s.%s WHERE source LIKE $1`, schema, table), prefix)
			if err != nil {
				t.Fatalf("delete from %s as the owner: %v", table, err)
			}
			if tag.RowsAffected() != rows {
				t.Fatalf("the owner deleted %d rows from %s, want %d", tag.RowsAffected(), table, rows)
			}
		}
		if ids := searchDocuments(t, fixture.adapter, scope, "cobalt"); len(ids) != 0 {
			t.Fatalf("results after the owner deleted the rows = %v", ids)
		}
	})
}

// A write holds a transaction of the application pool. The writes of one
// tenant beyond the size of its pool must wait before taking one, or a burst
// on one tenant would drain the pool every request shares.
func TestIndexWritesOfATenantHoldABoundedShareOfTheApplicationPool(t *testing.T) {
	eachCluster(t, func(t *testing.T, fixture *indexFixture) {
		ctx := context.Background()
		tenantID := fixture.newTenant(t)
		organizationID := fixture.newOrganization(t, tenantID)
		scope := mustScope(t, tenantID, organizationID)
		// Open the tenant first: its first use takes a lock of its own.
		if ids := searchDocuments(t, fixture.adapter, scope, "anything"); len(ids) != 0 {
			t.Fatalf("results = %v", ids)
		}
		schema, err := SchemaName(tenantID, testProfile)
		if err != nil {
			t.Fatal(err)
		}
		// Every write waits for the lock of its document, held here.
		const writers = tenantPoolMaxConns + 2
		var keys []string
		for n := range writers {
			keys = append(keys, documentLockKey(schema, organizationID, fmt.Sprintf("doc-%d", n)))
		}
		for _, key := range keys {
			if _, err := fixture.owner.Exec(ctx, `SELECT pg_advisory_lock(hashtextextended($1, 0))`, key); err != nil {
				t.Fatal(err)
			}
		}
		unlocked := false
		unlock := func() {
			if unlocked {
				return
			}
			unlocked = true
			for _, key := range keys {
				if _, err := fixture.owner.Exec(ctx, `SELECT pg_advisory_unlock(hashtextextended($1, 0))`, key); err != nil {
					t.Errorf("unlock: %v", err)
				}
			}
		}
		t.Cleanup(unlock)

		written := make(chan error, writers)
		for n := range writers {
			document := domain.Document{ID: fmt.Sprintf("doc-%d", n), Passages: []domain.Passage{{ID: "p1", Text: "A viridian compass."}}}
			go func() { written <- fixture.adapter.Replace(ctx, scope, testProfile, vectored(document)) }()
		}
		reached := false
		settled := time.Now().Add(300 * time.Millisecond)
		deadline := time.Now().Add(10 * time.Second)
		for !reached || time.Now().Before(settled) {
			held := fixture.app.Stat().AcquiredConns()
			if held > tenantPoolMaxConns {
				t.Fatalf("the writes of one tenant hold %d application connections, want %d at most", held, tenantPoolMaxConns)
			}
			if held == tenantPoolMaxConns && !reached {
				reached = true
				settled = time.Now().Add(300 * time.Millisecond)
			}
			if time.Now().After(deadline) {
				t.Fatal("the writes never waited for their document locks")
			}
			time.Sleep(10 * time.Millisecond)
		}

		// A write waiting for its turn ends with its request.
		canceled, cancel := context.WithCancel(ctx)
		cancel()
		extra := domain.Document{ID: "doc-extra", Passages: []domain.Passage{{ID: "p1", Text: "A viridian compass."}}}
		if err := fixture.adapter.Replace(canceled, scope, testProfile, vectored(extra)); !errors.Is(err, context.Canceled) {
			t.Fatalf("a canceled write waiting for its turn = %v, want its context error", err)
		}

		unlock()
		for range writers {
			if err := <-written; err != nil {
				t.Fatalf("write: %v", err)
			}
		}
		if ids := searchDocuments(t, fixture.adapter, scope, "viridian"); len(ids) != writers {
			t.Fatalf("indexed documents = %v, want %d", ids, writers)
		}
	})
}
