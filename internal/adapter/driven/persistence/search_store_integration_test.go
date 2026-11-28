//go:build integration

package persistence

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/beewii/rag/internal/adapter/driven/collectionaccess"
	collections "github.com/beewii/rag/internal/core/collections/domain"
	collectionservice "github.com/beewii/rag/internal/core/collections/service"
	search "github.com/beewii/rag/internal/core/search/domain"
	searchservice "github.com/beewii/rag/internal/core/search/service"
	"github.com/beewii/rag/internal/core/sources/catalog"
	tenancy "github.com/beewii/rag/internal/core/tenancy/domain"
)

// searchFixture searches through the real chain: the effective access
// service, the search access adapter, the search service and its store.
type searchFixture struct {
	*accessFixture
	search *searchservice.Catalog
}

func eachSearchCluster(t *testing.T, test func(t *testing.T, f *searchFixture)) {
	eachAccessCluster(t, func(t *testing.T, base *accessFixture) {
		access, err := collectionservice.NewAccess(base.collections)
		if err != nil {
			t.Fatal(err)
		}
		adapter, err := collectionaccess.NewSearch(access)
		if err != nil {
			t.Fatal(err)
		}
		catalog, err := searchservice.New(adapter, NewSearchStore(base.app), noKeywords{})
		if err != nil {
			t.Fatal(err)
		}
		test(t, &searchFixture{accessFixture: base, search: catalog})
	})
}

// noKeywords stands for the index, which the catalog search never asks.
type noKeywords struct{}

func (noKeywords) SearchKeywords(context.Context, search.Scope, []string, string) (search.Matches, error) {
	return search.Matches{}, errors.New("the catalog search asked the index")
}

func searchScope(t *testing.T, tenant, organization string) search.Scope {
	t.Helper()
	scope, err := search.NewScope(tenant, organization)
	if err != nil {
		t.Fatal(err)
	}
	return scope
}

// paths searches one page and returns the paths of its results.
func (f *searchFixture) paths(t *testing.T, scope search.Scope, account string, request search.Request) ([]string, string) {
	t.Helper()
	page, err := f.search.Search(t.Context(), scope, account, request)
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, item := range page.Results {
		paths = append(paths, item.Path)
	}
	return paths, page.Next
}

func entryAt(path, contentType string, modified time.Time) catalog.Entry {
	entry := catalogEntry(path)
	entry.ContentType, entry.ModifiedAt = contentType, modified
	return entry
}

func (f *searchFixture) link(t *testing.T, collectionID string, entries ...catalog.Entry) {
	t.Helper()
	if _, err := f.collections.AddDocuments(t.Context(), f.a1, f.actorA, collectionID, entryIDs(entries)); err != nil {
		t.Fatal(err)
	}
}

func TestCatalogSearchFiltersCombineWithinTheReadableSet(t *testing.T) {
	eachSearchCluster(t, func(t *testing.T, f *searchFixture) {
		march := time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)
		april := time.Date(2026, 4, 1, 9, 0, 0, 0, time.UTC)
		archives := f.source(t, f.sourceFixture.a1, f.sourceFixture.actorA, "Archives")
		reports := f.source(t, f.sourceFixture.a1, f.sourceFixture.actorA, "Reports")
		inArchives := f.record(t, f.sourceFixture.a1, archives.ID, catalogRun1,
			entryAt("legal/Annual-Report.pdf", "application/pdf", march),
			entryAt("legal/notes 100%.txt", "text/plain", april),
			entryAt("legal/unlinked.pdf", "application/pdf", march))
		inReports := f.record(t, f.sourceFixture.a1, reports.ID, catalogRun1, entryAt("reports/report_2026.pdf", "Application/PDF", april))
		contracts := f.collection(t, f.a1, f.actorA, "Contracts")
		board := f.collection(t, f.a1, f.actorA, "Board")
		f.link(t, contracts.ID, inArchives[0], inArchives[1], inReports[0])
		f.link(t, board.ID, inReports[0])
		f.grant(t, contracts.ID, collections.SubjectMember, grantReader)
		f.grant(t, board.ID, collections.SubjectTeam, grantTeam)
		scope := searchScope(t, sourceTenantA, sourceOrgA1)

		for name, tc := range map[string]struct {
			filter search.Filter
			want   string
		}{
			"everything readable":   {search.Filter{}, "legal/Annual-Report.pdf,legal/notes 100%.txt,reports/report_2026.pdf"},
			"name without case":     {search.Filter{Contains: "REPORT"}, "legal/Annual-Report.pdf,reports/report_2026.pdf"},
			"path":                  {search.Filter{Contains: "reports/"}, "reports/report_2026.pdf"},
			"literal percent":       {search.Filter{Contains: "100%"}, "legal/notes 100%.txt"},
			"literal underscore":    {search.Filter{Contains: "t_2"}, "reports/report_2026.pdf"},
			"content type":          {search.Filter{ContentType: "application/pdf"}, "legal/Annual-Report.pdf,reports/report_2026.pdf"},
			"source":                {search.Filter{SourceID: reports.ID}, "reports/report_2026.pdf"},
			"collection":            {search.Filter{CollectionID: board.ID}, "reports/report_2026.pdf"},
			"from, inclusive":       {search.Filter{ModifiedFrom: &april}, "legal/notes 100%.txt,reports/report_2026.pdf"},
			"to, inclusive":         {search.Filter{ModifiedTo: &march}, "legal/Annual-Report.pdf"},
			"both on one day":       {search.Filter{ModifiedFrom: &march, ModifiedTo: &march}, "legal/Annual-Report.pdf"},
			"combined with AND":     {search.Filter{Contains: "report", ContentType: "application/pdf", SourceID: archives.ID, ModifiedTo: &march}, "legal/Annual-Report.pdf"},
			"no match":              {search.Filter{Contains: "invoice"}, ""},
			"another tenant source": {search.Filter{SourceID: "93000000-0000-4000-8000-0000000000ef"}, ""},
		} {
			got, next := f.paths(t, scope, grantReader, search.Request{Filter: tc.filter})
			if strings.Join(got, ",") != tc.want || next != "" {
				t.Errorf("%s = %v next %q, want %s", name, got, next, tc.want)
			}
		}

		// The path is stored COLLATE "C": a non-ASCII directory still matches
		// without case.
		team := f.record(t, f.sourceFixture.a1, archives.ID, catalogRun2, entryAt("ÉQUIPE/plan.txt", "text/plain", march))
		f.link(t, contracts.ID, team...)
		for _, text := range []string{"équipe", "ÉQUIPE", "Équipe/"} {
			if got, _ := f.paths(t, scope, grantReader, search.Request{Filter: search.Filter{Contains: text}}); strings.Join(got, ",") != "ÉQUIPE/plan.txt" {
				t.Errorf("a non-ASCII path searched by %q = %v", text, got)
			}
		}
		if _, err := f.collections.RemoveDocuments(t.Context(), f.a1, f.actorA, contracts.ID, entryIDs(team)); err != nil {
			t.Fatal(err)
		}

		// A shared document names only the readable collections that hold
		// it, and the choices hold only readable sources and collections.
		secret := f.collection(t, f.a1, f.actorA, "Secret")
		f.link(t, secret.ID, inReports[0], inArchives[2])
		page, err := f.search.Search(t.Context(), scope, grantReader, search.Request{Filter: search.Filter{SourceID: reports.ID}})
		if err != nil || len(page.Results) != 1 || len(page.Results[0].Collections) != 2 || page.Results[0].Collections[0].Name != "Board" || page.Results[0].Collections[1].Name != "Contracts" {
			t.Fatalf("labels = %+v, %v", page.Results, err)
		}
		if result := page.Results[0]; result.SourceName != "Reports" || result.ContentType != "Application/PDF" || !result.ModifiedAt.Equal(april) {
			t.Fatalf("result = %+v", result)
		}
		choices, err := f.search.Choices(t.Context(), scope, grantReader)
		if err != nil || len(choices.Sources) != 2 || len(choices.Collections) != 2 || choices.Collections[0].Name != "Board" || choices.Collections[1].Name != "Contracts" {
			t.Fatalf("choices = %+v, %v", choices, err)
		}
		// A collection the member may not read is not found, never the rest.
		if _, err := f.search.Search(t.Context(), scope, grantReader, search.Request{Filter: search.Filter{CollectionID: secret.ID}}); !errors.Is(err, search.ErrNotFound) {
			t.Fatalf("an unreadable collection = %v", err)
		}
	})
}

func TestCatalogSearchFindsNothingOutsideEffectiveAccess(t *testing.T) {
	eachSearchCluster(t, func(t *testing.T, f *searchFixture) {
		archives := f.source(t, f.sourceFixture.a1, f.sourceFixture.actorA, "Archives")
		entries := f.record(t, f.sourceFixture.a1, archives.ID, catalogRun1, catalogEntry("a.pdf"), catalogEntry("b.pdf"))
		contracts := f.collection(t, f.a1, f.actorA, "Contracts")
		f.link(t, contracts.ID, entries[0])
		f.grant(t, contracts.ID, collections.SubjectMember, grantReader)
		a1 := searchScope(t, sourceTenantA, sourceOrgA1)

		if got, _ := f.paths(t, a1, grantReader, search.Request{}); strings.Join(got, ",") != "a.pdf" {
			t.Fatalf("the reader finds %v, want the linked document only", got)
		}
		for name, tc := range map[string]struct {
			scope   search.Scope
			account string
		}{
			"a member without a grant":           {a1, grantOther},
			"an administrator without a grant":   {a1, sourceUserA},
			"the reader in another organization": {searchScope(t, sourceTenantA, sourceOrgA2), grantReader},
			"a member of another tenant":         {searchScope(t, sourceTenantB, sourceOrgB1), sourceUserB},
			"another tenant naming A1":           {searchScope(t, sourceTenantB, sourceOrgA1), grantReader},
		} {
			if got, next := f.paths(t, tc.scope, tc.account, search.Request{}); len(got) != 0 || next != "" {
				t.Errorf("%s finds %v next %q", name, got, next)
			}
			if choices, err := f.search.Choices(t.Context(), tc.scope, tc.account); err != nil || len(choices.Sources) != 0 || len(choices.Collections) != 0 {
				t.Errorf("%s has choices %+v, %v", name, choices, err)
			}
		}

		// Each change takes effect on the next search.
		var disabled int64
		asTenant(t, f.owner, sourceTenantA, func(tx pgx.Tx) error {
			tag, err := tx.Exec(context.Background(), `UPDATE sources SET disabled_at = now() WHERE id = $1`, archives.ID)
			disabled = tag.RowsAffected()
			return err
		})
		if got, _ := f.paths(t, a1, grantReader, search.Request{}); disabled != 1 || len(got) != 1 {
			t.Fatalf("a disabled source hides %v", got)
		}
		organization := func(status tenancy.Status) tenancy.Organization {
			return tenancy.Organization{TenantID: sourceTenantA, ID: sourceOrgA1, Slug: "org-a1", Name: "Organization", Status: status}
		}
		if _, err := f.tenancy.EnsureOrganization(t.Context(), journalActor, organization(tenancy.StatusSuspended), nil); err != nil {
			t.Fatal(err)
		}
		if got, _ := f.paths(t, a1, grantReader, search.Request{}); len(got) != 0 {
			t.Fatalf("a suspended organization finds %v", got)
		}
		if _, err := f.tenancy.EnsureOrganization(t.Context(), journalActor, organization(tenancy.StatusActive), nil); err != nil {
			t.Fatal(err)
		}
		if got, _ := f.paths(t, a1, grantReader, search.Request{}); len(got) != 1 {
			t.Fatalf("the end of the suspension finds %v", got)
		}
		if _, err := f.collections.Revoke(t.Context(), f.a1, f.actorA, contracts.ID, collections.SubjectMember, grantReader); err != nil {
			t.Fatal(err)
		}
		if got, _ := f.paths(t, a1, grantReader, search.Request{}); len(got) != 0 {
			t.Fatalf("a revoked grant finds %v", got)
		}
	})
}

func TestCatalogSearchPagesByPathWithACursor(t *testing.T) {
	eachSearchCluster(t, func(t *testing.T, f *searchFixture) {
		archives := f.source(t, f.sourceFixture.a1, f.sourceFixture.actorA, "Archives")
		reports := f.source(t, f.sourceFixture.a1, f.sourceFixture.actorA, "Reports")
		var entries []catalog.Entry
		for i := range search.PageLength + 1 {
			entries = append(entries, catalogEntry(fmt.Sprintf("doc-%03d.pdf", i)))
		}
		recorded := f.record(t, f.sourceFixture.a1, archives.ID, catalogRun1, entries...)
		// The same path in another source ties on path and orders by
		// identifier.
		twin := f.record(t, f.sourceFixture.a1, reports.ID, catalogRun1, catalogEntry("doc-000.pdf"))
		contracts := f.collection(t, f.a1, f.actorA, "Contracts")
		f.link(t, contracts.ID, append(slices.Clone(recorded), twin...)...)
		f.grant(t, contracts.ID, collections.SubjectMember, grantReader)
		scope := searchScope(t, sourceTenantA, sourceOrgA1)

		first, next := f.paths(t, scope, grantReader, search.Request{})
		if len(first) != search.PageLength || next == "" || first[0] != "doc-000.pdf" || first[1] != "doc-000.pdf" {
			t.Fatalf("first page = %d %v, next %q", len(first), first[:2], next)
		}
		second, last := f.paths(t, scope, grantReader, search.Request{After: next})
		if len(second) != 2 || last != "" || second[1] != "doc-050.pdf" {
			t.Fatalf("second page = %v, next %q", second, last)
		}

		// A cursor no longer readable still positions the page; its path is
		// never shown.
		if _, err := f.collections.RemoveDocuments(t.Context(), f.a1, f.actorA, contracts.ID, []string{next}); err != nil {
			t.Fatal(err)
		}
		again, _ := f.paths(t, scope, grantReader, search.Request{After: next})
		if len(again) != 2 || again[0] != "doc-049.pdf" {
			t.Fatalf("after an unreadable cursor = %v", again)
		}
		// A cursor that left the catalog starts again from the first page,
		// and so does one of another organization.
		gone := recorded[10].ID
		if err := f.appExec(t, sourceTenantA, `DELETE FROM collection_documents WHERE entry_id = $1`, gone); err != nil {
			t.Fatal(err)
		}
		if err := f.appExec(t, sourceTenantA, `DELETE FROM indexing_tasks WHERE entry_id = $1`, gone); err != nil {
			t.Fatal(err)
		}
		if err := f.appExec(t, sourceTenantA, `DELETE FROM catalog_entries WHERE id = $1`, gone); err != nil {
			t.Fatal(err)
		}
		for name, cursor := range map[string]string{"deleted": gone, "foreign": "93000000-0000-4000-8000-0000000000ef"} {
			if restarted, _ := f.paths(t, scope, grantReader, search.Request{After: cursor}); len(restarted) != search.PageLength || restarted[0] != "doc-000.pdf" {
				t.Errorf("a %s cursor = %d results from %v", name, len(restarted), restarted[:1])
			}
		}
	})
}

func TestCatalogSearchRefusesAReadableSetAboveTheBound(t *testing.T) {
	eachSearchCluster(t, func(t *testing.T, f *searchFixture) {
		archives := f.source(t, f.sourceFixture.a1, f.sourceFixture.actorA, "Archives")
		contracts := f.collection(t, f.a1, f.actorA, "Contracts")
		small := f.collection(t, f.a1, f.actorA, "Small")
		f.grant(t, contracts.ID, collections.SubjectMember, grantReader)
		f.grant(t, small.ID, collections.SubjectMember, grantReader)
		asTenant(t, f.owner, sourceTenantA, func(tx pgx.Tx) error {
			ctx := context.Background()
			if _, err := tx.Exec(ctx, `INSERT INTO catalog_entries (tenant_id, organization_id, source_id, provider_id, name, path, size, modified_at, content_state, last_seen_run_id)
				SELECT $1, $2, $3, 'bulk-' || n, 'bulk-' || n, 'bulk/' || lpad(n::text, 6, '0'), 1, now(), 'new', $4 FROM generate_series(1, $5::int) n`,
				sourceTenantA, sourceOrgA1, archives.ID, catalogRun1, collections.MaxReadableEntries+1); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO collection_documents (tenant_id, organization_id, collection_id, entry_id)
				SELECT tenant_id, organization_id, $3, id FROM catalog_entries WHERE tenant_id = $1 AND organization_id = $2`, sourceTenantA, sourceOrgA1, contracts.ID); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `INSERT INTO collection_documents (tenant_id, organization_id, collection_id, entry_id)
				SELECT tenant_id, organization_id, $3, id FROM catalog_entries WHERE tenant_id = $1 AND organization_id = $2 AND path = 'bulk/000001'`, sourceTenantA, sourceOrgA1, small.ID)
			return err
		})
		scope := searchScope(t, sourceTenantA, sourceOrgA1)
		if _, err := f.search.Search(t.Context(), scope, grantReader, search.Request{}); !errors.Is(err, search.ErrTooManyEntries) {
			t.Fatalf("a readable set above the bound = %v", err)
		}
		// The choices still list the collections to narrow the search by.
		choices, err := f.search.Choices(t.Context(), scope, grantReader)
		if err != nil || len(choices.Collections) != 2 || len(choices.Sources) != 1 || choices.Sources[0].ID != archives.ID {
			t.Fatalf("choices above the bound = %+v, %v", choices, err)
		}
		// One collection within the bound is searchable.
		if got, _ := f.paths(t, scope, grantReader, search.Request{Filter: search.Filter{CollectionID: small.ID}}); strings.Join(got, ",") != "bulk/000001" {
			t.Fatalf("one collection = %v", got)
		}
		// Exactly the bound is searchable.
		if err := f.appExec(t, sourceTenantA, `DELETE FROM collection_documents WHERE collection_id = $1 AND entry_id = (SELECT id FROM catalog_entries WHERE path = 'bulk/020001')`, contracts.ID); err != nil {
			t.Fatal(err)
		}
		// Freshly written rows have no statistics yet: an index the planner
		// prefers over the primary key on such rows turned this search into a
		// scan per entry, of seconds instead of milliseconds.
		started := time.Now()
		if got, next := f.paths(t, scope, grantReader, search.Request{}); len(got) != search.PageLength || next == "" {
			t.Fatalf("a set at the bound = %d results, next %q", len(got), next)
		}
		if elapsed := time.Since(started); elapsed > 5*time.Second {
			t.Fatalf("a search at the bound took %v", elapsed)
		}
	})
}

func TestSearchStoreFiltersAndDescribesEveryReadableEntry(t *testing.T) {
	eachSearchCluster(t, func(t *testing.T, f *searchFixture) {
		ctx := t.Context()
		archives := f.source(t, f.sourceFixture.a1, f.sourceFixture.actorA, "Archives")
		var entries []catalog.Entry
		for i := range search.PageLength + 10 {
			entries = append(entries, entryAt(fmt.Sprintf("doc-%03d.pdf", i), "application/pdf", time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)))
		}
		entries = append(entries, entryAt("note.txt", "text/plain", time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)))
		recorded := f.record(t, f.sourceFixture.a1, archives.ID, catalogRun1, entries...)
		contracts := f.collection(t, f.a1, f.actorA, "Contracts")
		secret := f.collection(t, f.a1, f.actorA, "Secret")
		f.link(t, contracts.ID, recorded...)
		f.link(t, secret.ID, recorded[0])
		store := NewSearchStore(f.app)
		scope := searchScope(t, sourceTenantA, sourceOrgA1)

		// Every match, beyond one page, and only among the entries given.
		ids, err := store.FilterEntries(ctx, scope, entryIDs(recorded[:len(recorded)-1]), search.Filter{ContentType: "application/pdf"})
		if err != nil || len(ids) != search.PageLength+10 {
			t.Fatalf("filtered = %d, %v", len(ids), err)
		}
		if ids, err := store.FilterEntries(ctx, scope, entryIDs(recorded), search.Filter{ContentType: "application/pdf", Contains: "doc-00"}); err != nil || len(ids) != 10 {
			t.Fatalf("filters combined = %d, %v", len(ids), err)
		}
		// Description names only the readable collections, and nothing for
		// another scope.
		described, err := store.DescribeEntries(ctx, scope, []string{recorded[0].ID}, []string{contracts.ID})
		if err != nil || len(described) != 1 || len(described[0].Collections) != 1 || described[0].Collections[0].Name != "Contracts" || described[0].SourceName != "Archives" {
			t.Fatalf("described = %+v, %v", described, err)
		}
		for name, other := range map[string]search.Scope{"a sibling organization": searchScope(t, sourceTenantA, sourceOrgA2), "another tenant": searchScope(t, sourceTenantB, sourceOrgB1)} {
			if ids, err := store.FilterEntries(ctx, other, entryIDs(recorded), search.Filter{ContentType: "application/pdf"}); err != nil || len(ids) != 0 {
				t.Errorf("%s filters %d entries, %v", name, len(ids), err)
			}
			if described, err := store.DescribeEntries(ctx, other, entryIDs(recorded), []string{contracts.ID}); err != nil || len(described) != 0 {
				t.Errorf("%s describes %d entries, %v", name, len(described), err)
			}
		}
		if ids, err := store.FilterEntries(ctx, scope, nil, search.Filter{ContentType: "text/plain"}); err != nil || ids != nil {
			t.Fatalf("an empty set = %v, %v", ids, err)
		}
	})
}
