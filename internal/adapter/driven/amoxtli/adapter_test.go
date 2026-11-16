package amoxtli

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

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

var testKey = indexKey{testTenant, 1}

func TestSchemaName(t *testing.T) {
	name, err := SchemaName(testTenant, testProfile)
	if err != nil {
		t.Fatal(err)
	}
	if want := "idx_0b9f6d1e5a524d0a9d3e6f1f0a3c2b10_p1"; name != want {
		t.Fatalf("schema = %s, want %s", name, want)
	}
	largest := testProfile
	largest.Storage = domain.MaxStorageNumber
	if name, err := SchemaName(testTenant, largest); err != nil || len(name) > 63 {
		t.Fatalf("schema of the largest storage number = %q (%d bytes), %v", name, len(name), err)
	}
	for _, storage := range []int{0, -1, domain.MaxStorageNumber + 1} {
		profile := testProfile
		profile.Storage = storage
		if _, err := SchemaName(testTenant, profile); !errors.Is(err, domain.ErrInvalidProfile) {
			t.Fatalf("storage %d: error = %v, want ErrInvalidProfile", storage, err)
		}
	}
	for _, invalid := range []string{"", strings.ToUpper(testTenant), testTenant + "; DROP SCHEMA public", "public"} {
		if _, err := SchemaName(invalid, testProfile); !errors.Is(err, domain.ErrInvalidScope) {
			t.Fatalf("SchemaName(%q, testProfile) error = %v, want ErrInvalidScope", invalid, err)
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

	// Each publish ends an open in flight.
	begin := func() chan struct{} {
		opening := make(chan struct{})
		adapter.opening[testKey] = opening
		return opening
	}

	// Retiring another tenant leaves this one alone.
	unrelated := newIndex()
	before := adapter.retirements[testTenant]
	adapter.RetireTenant(otherOrganization)
	if published, err := adapter.publish(testKey, begin(), unrelated, before); err != nil || published != unrelated {
		t.Fatalf("publish across the retirement of another tenant = %v, %v", published, err)
	}
	adapter.RetireTenant(testTenant)
	if !closed(unrelated) {
		t.Fatal("a retired index must be closed")
	}

	stale := newIndex()
	before = adapter.retirements[testTenant]
	adapter.RetireTenant(testTenant)
	published, err := adapter.publish(testKey, begin(), stale, before)
	if err != nil || published != nil {
		t.Fatalf("publish across a retirement = %v, %v, want nothing published", published, err)
	}
	if len(adapter.tenants) != 0 || !closed(stale) {
		t.Fatal("an index opened across a retirement must be closed, not kept")
	}

	fresh := newIndex()
	published, err = adapter.publish(testKey, begin(), fresh, adapter.retirements[testTenant])
	if err != nil || published != fresh {
		t.Fatalf("publish = %v, %v, want the opened index", published, err)
	}
	if len(adapter.opening) != 0 {
		t.Fatal("a publish must end the open in flight")
	}
}

// The first users of a tenant share one open: each pool it opened would hold
// connections of its own.
func TestFirstUsersWaitForTheOpenInFlight(t *testing.T) {
	adapter := unreachableAdapter(t)
	ctx := context.Background()
	type outcome struct {
		tenant *tenantIndex
		err    error
	}
	wait := func(ctx context.Context) chan outcome {
		done := make(chan outcome, 1)
		go func() {
			tenant, err := adapter.tenant(ctx, testKey, testProfile)
			done <- outcome{tenant, err}
		}()
		return done
	}
	stillWaiting := func(done chan outcome) {
		t.Helper()
		select {
		case got := <-done:
			t.Fatalf("a first user did not wait for the open in flight: %v, %v", got.tenant, got.err)
		case <-time.After(50 * time.Millisecond):
		}
	}
	begin := func() chan struct{} {
		opening := make(chan struct{})
		adapter.mu.Lock()
		adapter.opening[testKey] = opening
		adapter.mu.Unlock()
		return opening
	}

	opening := begin()
	canceled, cancel := context.WithCancel(ctx)
	impatient, patient := wait(canceled), wait(ctx)
	stillWaiting(impatient)
	stillWaiting(patient)
	cancel()
	if got := <-impatient; !errors.Is(got.err, context.Canceled) {
		t.Fatalf("a canceled first user = %v, want its context error", got.err)
	}
	stillWaiting(patient)

	pool, err := pgxpool.NewWithConfig(ctx, adapter.base.Copy())
	if err != nil {
		t.Fatal(err)
	}
	opened := &tenantIndex{pool: pool}
	if _, err := adapter.publish(testKey, opening, opened, adapter.retirements[testTenant]); err != nil {
		t.Fatal(err)
	}
	if got := <-patient; got.err != nil || got.tenant != opened {
		t.Fatalf("a first user after the open = %v, %v, want the published index", got.tenant, got.err)
	}

	// A failed open is not shared: the next first user opens for itself,
	// here against a server that refuses connections.
	adapter.RetireTenant(testTenant)
	opening = begin()
	retrying := wait(ctx)
	stillWaiting(retrying)
	adapter.mu.Lock()
	adapter.endOpening(testKey, opening)
	adapter.mu.Unlock()
	if got := <-retrying; got.err == nil || errors.Is(got.err, context.Canceled) {
		t.Fatalf("a first user after a failed open = %v, want its own open error", got.err)
	}
	if len(adapter.opening) != 0 {
		t.Fatal("a failed open must not stay in flight")
	}
}

func TestTenantPoolIsSmallWhateverTheApplicationPool(t *testing.T) {
	base, err := pgxpool.ParseConfig("postgres://rag_app:rag_app@127.0.0.1:1/rag?sslmode=disable&pool_max_conns=40&pool_min_conns=5&pool_min_idle_conns=3")
	if err != nil {
		t.Fatal(err)
	}
	config := tenantPoolConfig(base, "idx_0b9f6d1e5a524d0a9d3e6f1f0a3c2b10")
	if config.MaxConns != tenantPoolMaxConns || config.MinConns != 0 || config.MinIdleConns != 0 || config.MaxConnIdleTime != tenantPoolIdleTime {
		t.Fatalf("tenant pool: max=%d min=%d min idle=%d idle time=%s", config.MaxConns, config.MinConns, config.MinIdleConns, config.MaxConnIdleTime)
	}
	// The vector ranking scans the HNSW index on until enough readable rows
	// pass its filter.
	if config.ConnConfig.RuntimeParams["hnsw.iterative_scan"] != "strict_order" {
		t.Fatalf("tenant pool runtime parameters = %v", config.ConnConfig.RuntimeParams)
	}
	if got, want := config.ConnConfig.RuntimeParams["search_path"], "idx_0b9f6d1e5a524d0a9d3e6f1f0a3c2b10,public"; got != want {
		t.Fatalf("search_path = %q, want %q", got, want)
	}
	if base.MaxConns != 40 || base.MinConns != 5 || base.MinIdleConns != 3 || base.ConnConfig.RuntimeParams["search_path"] != "" {
		t.Fatal("the application pool configuration must stay untouched")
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

	if err := adapter.Replace(ctx, domain.Scope{}, testProfile, vectored(document)); !errors.Is(err, domain.ErrInvalidScope) {
		t.Fatalf("replace without scope: %v", err)
	}
	if err := adapter.Delete(ctx, domain.Scope{}, testProfile, "doc-1"); !errors.Is(err, domain.ErrInvalidScope) {
		t.Fatalf("delete without scope: %v", err)
	}
	if _, err := adapter.Search(ctx, domain.Scope{}, testProfile, "aurora", 10, []string{"doc"}); !errors.Is(err, domain.ErrInvalidScope) {
		t.Fatalf("search without scope: %v", err)
	}
	invalid := domain.Document{ID: "doc-1", Passages: []domain.Passage{{ID: "p1", Text: secret}, {ID: "p1", Text: secret}}}
	if err := adapter.Replace(ctx, scope, testProfile, vectored(invalid)); !errors.Is(err, domain.ErrInvalidDocument) || strings.Contains(err.Error(), secret) {
		t.Fatalf("replace an invalid document: %v", err)
	}
	if err := adapter.Delete(ctx, scope, testProfile, "a/b"); !errors.Is(err, domain.ErrInvalidDocument) {
		t.Fatalf("delete an invalid identifier: %v", err)
	}
	if _, err := adapter.Search(ctx, scope, testProfile, " ", 10, []string{"doc"}); !errors.Is(err, domain.ErrInvalidSearch) {
		t.Fatalf("search a blank query: %v", err)
	}
	if _, err := adapter.Search(ctx, scope, testProfile, "aurora", 0, []string{"doc"}); !errors.Is(err, domain.ErrInvalidSearch) {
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
	if _, err := adapter.Search(context.Background(), scope, testProfile, "aurora", 10, []string{"doc"}); !errors.Is(err, errClosed) {
		t.Fatalf("search on a closed adapter: %v", err)
	}
}
