package amoxtli

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/bornholm/amoxtli/index"
	"github.com/bornholm/amoxtli/index/postgres"
	"github.com/bornholm/amoxtli/model"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/beewii/rag/internal/core/indexing/domain"
	"github.com/beewii/rag/internal/core/indexing/port/driven"
)

var errClosed = errors.New("index adapter is closed")

// Adapter serves the indexing port from one amoxtli index per tenant.
type Adapter struct {
	base *pgxpool.Config

	mu      sync.Mutex
	closed  bool
	tenants map[string]*tenantIndex
}

type tenantIndex struct {
	pool  *pgxpool.Pool
	index *postgres.Index
	// amoxtli creates its tables on the first call and remembers a failure
	// for the life of the index value, so an index that never succeeded is
	// discarded instead of reused.
	ready atomic.Bool
}

var _ driven.Index = (*Adapter)(nil)

// New builds an adapter whose tenant pools copy base, which must connect as
// the application role. The adapter never dials before a valid scope asks.
func New(base *pgxpool.Config) *Adapter {
	return &Adapter{base: base, tenants: make(map[string]*tenantIndex)}
}

// SchemaName is the index schema of a tenant: idx_ followed by the 32
// hexadecimal digits of its UUID. The provisioning migration and the purge
// hook apply the same rule.
func SchemaName(tenantID string) (string, error) {
	if _, err := domain.NewScope(tenantID, tenantID); err != nil {
		return "", fmt.Errorf("%w: tenant is not a canonical UUID", domain.ErrInvalidScope)
	}
	return "idx_" + strings.ReplaceAll(tenantID, "-", ""), nil
}

func (a *Adapter) Replace(ctx context.Context, scope domain.Scope, item domain.Document) error {
	if err := scope.Validate(); err != nil {
		return err
	}
	if err := item.Validate(); err != nil {
		return err
	}
	return a.run(ctx, scope, "replace document", func(tenant *postgres.Index) error {
		return tenant.Index(ctx, newDocument(scope, item))
	})
}

func (a *Adapter) Delete(ctx context.Context, scope domain.Scope, id string) error {
	if err := scope.Validate(); err != nil {
		return err
	}
	if err := domain.ValidateDocumentID(id); err != nil {
		return err
	}
	return a.run(ctx, scope, "delete document", func(tenant *postgres.Index) error {
		return tenant.DeleteBySource(ctx, source(scope.OrganizationID(), id))
	})
}

func (a *Adapter) Search(ctx context.Context, scope domain.Scope, query string, limit int) ([]domain.SearchResult, error) {
	if err := scope.Validate(); err != nil {
		return nil, err
	}
	if err := domain.ValidateSearch(query, limit); err != nil {
		return nil, err
	}
	var found []*index.SearchResult
	err := a.run(ctx, scope, "search", func(tenant *postgres.Index) error {
		var err error
		found, err = tenant.Search(ctx, query, index.SearchOptions{
			MaxResults:  limit,
			Collections: []model.CollectionID{model.CollectionID(scope.OrganizationID())},
		})
		return err
	})
	if err != nil {
		return nil, err
	}
	return results(scope.OrganizationID(), found), nil
}

// results maps amoxtli results to the core type. The collection filter
// already limits them to the organization; a source of another organization
// is still dropped here.
func results(organizationID string, found []*index.SearchResult) []domain.SearchResult {
	mapped := make([]domain.SearchResult, 0, len(found))
	for _, item := range found {
		id, ok := documentID(organizationID, item.Source)
		if !ok {
			continue
		}
		result := domain.SearchResult{DocumentID: id, Score: item.Score}
		seen := make(map[model.SectionID]struct{}, len(item.Sections))
		for _, passage := range item.Sections {
			if _, duplicate := seen[passage]; duplicate {
				continue
			}
			seen[passage] = struct{}{}
			result.PassageIDs = append(result.PassageIDs, string(passage))
		}
		mapped = append(mapped, result)
	}
	return mapped
}

func (a *Adapter) run(ctx context.Context, scope domain.Scope, action string, operation func(*postgres.Index) error) error {
	tenant, err := a.tenant(ctx, scope.TenantID())
	if err != nil {
		return err
	}
	if err := operation(tenant.index); err != nil {
		if !tenant.ready.Load() {
			a.discard(scope.TenantID(), tenant)
		}
		return fmt.Errorf("%s in the index: %w", action, err)
	}
	tenant.ready.Store(true)
	return nil
}

func (a *Adapter) tenant(ctx context.Context, tenantID string) (*tenantIndex, error) {
	schema, err := SchemaName(tenantID)
	if err != nil {
		return nil, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed {
		return nil, errClosed
	}
	if tenant, ok := a.tenants[tenantID]; ok {
		return tenant, nil
	}

	config := a.base.Copy()
	// A connection of this pool resolves amoxtli's unqualified names in the
	// tenant schema for its whole life.
	config.ConnConfig.RuntimeParams["search_path"] = schema + ",public"
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return nil, fmt.Errorf("open tenant index pool: %w", err)
	}
	// PostgreSQL skips a missing schema in search_path, which would send
	// amoxtli to public. Refuse the tenant instead.
	var exists bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_namespace WHERE nspname = $1)`, schema).Scan(&exists); err != nil {
		pool.Close()
		return nil, fmt.Errorf("check tenant index schema: %w", err)
	}
	if !exists {
		pool.Close()
		return nil, fmt.Errorf("%w: tenant has no index schema", domain.ErrStorageUnavailable)
	}
	tenant := &tenantIndex{pool: pool, index: postgres.NewIndex(pool, nil)}
	a.tenants[tenantID] = tenant
	return tenant, nil
}

func (a *Adapter) discard(tenantID string, tenant *tenantIndex) {
	a.mu.Lock()
	current := a.tenants[tenantID] == tenant
	if current {
		delete(a.tenants, tenantID)
	}
	a.mu.Unlock()
	if current {
		tenant.pool.Close()
	}
}

// RetireTenant closes the pool and the index of a tenant, after its
// operations in flight have returned. The next operation for that tenant
// starts from a fresh pool and index. Retiring an unknown tenant does nothing.
func (a *Adapter) RetireTenant(tenantID string) {
	a.mu.Lock()
	tenant, ok := a.tenants[tenantID]
	delete(a.tenants, tenantID)
	a.mu.Unlock()
	if ok {
		tenant.pool.Close()
	}
}

// Close retires every tenant and refuses further operations.
func (a *Adapter) Close() {
	a.mu.Lock()
	tenants := a.tenants
	a.tenants = make(map[string]*tenantIndex)
	a.closed = true
	a.mu.Unlock()
	for _, tenant := range tenants {
		tenant.pool.Close()
	}
}
