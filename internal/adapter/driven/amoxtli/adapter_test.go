package amoxtli

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"testing"

	"github.com/bornholm/amoxtli/index"
	"github.com/bornholm/amoxtli/model"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/beewii/rag/internal/core/indexing/domain"
)

const (
	testTenant        = "0b9f6d1e-5a52-4d0a-9d3e-6f1f0a3c2b10"
	testOrganization  = "7c1d2e3f-4a5b-4c6d-8e7f-901a2b3c4d5e"
	otherOrganization = "11111111-2222-4333-8444-555555555555"
)

func TestSchemaName(t *testing.T) {
	name, err := SchemaName(testTenant)
	if err != nil {
		t.Fatal(err)
	}
	if want := "idx_0b9f6d1e5a524d0a9d3e6f1f0a3c2b10"; name != want {
		t.Fatalf("schema = %s, want %s", name, want)
	}
	for _, invalid := range []string{"", strings.ToUpper(testTenant), testTenant + "; DROP SCHEMA public", "public"} {
		if _, err := SchemaName(invalid); !errors.Is(err, domain.ErrInvalidScope) {
			t.Fatalf("SchemaName(%q) error = %v, want ErrInvalidScope", invalid, err)
		}
	}
}

func TestDocumentCarriesTheOrganization(t *testing.T) {
	scope, err := domain.NewScope(testTenant, testOrganization)
	if err != nil {
		t.Fatal(err)
	}
	doc := newDocument(scope, domain.Document{ID: "report-2026.v1", Passages: []domain.Passage{
		{ID: "p1", Text: "first passage"},
		{ID: "p2", Text: "second passage"},
	}})

	if got, want := doc.Source().String(), "rag://"+testOrganization+"/report-2026.v1"; got != want {
		t.Fatalf("source = %s, want %s", got, want)
	}
	collections := doc.Collections()
	if len(collections) != 1 || string(collections[0].ID()) != testOrganization {
		t.Fatalf("collections = %v, want only the organization", collections)
	}
	sections := doc.Sections()
	if len(sections) != 2 {
		t.Fatalf("sections = %d, want one per passage", len(sections))
	}
	for position, want := range []string{"first passage", "second passage"} {
		content, err := sections[position].Content()
		if err != nil {
			t.Fatal(err)
		}
		if string(content) != want {
			t.Fatalf("section %d content = %q, want %q", position, content, want)
		}
		if sections[position].Document() != model.Document(doc) {
			t.Fatalf("section %d does not point at its document", position)
		}
	}
	if id, ok := documentID(testOrganization, doc.Source()); !ok || id != "report-2026.v1" {
		t.Fatalf("documentID = %q, %t", id, ok)
	}
	if _, err := doc.Chunk(5, 2); err == nil {
		t.Fatal("an inverted chunk range must be an error")
	}
}

func TestResultsDropAnotherOrganization(t *testing.T) {
	parse := func(raw string) *url.URL {
		parsed, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		return parsed
	}
	found := []*index.SearchResult{
		{Source: parse("rag://" + testOrganization + "/doc-1"), Sections: []model.SectionID{"p1", "p1", "p2"}, Score: 0.5},
		{Source: parse("rag://" + otherOrganization + "/doc-1"), Sections: []model.SectionID{"p1"}, Score: 0.9},
		{Source: parse("https://" + testOrganization + "/doc-2"), Sections: []model.SectionID{"p1"}, Score: 0.4},
		{Source: parse("rag://" + testOrganization + "/"), Sections: []model.SectionID{"p1"}, Score: 0.3},
		{Source: nil, Sections: []model.SectionID{"p1"}, Score: 0.2},
	}

	got := results(testOrganization, found, 10)
	if len(got) != 1 {
		t.Fatalf("results = %+v, want only the document of the organization", got)
	}
	if got[0].DocumentID != "doc-1" || got[0].Score != 0.5 || strings.Join(got[0].PassageIDs, ",") != "p1,p2" {
		t.Fatalf("result = %+v", got[0])
	}

	twice := []*index.SearchResult{found[0], {Source: parse("rag://" + testOrganization + "/doc-2"), Sections: []model.SectionID{"p1"}, Score: 0.1}}
	if got := results(testOrganization, twice, 1); len(got) != 1 || got[0].DocumentID != "doc-1" {
		t.Fatalf("results within a limit of 1 = %+v, want the best document only", got)
	}
}

// The base configuration points at a port nothing listens on: an operation
// that dialed would fail with a connection error instead of the validation
// error asserted here.
func TestInvalidInputIsRefusedBeforeAnyConnection(t *testing.T) {
	base, err := pgxpool.ParseConfig("postgres://rag_app:rag_app@127.0.0.1:1/rag?sslmode=disable&connect_timeout=1")
	if err != nil {
		t.Fatal(err)
	}
	adapter := New(base, nil)
	t.Cleanup(adapter.Close)
	ctx := context.Background()
	scope, err := domain.NewScope(testTenant, testOrganization)
	if err != nil {
		t.Fatal(err)
	}
	const secret = "confidential passage text"
	document := domain.Document{ID: "doc-1", Passages: []domain.Passage{{ID: "p1", Text: secret}}}

	if err := adapter.Replace(ctx, domain.Scope{}, document); !errors.Is(err, domain.ErrInvalidScope) {
		t.Fatalf("replace without scope: %v", err)
	}
	if err := adapter.Delete(ctx, domain.Scope{}, "doc-1"); !errors.Is(err, domain.ErrInvalidScope) {
		t.Fatalf("delete without scope: %v", err)
	}
	if _, err := adapter.Search(ctx, domain.Scope{}, "aurora", 10); !errors.Is(err, domain.ErrInvalidScope) {
		t.Fatalf("search without scope: %v", err)
	}
	invalid := domain.Document{ID: "doc-1", Passages: []domain.Passage{{ID: "p1", Text: secret}, {ID: "p1", Text: secret}}}
	if err := adapter.Replace(ctx, scope, invalid); !errors.Is(err, domain.ErrInvalidDocument) || strings.Contains(err.Error(), secret) {
		t.Fatalf("replace an invalid document: %v", err)
	}
	if err := adapter.Delete(ctx, scope, "a/b"); !errors.Is(err, domain.ErrInvalidDocument) {
		t.Fatalf("delete an invalid identifier: %v", err)
	}
	if _, err := adapter.Search(ctx, scope, " ", 10); !errors.Is(err, domain.ErrInvalidSearch) {
		t.Fatalf("search a blank query: %v", err)
	}
	if _, err := adapter.Search(ctx, scope, "aurora", 0); !errors.Is(err, domain.ErrInvalidSearch) {
		t.Fatalf("search without limit: %v", err)
	}
}

func TestClosedAdapterRefusesOperations(t *testing.T) {
	base, err := pgxpool.ParseConfig("postgres://rag_app:rag_app@127.0.0.1:1/rag?sslmode=disable&connect_timeout=1")
	if err != nil {
		t.Fatal(err)
	}
	adapter := New(base, nil)
	adapter.RetireTenant(testTenant)
	adapter.Close()
	scope, err := domain.NewScope(testTenant, testOrganization)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := adapter.Search(context.Background(), scope, "aurora", 10); !errors.Is(err, errClosed) {
		t.Fatalf("search on a closed adapter: %v", err)
	}
}
