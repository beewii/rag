package amoxtli

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bornholm/amoxtli/index"
	"github.com/bornholm/amoxtli/index/postgres"
	"github.com/bornholm/amoxtli/model"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/beewii/rag/internal/adapter/driven/persistence"
	"github.com/beewii/rag/internal/core/indexing/domain"
	"github.com/beewii/rag/internal/core/indexing/port/driven"
	tenancy "github.com/beewii/rag/internal/core/tenancy/domain"
)

var errClosed = errors.New("index adapter is closed")

// A tenant pool is small and independent of the application pool size. It
// drops to no connection once its tenant has been idle for tenantPoolIdleTime,
// so only tenants in use count against the PostgreSQL connection limit.
const (
	tenantPoolMaxConns = 2
	tenantPoolIdleTime = time.Minute
)

// Adapter serves the indexing port from one amoxtli index per tenant and
// profile.
type Adapter struct {
	base *pgxpool.Config
	app  *pgxpool.Pool

	mu      sync.Mutex
	closed  bool
	tenants map[indexKey]*tenantIndex
	// opening holds, per index, a channel closed when the open in flight
	// ends. Other first users wait for it instead of opening a pool each.
	opening map[indexKey]chan struct{}
	// retirements counts the retirements of each tenant. An index opened
	// across a retirement of its tenant is closed instead of published.
	retirements map[string]uint64
}

// indexKey names the index schema of one tenant under one profile.
type indexKey struct {
	tenant  string
	storage int
}

type tenantIndex struct {
	pool *pgxpool.Pool
	// write embeds through the vectors bound to each write; search has no
	// model client, so a keyword search embeds no query; hybrid serves the
	// vector bound to its query, so a hybrid search calls no model either.
	write  *postgres.Index
	search *postgres.Index
	hybrid *postgres.Index
	// use is held shared by every operation and exclusively to retire, so a
	// pool is closed only once nothing uses it.
	use     sync.RWMutex
	retired bool
	// writes bounds the writes in flight to the size of the pool. A write
	// holds a transaction of the application pool: without the bound, the
	// writes waiting for a tenant connection would each hold one too.
	writes chan struct{}
}

var _ driven.Index = (*Adapter)(nil)

// New builds an adapter whose tenant pools copy base, which must connect as
// the application role. Writes hold a transaction of app, the application
// pool, for their duration. The adapter never dials before a valid scope asks.
func New(base *pgxpool.Config, app *pgxpool.Pool) (*Adapter, error) {
	if base == nil || app == nil {
		return nil, errors.New("index adapter needs a pool configuration and the application pool")
	}
	return &Adapter{
		base:        base,
		app:         app,
		tenants:     make(map[indexKey]*tenantIndex),
		opening:     make(map[indexKey]chan struct{}),
		retirements: make(map[string]uint64),
	}, nil
}

// SchemaName is the index schema of a tenant under a profile: idx_, the 32
// hexadecimal digits of the tenant UUID, _p and the storage number of the
// profile. The provisioning migration and the purge hook apply the same rule.
func SchemaName(tenantID string, profile domain.Profile) (string, error) {
	if err := domain.ValidateTenantID(tenantID); err != nil {
		return "", err
	}
	if profile.Storage < 1 || profile.Storage > domain.MaxStorageNumber {
		return "", fmt.Errorf("%w: the storage number is out of range", domain.ErrInvalidProfile)
	}
	return "idx_" + strings.ReplaceAll(tenantID, "-", "") + "_p" + strconv.Itoa(profile.Storage), nil
}

func (a *Adapter) Replace(ctx context.Context, scope domain.Scope, profile domain.Profile, item domain.Document) error {
	if err := validate(scope, profile); err != nil {
		return err
	}
	// Every passage is checked before the write deletes the earlier ones.
	if err := item.ValidateFor(profile); err != nil {
		return err
	}
	return a.write(ctx, scope, profile, item.ID, nil, "replace document", func(tenant *postgres.Index) error {
		return tenant.Index(withVectors(ctx, item), newDocument(scope, item))
	})
}

func (a *Adapter) Apply(ctx context.Context, scope domain.Scope, profile domain.Profile, fence domain.Fence, item domain.Document) error {
	if err := validate(scope, profile); err != nil {
		return err
	}
	if err := fence.Validate(); err != nil {
		return err
	}
	if len(item.Passages) == 0 {
		if err := domain.ValidateDocumentID(item.ID); err != nil {
			return err
		}
		return a.write(ctx, scope, profile, item.ID, &fence, "clear document", func(tenant *postgres.Index) error {
			return tenant.DeleteBySource(ctx, source(scope.OrganizationID(), item.ID))
		})
	}
	if err := item.ValidateFor(profile); err != nil {
		return err
	}
	return a.write(ctx, scope, profile, item.ID, &fence, "apply document", func(tenant *postgres.Index) error {
		return tenant.Index(withVectors(ctx, item), newDocument(scope, item))
	})
}

func (a *Adapter) Delete(ctx context.Context, scope domain.Scope, profile domain.Profile, id string) error {
	if err := validate(scope, profile); err != nil {
		return err
	}
	if err := domain.ValidateDocumentID(id); err != nil {
		return err
	}
	return a.write(ctx, scope, profile, id, nil, "delete document", func(tenant *postgres.Index) error {
		return tenant.DeleteBySource(ctx, source(scope.OrganizationID(), id))
	})
}

// The PostgreSQL index applies a metadata filter inside its query, before
// ranking and the limit.
var _ index.FilterableIndex = (*postgres.Index)(nil)

// Search keeps the organization collection, the organization boundary, and
// adds the filter on the entry key: amoxtli reads an empty filter as none, so
// it is refused before.
func (a *Adapter) Search(ctx context.Context, scope domain.Scope, profile domain.Profile, query string, limit int, documentIDs []string) ([]domain.SearchResult, error) {
	if err := validate(scope, profile); err != nil {
		return nil, err
	}
	if err := domain.ValidateSearch(query, limit); err != nil {
		return nil, err
	}
	if err := domain.ValidateSearchDocuments(documentIDs); err != nil {
		return nil, err
	}
	values := make([]any, len(documentIDs))
	for i, id := range documentIDs {
		values[i] = id
	}
	key := indexKey{scope.TenantID(), profile.Storage}
	tenant, err := a.acquire(ctx, key, profile)
	if err != nil {
		return nil, err
	}
	found, err := tenant.search.SearchFiltered(ctx, query, index.Filter{index.In(entryKey, values...)}, index.SearchOptions{
		MaxResults:  limit,
		Collections: []model.CollectionID{model.CollectionID(scope.OrganizationID())},
	})
	tenant.use.RUnlock()
	if err != nil {
		return nil, a.failed(key, tenant, "search", err)
	}
	return results(scope.OrganizationID(), found), nil
}

func validate(scope domain.Scope, profile domain.Profile) error {
	if err := scope.Validate(); err != nil {
		return err
	}
	return profile.Validate()
}

// results maps amoxtli results, already ordered by score, to the core type.
// The collection filter already restricts them to the organization; a source
// of another organization is still dropped here.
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

// write runs one amoxtli write inside the lifecycle write barrier, while
// holding a lock on the document. amoxtli replaces a document by deleting
// then inserting its rows without locking it, so two concurrent writes of one
// document would otherwise both insert.
func (a *Adapter) write(ctx context.Context, scope domain.Scope, profile domain.Profile, id string, fence *domain.Fence, action string, operation func(*postgres.Index) error) error {
	schema, err := SchemaName(scope.TenantID(), profile)
	if err != nil {
		return err
	}
	key := indexKey{scope.TenantID(), profile.Storage}
	tenant, err := a.acquire(ctx, key, profile)
	if errors.Is(err, domain.ErrStorageUnavailable) {
		// A purged tenant has no schema left. Report it as its owner being
		// deleted, as a replica that still holds its pool does. A check that
		// fails says nothing of the storage, so its own error is returned.
		if ownerErr := a.withTransaction(ctx, func(tx pgx.Tx) error { return requireLiveOwner(ctx, tx, scope) }); ownerErr != nil {
			return ownerErr
		}
	}
	if err != nil {
		return err
	}
	select {
	case tenant.writes <- struct{}{}:
	case <-ctx.Done():
		tenant.use.RUnlock()
		return ctx.Err()
	}
	err = a.withTransaction(ctx, func(tx pgx.Tx) error {
		if err := requireLiveOwner(ctx, tx, scope); err != nil {
			return err
		}
		if fence != nil {
			if err := holdTask(ctx, tx, scope, profile, id, *fence); err != nil {
				return err
			}
		}
		if err := lock(ctx, tx, documentLockKey(schema, scope.OrganizationID(), id)); err != nil {
			return err
		}
		if err := operation(tenant.write); err != nil {
			return a.failed(key, nil, action, err)
		}
		return nil
	})
	<-tenant.writes
	tenant.use.RUnlock()
	if errors.Is(err, domain.ErrStorageUnavailable) {
		a.discard(key, tenant)
	}
	return err
}

func documentLockKey(schema, organizationID, id string) string {
	return schema + " " + source(organizationID, id).String()
}

// requireLiveOwner makes the transaction part of the lifecycle write barrier.
// It takes the shared lifecycle lock, which scheduling a deletion and purging
// take exclusively, then refuses a tenant or an organization that is deleted
// or absent. The index has no foreign key to its owners: without the
// existence check, a purged organization would accept passages again.
func requireLiveOwner(ctx context.Context, tx pgx.Tx, scope domain.Scope) error {
	// The organization rows are visible only under their tenant.
	if _, err := tx.Exec(ctx, `SELECT set_config('app.tenant_id', $1, true)`, scope.TenantID()); err != nil {
		return fmt.Errorf("set index tenant context: %w", err)
	}
	if err := persistence.LockLifecycleWrites(ctx, tx); err != nil {
		return fmt.Errorf("take lifecycle lock: %w", err)
	}
	var exists bool
	err := tx.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM tenants WHERE id = $1)
		   AND EXISTS (SELECT 1 FROM organizations WHERE tenant_id = $1 AND id = $2)`,
		scope.TenantID(), scope.OrganizationID()).Scan(&exists)
	if err != nil {
		return fmt.Errorf("check index owner: %w", err)
	}
	if !exists {
		return fmt.Errorf("%w: tenant or organization does not exist", domain.ErrOwnerDeleted)
	}
	err = persistence.RequireLiveResource(ctx, tx, "organization", scope.TenantID(), scope.OrganizationID())
	if errors.Is(err, tenancy.ErrDeleted) {
		return fmt.Errorf("%w: tenant or organization is pending purge", domain.ErrOwnerDeleted)
	}
	if err != nil {
		return fmt.Errorf("check index owner: %w", err)
	}
	return nil
}

// holdTask locks the indexing task of a fenced write FOR SHARE until the
// write ends, and refuses one that is gone, at another revision, or no
// longer leased by the writer. A removal deletes the task, which waits for
// the lock, before it deletes the passages; a newer revision updates it the
// same way. Lock order: the task row, then the document lock.
func holdTask(ctx context.Context, tx pgx.Tx, scope domain.Scope, profile domain.Profile, documentID string, fence domain.Fence) error {
	var held bool
	err := tx.QueryRow(ctx, `
		SELECT true FROM indexing_tasks
		WHERE id = $1 AND tenant_id = $2 AND organization_id = $3 AND entry_id::text = $4 AND storage_number = $5
		  AND revision = $6 AND lease_token = $7 AND lease_expires_at > clock_timestamp()
		FOR SHARE`, fence.TaskID, scope.TenantID(), scope.OrganizationID(), documentID, profile.Storage, fence.Revision, fence.Token).Scan(&held)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.ErrFenced
	}
	if err != nil {
		return fmt.Errorf("hold indexing task: %w", err)
	}
	return nil
}

// lock takes a transaction-level advisory lock, shared by every process.
func lock(ctx context.Context, tx pgx.Tx, key string) error {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, key); err != nil {
		return fmt.Errorf("take index lock: %w", err)
	}
	return nil
}

// withTransaction runs operation in a transaction of the application pool.
// The locks operation takes outlive a canceled request: the transaction ends
// only after operation returned.
func (a *Adapter) withTransaction(ctx context.Context, operation func(pgx.Tx) error) error {
	tx, err := a.app.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin index transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	return operation(tx)
}

// failed wraps an amoxtli error. A missing table or schema means the tenant
// storage was dropped after its pool was opened: the error becomes
// ErrStorageUnavailable and, when tenant is given, the tenant is discarded.
func (a *Adapter) failed(key indexKey, tenant *tenantIndex, action string, err error) error {
	var postgresError *pgconn.PgError
	if errors.As(err, &postgresError) && (postgresError.Code == "42P01" || postgresError.Code == "3F000") {
		if tenant != nil {
			a.discard(key, tenant)
		}
		return fmt.Errorf("%w: %s in the index: %w", domain.ErrStorageUnavailable, action, err)
	}
	return fmt.Errorf("%s in the index: %w", action, err)
}

// acquire returns the tenant with its use lock held shared. The caller
// releases it with tenant.use.RUnlock.
func (a *Adapter) acquire(ctx context.Context, key indexKey, profile domain.Profile) (*tenantIndex, error) {
	for {
		tenant, err := a.tenant(ctx, key, profile)
		if err != nil {
			return nil, err
		}
		tenant.use.RLock()
		if !tenant.retired {
			return tenant, nil
		}
		tenant.use.RUnlock()
	}
}

// tenant returns the published index of a tenant under a profile, opening
// it first if needed. The adapter lock guards the maps only: opening happens
// outside it, so one slow tenant never stalls the others. An index has one
// open in flight at most, so its first users never hold more than one pool
// between them.
func (a *Adapter) tenant(ctx context.Context, key indexKey, profile domain.Profile) (*tenantIndex, error) {
	schema, err := SchemaName(key.tenant, profile)
	if err != nil {
		return nil, err
	}
	for {
		// A tenant retired again and again restarts the open; the request
		// ends it.
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		a.mu.Lock()
		if a.closed {
			a.mu.Unlock()
			return nil, errClosed
		}
		if tenant, ok := a.tenants[key]; ok {
			a.mu.Unlock()
			return tenant, nil
		}
		if opening, ok := a.opening[key]; ok {
			a.mu.Unlock()
			// The open in flight belongs to another request and may fail
			// with it, so its outcome is not shared: look again once it ends.
			select {
			case <-opening:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			continue
		}
		opening := make(chan struct{})
		a.opening[key] = opening
		retirements := a.retirements[key.tenant]
		a.mu.Unlock()

		opened, err := a.open(ctx, schema, profile)
		if err != nil {
			a.mu.Lock()
			a.endOpening(key, opening)
			a.mu.Unlock()
			return nil, err
		}
		tenant, err := a.publish(key, opening, opened, retirements)
		if err != nil {
			return nil, err
		}
		if tenant != nil {
			return tenant, nil
		}
	}
}

// endOpening wakes the first users waiting for the open in flight of an
// index. The caller holds the adapter lock.
func (a *Adapter) endOpening(key indexKey, opening chan struct{}) {
	delete(a.opening, key)
	close(opening)
}

// publish ends the open in flight of a tenant and makes the opened index the
// index of that tenant. It returns nil when the tenant was retired while the
// index was opening: the index may belong to storage that was dropped since,
// so it is closed and the caller opens again.
func (a *Adapter) publish(key indexKey, opening chan struct{}, opened *tenantIndex, retirements uint64) (*tenantIndex, error) {
	a.mu.Lock()
	a.endOpening(key, opening)
	switch {
	case a.closed:
		a.mu.Unlock()
		opened.pool.Close()
		return nil, errClosed
	case a.retirements[key.tenant] != retirements:
		a.mu.Unlock()
		opened.pool.Close()
		return nil, nil
	}
	a.tenants[key] = opened
	a.mu.Unlock()
	return opened, nil
}

// open builds the pool and the indexes of a tenant under a profile and makes
// amoxtli create its tables, their vector column of the dimension of the
// profile. amoxtli does that on the first call of each index value and
// remembers a failure for the life of the value, so an index is published
// only once the first call of each succeeded. Two first calls on one schema can
// collide on CREATE TABLE IF NOT EXISTS, so they hold a lock on the schema,
// shared by every process.
func (a *Adapter) open(ctx context.Context, schema string, profile domain.Profile) (*tenantIndex, error) {
	pool, err := pgxpool.NewWithConfig(ctx, tenantPoolConfig(a.base, schema))
	if err != nil {
		return nil, fmt.Errorf("open tenant index pool: %w", err)
	}
	// PostgreSQL skips a missing schema in search_path, which would send
	// amoxtli to public. Refuse the tenant instead.
	if err := requireSchema(ctx, pool, schema); err != nil {
		pool.Close()
		return nil, err
	}
	options := []postgres.OptionFunc{
		postgres.WithVectorSize(profile.Model.Dimension),
		postgres.WithEmbeddingsModel(profile.Model.Name),
		postgres.WithMaxWords(profile.ChunkWords),
		postgres.WithTextSearchConfig(profile.TextSearchConfig),
	}
	tenant := &tenantIndex{
		pool:   pool,
		write:  postgres.NewIndex(pool, vectorClient{}, options...),
		search: postgres.NewIndex(pool, nil, options...),
		hybrid: postgres.NewIndex(pool, queryVectorClient{}, append(options, postgres.WithLegWeights(profile.Fusion.FullText, profile.Fusion.Vector))...),
		writes: make(chan struct{}, tenantPoolMaxConns),
	}
	err = a.withTransaction(ctx, func(tx pgx.Tx) error {
		if err := lock(ctx, tx, schema); err != nil {
			return err
		}
		// No organization is named "-", so no call reads or deletes a
		// passage, and none embeds anything: a search of the hybrid index
		// would ask for the vector of its query.
		if _, err := tenant.search.Search(ctx, "-", index.SearchOptions{MaxResults: 1, Collections: []model.CollectionID{"-"}}); err != nil {
			return err
		}
		dummy := &url.URL{Scheme: sourceScheme, Host: "-", Path: "/-"}
		if err := tenant.write.DeleteBySource(ctx, dummy); err != nil {
			return err
		}
		return tenant.hybrid.DeleteBySource(ctx, dummy)
	})
	if err != nil {
		// The schema can be dropped between the check above and the call.
		if missing := requireSchema(ctx, pool, schema); errors.Is(missing, domain.ErrStorageUnavailable) {
			err = fmt.Errorf("%w: %w", missing, err)
		}
		pool.Close()
		return nil, fmt.Errorf("prepare tenant index: %w", err)
	}
	return tenant, nil
}

// tenantPoolConfig copies base for the pool of one tenant index schema.
func tenantPoolConfig(base *pgxpool.Config, schema string) *pgxpool.Config {
	config := base.Copy()
	// A connection of this pool resolves amoxtli's unqualified names in the
	// tenant schema for its whole life.
	config.ConnConfig.RuntimeParams["search_path"] = schema + ",public"
	// The vector ranking filters by organization and readable documents in
	// its WHERE clause, and must rank every row that passes. pgvector's HNSW
	// index serves plain index scans only, and filters the candidates its
	// scan collected, which the nearer chunks of other documents can fill.
	// Plain index scans are therefore off for the whole pool: the vector
	// ranking computes an exact distance for every chunk that passes the
	// filter, which applies through the metadata and collection tables, and
	// sorts them, so its cost follows the chunks the planner reads, up to
	// every chunk of the tenant schema. Lookups and the full-text ranking
	// use bitmap scans instead, which the GIN index of the latter needs
	// anyway.
	config.ConnConfig.RuntimeParams["enable_indexscan"] = "off"
	config.MaxConns = tenantPoolMaxConns
	config.MinConns = 0
	config.MinIdleConns = 0
	config.MaxConnIdleTime = tenantPoolIdleTime
	return config
}

func requireSchema(ctx context.Context, pool *pgxpool.Pool, schema string) error {
	var exists bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_namespace WHERE nspname = $1)`, schema).Scan(&exists); err != nil {
		return fmt.Errorf("check tenant index schema: %w", err)
	}
	if !exists {
		return fmt.Errorf("%w: tenant has no index schema", domain.ErrStorageUnavailable)
	}
	return nil
}

func (a *Adapter) discard(key indexKey, tenant *tenantIndex) {
	a.mu.Lock()
	if a.tenants[key] == tenant {
		delete(a.tenants, key)
		a.retirements[key.tenant]++
	}
	a.mu.Unlock()
	tenant.retire()
}

// retire waits for the operations that hold the tenant, then closes its pool.
func (t *tenantIndex) retire() {
	t.use.Lock()
	already := t.retired
	t.retired = true
	t.use.Unlock()
	if !already {
		t.pool.Close()
	}
}

// RetireTenant closes the pools and the indexes of a tenant, under every
// profile, once their operations in flight have returned. An index still
// opening is not waited for: it is closed instead of published. The next
// operation for that tenant starts from a fresh pool and index. Retiring an
// unknown tenant closes nothing.
func (a *Adapter) RetireTenant(tenantID string) {
	a.mu.Lock()
	a.retirements[tenantID]++
	var retired []*tenantIndex
	for key, tenant := range a.tenants {
		if key.tenant == tenantID {
			retired = append(retired, tenant)
			delete(a.tenants, key)
		}
	}
	a.mu.Unlock()
	for _, tenant := range retired {
		tenant.retire()
	}
}

// Close retires every tenant and refuses further operations.
func (a *Adapter) Close() {
	a.mu.Lock()
	tenants := a.tenants
	a.tenants = make(map[indexKey]*tenantIndex)
	a.closed = true
	a.mu.Unlock()
	for _, tenant := range tenants {
		tenant.retire()
	}
}
