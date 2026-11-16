//go:build integration

package amoxtli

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
	"github.com/beewii/rag/internal/adapter/driven/indexsearch"
	"github.com/beewii/rag/internal/adapter/driven/persistence"
	collectionservice "github.com/beewii/rag/internal/core/collections/service"
	"github.com/beewii/rag/internal/core/indexing/domain"
	"github.com/beewii/rag/internal/core/indexing/reindex"
	search "github.com/beewii/rag/internal/core/search/domain"
	searchservice "github.com/beewii/rag/internal/core/search/service"
	"github.com/beewii/rag/internal/core/sources/catalog"
	sources "github.com/beewii/rag/internal/core/sources/domain"
)

// keywordOrganization is an organization with a source, a reader granted
// one collection, and a member granted nothing.
type keywordOrganization struct {
	scope              domain.Scope
	source, collection string
	reader, stranger   string
}

// keywordFixture searches through the whole chain: effective access, the
// catalog store, the Searcher and this index adapter.
type keywordFixture struct {
	*indexFixture
	search *searchservice.Catalog
}

func eachKeywordCluster(t *testing.T, test func(t *testing.T, f *keywordFixture)) {
	eachCluster(t, func(t *testing.T, base *indexFixture) {
		access, err := collectionservice.NewAccess(persistence.NewCollectionStore(base.app))
		if err != nil {
			t.Fatal(err)
		}
		indexAccess, err := collectionaccess.New(access)
		if err != nil {
			t.Fatal(err)
		}
		searcher, err := reindex.NewSearcher(persistence.NewReindexStore(base.app), base.adapter, indexAccess, nil, []domain.Profile{testProfile})
		if err != nil {
			t.Fatal(err)
		}
		keywords, err := indexsearch.New(searcher)
		if err != nil {
			t.Fatal(err)
		}
		searchAccess, err := collectionaccess.NewSearch(access)
		if err != nil {
			t.Fatal(err)
		}
		catalog, err := searchservice.New(searchAccess, persistence.NewSearchStore(base.app), keywords)
		if err != nil {
			t.Fatal(err)
		}
		test(t, &keywordFixture{indexFixture: base, search: catalog})
	})
}

func (f *keywordFixture) organization(t *testing.T, tenantID string) keywordOrganization {
	t.Helper()
	ctx := context.Background()
	org := keywordOrganization{scope: mustScope(t, tenantID, f.newOrganization(t, tenantID)), reader: randomUUID(t), stranger: randomUUID(t)}
	err := f.asTenant(tenantID, func(tx pgx.Tx) error {
		for _, user := range []string{org.reader, org.stranger} {
			if _, err := tx.Exec(ctx, `INSERT INTO users (id, tenant_id, email) VALUES ($1, $2, $3)`, user, tenantID, user+"@example.test"); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO organization_memberships (tenant_id, organization_id, user_id) VALUES ($1, $2, $3)`, tenantID, org.scope.OrganizationID(), user); err != nil {
				return err
			}
		}
		if err := tx.QueryRow(ctx, `INSERT INTO sources (tenant_id, organization_id, provider, name, location) VALUES ($1, $2, 's3', 'Archives', '{}') RETURNING id`,
			tenantID, org.scope.OrganizationID()).Scan(&org.source); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `INSERT INTO collections (tenant_id, organization_id, name) VALUES ($1, $2, 'Contracts') RETURNING id`,
			tenantID, org.scope.OrganizationID()).Scan(&org.collection); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO collection_grants (tenant_id, organization_id, collection_id, user_id) VALUES ($1, $2, $3, $4)`,
			tenantID, org.scope.OrganizationID(), org.collection, org.reader)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = f.asTenant(tenantID, func(tx pgx.Tx) error {
			for _, statement := range []string{
				`DELETE FROM collection_grants WHERE organization_id = $1`, `DELETE FROM collection_documents WHERE organization_id = $1`,
				`DELETE FROM collections WHERE organization_id = $1`, `DELETE FROM indexing_tasks WHERE organization_id = $1`,
				`DELETE FROM catalog_entries WHERE organization_id = $1`, `DELETE FROM sources WHERE organization_id = $1`,
				`DELETE FROM organization_memberships WHERE organization_id = $1`,
			} {
				if _, err := tx.Exec(ctx, statement, org.scope.OrganizationID()); err != nil {
					return err
				}
			}
			_, err := tx.Exec(ctx, `DELETE FROM users WHERE id = ANY($1::uuid[])`, []string{org.reader, org.stranger})
			return err
		})
	})
	return org
}

type keywordDocument struct {
	path, contentType string
	passages          []string
	// unlinked keeps the document out of the collection.
	unlinked bool
}

// index records documents in the catalog, links them to the collection
// unless told otherwise, and indexes their passages under their entry
// identifier, and returns the entry identifiers by path.
func (f *keywordFixture) index(t *testing.T, org keywordOrganization, documents ...keywordDocument) map[string]string {
	t.Helper()
	ctx := context.Background()
	target, err := sources.NewScope(org.scope.TenantID(), org.scope.OrganizationID())
	if err != nil {
		t.Fatal(err)
	}
	entries := make([]catalog.Entry, len(documents))
	for i, document := range documents {
		entries[i] = catalog.Entry{ProviderID: document.path, Name: document.path[strings.LastIndex(document.path, "/")+1:], Path: document.path, Size: 10,
			ContentType: document.contentType, ModifiedAt: time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC), State: catalog.ContentNew}
	}
	stored, err := persistence.NewCatalogStore(f.app).RecordPage(ctx, target, org.source, pipelineRun, entries)
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]string{}
	for i, entry := range stored {
		ids[entry.Path] = entry.ID
		passages := make([]domain.Passage, len(documents[i].passages))
		for j, text := range documents[i].passages {
			passages[j] = domain.Passage{ID: fmt.Sprintf("p%d", j+1), Text: text}
		}
		if err := f.adapter.Replace(ctx, org.scope, testProfile, vectored(domain.Document{ID: entry.ID, Passages: passages})); err != nil {
			t.Fatal(err)
		}
		if documents[i].unlinked {
			continue
		}
		if err := f.asTenant(org.scope.TenantID(), func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `INSERT INTO collection_documents (tenant_id, organization_id, collection_id, entry_id) VALUES ($1, $2, $3, $4)`,
				org.scope.TenantID(), org.scope.OrganizationID(), org.collection, entry.ID)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	return ids
}

func (f *keywordFixture) find(t *testing.T, org keywordOrganization, account string, request search.Request) []search.Result {
	t.Helper()
	scope, err := search.NewScope(org.scope.TenantID(), org.scope.OrganizationID())
	if err != nil {
		t.Fatal(err)
	}
	page, err := f.search.Search(context.Background(), scope, account, request)
	if err != nil {
		t.Fatalf("search %q: %v", request.Keywords, err)
	}
	if page.Next != "" {
		t.Fatalf("a keyword search is paged: %q", page.Next)
	}
	return page.Results
}

func paths(results []search.Result) string {
	var found []string
	for _, result := range results {
		found = append(found, result.Path)
	}
	return strings.Join(found, ",")
}

// markedText renders a snippet with its matches between brackets.
func markedText(snippet search.Snippet) string {
	runes := []rune(snippet.Text)
	var out strings.Builder
	last := 0
	for _, span := range snippet.Matches {
		out.WriteString(string(runes[last:span.Start]) + "[" + string(runes[span.Start:span.End]) + "]")
		last = span.End
	}
	return out.String() + string(runes[last:])
}

func TestKeywordSearchMatchesLexicallyWithSnippets(t *testing.T) {
	eachKeywordCluster(t, func(t *testing.T, f *keywordFixture) {
		tenantID := f.newTenant(t)
		org := f.organization(t, tenantID)
		f.index(t, org,
			keywordDocument{path: "en/report.txt", contentType: "text/plain", passages: []string{
				"The committee of the northern office approved several quarterly reports yesterday, after a long discussion about budgets.",
				"Unrelated notes about the parking lot.",
			}},
			keywordDocument{path: "fr/rapport.txt", contentType: "text/plain", passages: []string{
				"La direction générale a publié hier les rapports trimestriels de l'équipe, après une longue discussion sur les budgets.",
			}},
			keywordDocument{path: "fr/chats.txt", contentType: "text/plain", passages: []string{
				"Les chats dorment toute la journée sur le canapé du salon pendant que les enfants jouent dehors avec leurs amis.",
			}},
		)

		results := f.find(t, org, org.reader, search.Request{Keywords: "report"})
		if paths(results) != "en/report.txt" || len(results[0].Snippets) != 1 || results[0].SourceName != "Archives" || len(results[0].Collections) != 1 {
			t.Fatalf("report = %+v", results)
		}
		if snippet := markedText(results[0].Snippets[0]); !strings.Contains(snippet, "[reports]") {
			t.Fatalf("snippet = %q", snippet)
		}
		if results := f.find(t, org, org.reader, search.Request{Keywords: "invoice"}); len(results) != 0 {
			t.Fatalf("no match found %s", paths(results))
		}
		// Case and accents are ignored, and an inflected French form
		// matches.
		for _, keywords := range []string{"EQUIPE", "équipe", "rapport"} {
			if results := f.find(t, org, org.reader, search.Request{Keywords: keywords}); paths(results) != "fr/rapport.txt" {
				t.Errorf("%q found %s", keywords, paths(results))
			}
		}
		// Quotes and operators are separators.
		if results := f.find(t, org, org.reader, search.Request{Keywords: `"quarterly" & (budgets|nothing) -`}); !strings.Contains(paths(results), "en/report.txt") {
			t.Errorf("operators found %s", paths(results))
		}
		// A query longer than the bound is refused.
		scope, _ := search.NewScope(org.scope.TenantID(), org.scope.OrganizationID())
		if _, err := f.search.Search(context.Background(), scope, org.reader, search.Request{Keywords: strings.Repeat("w ", search.MaxKeywordsWords+1)}); !errors.Is(err, search.ErrInvalidFilter) {
			t.Fatalf("an over-long query = %v", err)
		}
	})
}

// Fails if the filters ran after the index: the stronger matches of another
// type would take every place, and the readable one would be cut.
func TestKeywordSearchAppliesTheFiltersBeforeTheLimit(t *testing.T) {
	eachKeywordCluster(t, func(t *testing.T, f *keywordFixture) {
		tenantID := f.newTenant(t)
		org := f.organization(t, tenantID)
		var documents []keywordDocument
		for i := range search.MaxKeywordResults + 5 {
			documents = append(documents, keywordDocument{path: fmt.Sprintf("pdf/%02d.pdf", i), contentType: "application/pdf",
				passages: []string{"Quasar quasar quasar: the quasar survey of the quasar field.", "Quasar spectra and quasar redshifts."}})
		}
		documents = append(documents, keywordDocument{path: "text/note.txt", contentType: "text/plain", passages: []string{"A note that mentions a quasar once, among many other words."}})
		f.index(t, org, documents...)

		if results := f.find(t, org, org.reader, search.Request{Keywords: "quasar"}); len(results) != search.MaxKeywordResults || slices.ContainsFunc(results, func(r search.Result) bool { return r.Path == "text/note.txt" }) {
			t.Fatalf("unfiltered = %d results: %s", len(results), paths(results))
		}
		results := f.find(t, org, org.reader, search.Request{Keywords: "quasar", Filter: search.Filter{ContentType: "text/plain"}})
		if paths(results) != "text/note.txt" {
			t.Fatalf("filtered = %s", paths(results))
		}
		// A document with several matched passages gets one snippet each.
		results = f.find(t, org, org.reader, search.Request{Keywords: "quasar", Filter: search.Filter{Contains: "pdf/00"}})
		if paths(results) != "pdf/00.pdf" || len(results[0].Snippets) != 2 {
			t.Fatalf("one document = %+v", results)
		}
	})
}

func TestKeywordSearchFindsNothingOutsideEffectiveAccess(t *testing.T) {
	eachKeywordCluster(t, func(t *testing.T, f *keywordFixture) {
		tenantID := f.newTenant(t)
		org := f.organization(t, tenantID)
		sibling := f.organization(t, tenantID)
		ids := f.index(t, org,
			keywordDocument{path: "open.txt", contentType: "text/plain", passages: []string{"The zephyrine protocol, open to the reader."}},
			keywordDocument{path: "closed.txt", contentType: "text/plain", passages: []string{"The zephyrine protocol, in no collection."}, unlinked: true},
		)
		f.index(t, sibling, keywordDocument{path: "sibling.txt", contentType: "text/plain", passages: []string{"The zephyrine protocol of the sibling."}})

		if results := f.find(t, org, org.reader, search.Request{Keywords: "zephyrine"}); paths(results) != "open.txt" {
			t.Fatalf("the reader found %s", paths(results))
		}
		for name, account := range map[string]string{"a member without a grant": org.stranger, "a member of the sibling": sibling.reader} {
			if results := f.find(t, org, account, search.Request{Keywords: "zephyrine"}); len(results) != 0 {
				t.Errorf("%s found %s", name, paths(results))
			}
		}
		// A collection the member may not read is not found.
		scope, _ := search.NewScope(org.scope.TenantID(), org.scope.OrganizationID())
		if _, err := f.search.Search(context.Background(), scope, org.reader, search.Request{Keywords: "zephyrine", Filter: search.Filter{CollectionID: sibling.collection}}); !errors.Is(err, search.ErrNotFound) {
			t.Fatalf("another collection = %v", err)
		}
		// The passage read stays in the organization of its scope.
		if texts, err := f.adapter.Passages(context.Background(), sibling.scope, testProfile, []domain.PassageRef{{DocumentID: ids["open.txt"], PassageID: "p1"}}); err != nil || len(texts) != 0 {
			t.Fatalf("a passage read from the sibling = %v, %v", texts, err)
		}
		// A revoked grant takes effect on the next search.
		if err := f.asTenant(tenantID, func(tx pgx.Tx) error {
			_, err := tx.Exec(context.Background(), `DELETE FROM collection_grants WHERE organization_id = $1`, org.scope.OrganizationID())
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if results := f.find(t, org, org.reader, search.Request{Keywords: "zephyrine"}); len(results) != 0 {
			t.Fatalf("a revoked grant found %s", paths(results))
		}
	})
}
