//go:build integration

package amoxtli

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/beewii/rag/internal/core/indexing/domain"
)

func documentIDs(results []domain.SearchResult) []string {
	ids := make([]string, 0, len(results))
	for _, result := range results {
		ids = append(ids, result.DocumentID)
	}
	return ids
}

// Fails if the filter ran after the ranking and the limit: the unreadable
// document matches better, so it would take the only place and the readable
// one would be cut.
func TestSearchFilterAppliesBeforeTheRankingAndTheLimit(t *testing.T) {
	eachCluster(t, func(t *testing.T, fixture *indexFixture) {
		ctx := context.Background()
		tenantID := fixture.newTenant(t)
		scope := mustScope(t, tenantID, fixture.newOrganization(t, tenantID))
		sibling := mustScope(t, tenantID, fixture.newOrganization(t, tenantID))
		unreadable := domain.Document{ID: "secret", Passages: []domain.Passage{
			{ID: "p1", Text: "Quasar quasar quasar: the quasar survey of the quasar field."},
			{ID: "p2", Text: "Quasar spectra and quasar redshifts."},
		}}
		readable := domain.Document{ID: "open", Passages: []domain.Passage{{ID: "p1", Text: "A note that mentions a quasar once, among many other words."}}}
		for _, document := range []domain.Document{unreadable, readable} {
			if err := fixture.adapter.Replace(ctx, scope, testProfile, vectored(document)); err != nil {
				t.Fatal(err)
			}
		}
		if err := fixture.adapter.Replace(ctx, sibling, testProfile, vectored(unreadable)); err != nil {
			t.Fatal(err)
		}

		found, err := fixture.adapter.Search(ctx, scope, testProfile, "quasar", 1, []string{"open"})
		if err != nil || !slices.Equal(documentIDs(found), []string{"open"}) {
			t.Fatalf("filtered search = %v, %v, want the readable document in the only place", documentIDs(found), err)
		}
		found, err = fixture.adapter.Search(ctx, scope, testProfile, "quasar", 10, []string{"open", "secret"})
		if err != nil || len(found) != 2 || found[0].DocumentID != "secret" {
			t.Fatalf("search of both = %v, %v", documentIDs(found), err)
		}
		// A document named by another organization stays out: the
		// organization boundary holds whatever the filter names.
		found, err = fixture.adapter.Search(ctx, sibling, testProfile, "quasar", 10, []string{"open"})
		if err != nil || len(found) != 0 {
			t.Fatalf("the sibling found %v, %v", documentIDs(found), err)
		}

		// An empty or oversized filter is refused, never read as no filter.
		if _, err := fixture.adapter.Search(ctx, scope, testProfile, "quasar", 10, nil); !errors.Is(err, domain.ErrInvalidSearch) {
			t.Fatalf("empty filter = %v", err)
		}
		oversized := make([]string, domain.MaxSearchDocuments+1)
		for i := range oversized {
			oversized[i] = fmt.Sprintf("doc-%d", i)
		}
		if _, err := fixture.adapter.Search(ctx, scope, testProfile, "quasar", 10, oversized); !errors.Is(err, domain.ErrTooManyDocuments) {
			t.Fatalf("oversized filter = %v", err)
		}
		// The bound itself can be sent.
		full := oversized[:domain.MaxSearchDocuments-1]
		found, err = fixture.adapter.Search(ctx, scope, testProfile, "quasar", 10, append(full, "open"))
		if err != nil || !slices.Equal(documentIDs(found), []string{"open"}) {
			t.Fatalf("a full filter = %v, %v", documentIDs(found), err)
		}
	})
}

// A document indexed before the entry key matches no filter, until it is
// indexed again.
func TestADocumentWithoutTheEntryKeyIsUnreachable(t *testing.T) {
	eachCluster(t, func(t *testing.T, fixture *indexFixture) {
		ctx := context.Background()
		tenantID := fixture.newTenant(t)
		scope := mustScope(t, tenantID, fixture.newOrganization(t, tenantID))
		document := domain.Document{ID: "legacy", Passages: []domain.Passage{{ID: "p1", Text: "The obsidian archive."}}}
		if err := fixture.adapter.Replace(ctx, scope, testProfile, vectored(document)); err != nil {
			t.Fatal(err)
		}
		schema, err := SchemaName(scope.TenantID(), testProfile)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fixture.owner.Exec(ctx, fmt.Sprintf(`DELETE FROM %s.amoxtli_document_metadata WHERE source = $1`, schema), source(scope.OrganizationID(), "legacy").String()); err != nil {
			t.Fatal(err)
		}
		if found, err := fixture.adapter.Search(ctx, scope, testProfile, "obsidian", 10, []string{"legacy"}); err != nil || len(found) != 0 {
			t.Fatalf("a document without the key = %v, %v", documentIDs(found), err)
		}
		if err := fixture.adapter.Replace(ctx, scope, testProfile, vectored(document)); err != nil {
			t.Fatal(err)
		}
		if found, err := fixture.adapter.Search(ctx, scope, testProfile, "obsidian", 10, []string{"legacy"}); err != nil || !slices.Equal(documentIDs(found), []string{"legacy"}) {
			t.Fatalf("the document indexed again = %v, %v", documentIDs(found), err)
		}
	})
}

// indexed lists the documents of an organization in the schema of a profile,
// read from the chunks through the application pool, for the searches of the
// tests that are not about the filter: a search names the documents it may
// read, and these tests read all of them. An organization with none names a
// document that does not exist, since a filter is never empty.
func indexed(t *testing.T, adapter *Adapter, scope domain.Scope, profile domain.Profile) []string {
	t.Helper()
	schema, err := SchemaName(scope.TenantID(), profile)
	if err != nil {
		t.Fatal(err)
	}
	prefix := "rag://" + scope.OrganizationID() + "/"
	rows, err := adapter.app.Query(context.Background(), fmt.Sprintf(`SELECT DISTINCT substr(source, length($1) + 1) FROM %s.amoxtli_chunks WHERE starts_with(source, $1)`, schema), prefix)
	if err != nil {
		return []string{"absent"}
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(ids) == 0 {
		return []string{"absent"}
	}
	return ids
}
