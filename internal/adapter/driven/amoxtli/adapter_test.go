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

	got := results(testOrganization, found)
	if len(got) != 1 {
		t.Fatalf("results = %+v, want only the document of the organization", got)
	}
	if got[0].DocumentID != "doc-1" || got[0].Score != 0.5 || strings.Join(got[0].PassageIDs, ",") != "p1,p2" {
		t.Fatalf("result = %+v", got[0])
	}
}

// unreachableAdapter points at a port nothing listens on. pgx pools dial
// lazily, so the adapter exists without a database: an operation that dialed
// would fail with a connection error instead of the errors asserted here.
func unreachableAdapter(t *testing.T) *Adapter {
	t.Helper()
	base, err := pgxpool.ParseConfig("postgres://rag_app:rag_app@127.0.0.1:1/rag?sslmode=disable&connect_timeout=1")
	if err != nil {
		t.Fatal(err)
	}
	app, err := pgxpool.NewWithConfig(context.Background(), base.Copy())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Close)
	adapter, err := New(base, app)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(adapter.Close)
	return adapter
}

func TestNewRequiresBothPools(t *testing.T) {
	base, err := pgxpool.ParseConfig("postgres://rag_app:rag_app@127.0.0.1:1/rag?sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := New(base, nil); err == nil {
		t.Fatal("a nil application pool must be refused")
	}
	if _, err := New(nil, nil); err == nil {
		t.Fatal("a nil pool configuration must be refused")
	}
}

// A purge retires a tenant and drops its schema. An index that was still
// opening at that moment must not become the index of the tenant.
func TestRetirementInvalidatesAnIndexStillOpening(t *testing.T) {
	adapter := unreachableAdapter(t)
	ctx := context.Background()
	newIndex := func() *tenantIndex {
		pool, err := pgxpool.NewWithConfig(ctx, adapter.base.Copy())
		if err != nil {
			t.Fatal(err)
		}
		return &tenantIndex{pool: pool}
	}
	closed := func(tenant *tenantIndex) bool {
		_, err := tenant.pool.Acquire(ctx)
		return err != nil && strings.Contains(err.Error(), "closed pool")
	}

	// Retiring another tenant leaves this one alone.
	unrelated := newIndex()
	before := adapter.retirements[testTenant]
	adapter.RetireTenant(otherOrganization)
	if published, err := adapter.publish(testTenant, unrelated, before); err != nil || published != unrelated {
		t.Fatalf("publish across the retirement of another tenant = %v, %v", published, err)
	}
	adapter.RetireTenant(testTenant)
	if !closed(unrelated) {
		t.Fatal("a retired index must be closed")
	}

	stale := newIndex()
	before = adapter.retirements[testTenant]
	adapter.RetireTenant(testTenant)
	published, err := adapter.publish(testTenant, stale, before)
	if err != nil || published != nil {
		t.Fatalf("publish across a retirement = %v, %v, want nothing published", published, err)
	}
	if len(adapter.tenants) != 0 || !closed(stale) {
		t.Fatal("an index opened across a retirement must be closed, not kept")
	}

	fresh := newIndex()
	published, err = adapter.publish(testTenant, fresh, adapter.retirements[testTenant])
	if err != nil || published != fresh {
		t.Fatalf("publish = %v, %v, want the opened index", published, err)
	}
	duplicate := newIndex()
	published, err = adapter.publish(testTenant, duplicate, adapter.retirements[testTenant])
	if err != nil || published != fresh || !closed(duplicate) {
		t.Fatalf("a second open must yield to the published index: %v, %v", published, err)
	}
}

func TestInvalidInputIsRefusedBeforeAnyConnection(t *testing.T) {
	adapter := unreachableAdapter(t)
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
	adapter := unreachableAdapter(t)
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
