package persistence

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	indexing "github.com/beewii/rag/internal/core/indexing/domain"
	"github.com/beewii/rag/internal/core/indexing/pipeline"
	sources "github.com/beewii/rag/internal/core/sources/domain"
	tenancy "github.com/beewii/rag/internal/core/tenancy/domain"
)

// IndexingStore persists the indexing tasks. The claim reads the queue across
// tenants, without row-level security; the other writes check the lease and
// the revision of their task on its row, and those that touch the catalog
// run under the tenant context with the lifecycle write barrier.
//
// Lock order, shared with the catalog pages and the removals: the source,
// then the catalog entry, then its task. A fenced index write holds the task
// row only.
type IndexingStore struct{ pool *pgxpool.Pool }

var _ pipeline.Store = (*IndexingStore)(nil)

func NewIndexingStore(pool *pgxpool.Pool) *IndexingStore { return &IndexingStore{pool: pool} }

func indexingError(err error, operation string) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, tenancy.ErrDeleted), errors.Is(err, tenancy.ErrNotFound):
		return indexing.ErrOwnerDeleted
	case errors.Is(err, pipeline.ErrLeaseLost), errors.Is(err, pipeline.ErrInactive), errors.Is(err, pipeline.ErrGone),
		errors.Is(err, pipeline.ErrNothingDue):
		return err
	default:
		return fmt.Errorf("%s: %w", operation, err)
	}
}

// Claim leases the due task that waited the longest, changes before
// reindexes. As for synchronization, the count of the leases of a tenant is
// taken again under an advisory lock on the tenant, so that concurrent claims
// across processes never pass its cap.
func (s *IndexingStore) Claim(ctx context.Context, storages []int, lease time.Duration, tenantLimit int) (pipeline.Task, error) {
	if lease <= 0 || tenantLimit < 1 || len(storages) == 0 {
		return pipeline.Task{}, errors.New("claim needs a positive lease and tenant limit, and a profile")
	}
	excluded := []string{}
	for range claimAttempts {
		task, full, err := s.claim(ctx, storages, lease, tenantLimit, excluded)
		if err != nil || full == "" {
			return task, indexingError(err, "claim indexing task")
		}
		excluded = append(excluded, full)
	}
	return pipeline.Task{}, pipeline.ErrNothingDue
}

func (s *IndexingStore) claim(ctx context.Context, storages []int, lease time.Duration, tenantLimit int, excluded []string) (pipeline.Task, string, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return pipeline.Task{}, "", err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var taskID, tenantID string
	err = tx.QueryRow(ctx, `
		SELECT t.id, t.tenant_id FROM indexing_tasks t
		WHERE t.state = 'pending' AND t.due_at <= now() AND (t.lease_expires_at IS NULL OR t.lease_expires_at <= now())
		  AND t.storage_number = ANY($3::integer[]) AND NOT (t.tenant_id = ANY($2::uuid[]))
		  AND (SELECT count(*) FROM indexing_tasks l WHERE l.tenant_id = t.tenant_id AND l.lease_expires_at > now()) < $1
		ORDER BY t.priority, t.due_at
		LIMIT 1
		FOR UPDATE OF t SKIP LOCKED`, tenantLimit, excluded, storages).Scan(&taskID, &tenantID)
	if errors.Is(err, pgx.ErrNoRows) {
		return pipeline.Task{}, "", pipeline.ErrNothingDue
	}
	if err != nil {
		return pipeline.Task{}, "", err
	}
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('rag.indexing_tasks.' || $1::text, 0))`, tenantID); err != nil {
		return pipeline.Task{}, "", err
	}
	var leased int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM indexing_tasks WHERE tenant_id = $1 AND lease_expires_at > clock_timestamp()`, tenantID).Scan(&leased); err != nil {
		return pipeline.Task{}, "", err
	}
	if leased >= tenantLimit {
		return pipeline.Task{}, tenantID, nil
	}
	task := pipeline.Task{ID: taskID, Lease: lease}
	var organizationID string
	err = tx.QueryRow(ctx, `
		UPDATE indexing_tasks SET lease_token = gen_random_uuid(), lease_expires_at = clock_timestamp() + make_interval(secs => $2), updated_at = now()
		WHERE id = $1
		RETURNING lease_token, organization_id, source_id, entry_id, storage_number, revision, attempts,
			EXISTS (SELECT 1 FROM organization_index_profiles o
				WHERE o.tenant_id = indexing_tasks.tenant_id AND o.organization_id = indexing_tasks.organization_id AND o.serving_storage = indexing_tasks.storage_number)`,
		taskID, lease.Seconds()).
		Scan(&task.Token, &organizationID, &task.SourceID, &task.EntryID, &task.Storage, &task.Revision, &task.Attempts, &task.Serving)
	if err != nil {
		return pipeline.Task{}, "", err
	}
	if task.Scope, err = indexing.NewScope(tenantID, organizationID); err != nil {
		return pipeline.Task{}, "", err
	}
	if err := tx.Commit(ctx); err != nil {
		return pipeline.Task{}, "", err
	}
	return task, "", nil
}

// fenceTask locks the row of a task and refuses one whose lease, revision or
// scope is no longer the claim's.
func fenceTask(ctx context.Context, tx pgx.Tx, task pipeline.Task) error {
	var mine bool
	err := tx.QueryRow(ctx, `
		SELECT lease_token = $2::uuid AND lease_expires_at > clock_timestamp() AND revision = $3
		FROM indexing_tasks WHERE id = $1 AND tenant_id = $4 AND organization_id = $5 AND entry_id = $6
		FOR UPDATE`, task.ID, task.Token, task.Revision, task.Scope.TenantID(), task.Scope.OrganizationID(), task.EntryID).Scan(&mine)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !mine) {
		return pipeline.ErrLeaseLost
	}
	return err
}

// lockEntry locks the catalog entry of a task before its task, and refuses
// one that left the catalog or moved to another revision.
func lockEntry(ctx context.Context, tx pgx.Tx, task pipeline.Task) error {
	var revision int64
	err := tx.QueryRow(ctx, `SELECT content_revision FROM catalog_entries WHERE tenant_id = $1 AND organization_id = $2 AND source_id = $3 AND id = $4 FOR UPDATE`,
		task.Scope.TenantID(), task.Scope.OrganizationID(), task.SourceID, task.EntryID).Scan(&revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return pipeline.ErrGone
	}
	if err != nil {
		return err
	}
	if revision != task.Revision {
		return pipeline.ErrLeaseLost
	}
	return nil
}

// write runs a write of a task under its tenant, with the lifecycle barrier,
// after refusing a deleted owner, its source, its entry then its task
// locked: the order of SourceStore.Delete, which deletes the source then its
// tasks.
func (s *IndexingStore) write(ctx context.Context, task pipeline.Task, operation string, write func(pgx.Tx) error) error {
	scope, err := sources.NewScope(task.Scope.TenantID(), task.Scope.OrganizationID())
	if err != nil {
		return err
	}
	err = withTenant(ctx, s.pool, task.Scope.TenantID(), func(tx pgx.Tx) error {
		if err := RequireLiveResource(ctx, tx, "organization", task.Scope.TenantID(), task.Scope.OrganizationID()); err != nil {
			return err
		}
		if err := lockCatalogSource(ctx, tx, scope, task.SourceID); errors.Is(err, sources.ErrNotFound) {
			return pipeline.ErrGone
		} else if err != nil {
			return err
		}
		if err := lockEntry(ctx, tx, task); err != nil {
			return err
		}
		if err := fenceTask(ctx, tx, task); err != nil {
			return err
		}
		return write(tx)
	})
	return indexingError(err, operation)
}

// Begin reads the source as synchronization does: a disabled source or a
// suspended tenant or organization pauses its tasks.
func (s *IndexingStore) Begin(ctx context.Context, task pipeline.Task) error {
	scope, err := sources.NewScope(task.Scope.TenantID(), task.Scope.OrganizationID())
	if err != nil {
		return err
	}
	return s.write(ctx, task, "begin indexing task", func(tx pgx.Tx) error {
		_, active, err := activeSource(ctx, tx, scope, task.SourceID)
		if errors.Is(err, sources.ErrNotFound) {
			return pipeline.ErrGone
		}
		if err != nil {
			return err
		}
		if !active {
			return pipeline.ErrInactive
		}
		return nil
	})
}

// Renew needs no tenant context: it writes the task row only.
func (s *IndexingStore) Renew(ctx context.Context, task pipeline.Task) error {
	tag, err := s.pool.Exec(ctx, `
		UPDATE indexing_tasks SET lease_expires_at = clock_timestamp() + make_interval(secs => $4)
		WHERE id = $1 AND lease_token = $2 AND revision = $3 AND lease_expires_at > clock_timestamp()`,
		task.ID, task.Token, task.Revision, task.Lease.Seconds())
	if err != nil {
		return fmt.Errorf("renew indexing lease: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return pipeline.ErrLeaseLost
	}
	return nil
}

func (s *IndexingStore) Complete(ctx context.Context, task pipeline.Task, passages int) error {
	if passages < 0 {
		return errors.New("complete indexing task: negative passage count")
	}
	return s.write(ctx, task, "complete indexing task", func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			UPDATE indexing_tasks SET state = 'indexed', reason = NULL, attempts = 0, passages = $2,
				lease_token = NULL, lease_expires_at = NULL, updated_at = now()
			WHERE id = $1`, task.ID, passages); err != nil {
			return err
		}
		return setContentState(ctx, tx, task, "unchanged")
	})
}

func (s *IndexingStore) Fail(ctx context.Context, task pipeline.Task, reason pipeline.Reason, final bool, delay time.Duration) error {
	if !slices.Contains(pipeline.Reasons(), reason) {
		return errors.New("fail indexing task: unknown reason")
	}
	return s.write(ctx, task, "fail indexing task", func(tx pgx.Tx) error {
		state := "pending"
		if final {
			state = "failed"
		}
		if _, err := tx.Exec(ctx, `
			UPDATE indexing_tasks SET state = $2, reason = $3, attempts = attempts + 1, passages = NULL,
				due_at = clock_timestamp() + make_interval(secs => $4), lease_token = NULL, lease_expires_at = NULL, updated_at = now()
			WHERE id = $1`, task.ID, state, string(reason), delay.Seconds()); err != nil {
			return err
		}
		if !final {
			return nil
		}
		return setContentState(ctx, tx, task, "failed")
	})
}

// setContentState records the content state of the entry, for the revision
// the task indexed, when the task is of the profile its organization serves:
// a build task leaves it to the switch.
func setContentState(ctx context.Context, tx pgx.Tx, task pipeline.Task, state string) error {
	_, err := tx.Exec(ctx, `
		UPDATE catalog_entries SET content_state = $5, updated_at = now()
		WHERE tenant_id = $1 AND organization_id = $2 AND id = $3 AND content_revision = $4
		  AND EXISTS (SELECT 1 FROM organization_index_profiles o WHERE o.tenant_id = $1 AND o.organization_id = $2 AND o.serving_storage = $6)`,
		task.Scope.TenantID(), task.Scope.OrganizationID(), task.EntryID, task.Revision, state, task.Storage)
	return err
}

// Release needs no tenant context: it writes the task row only, which also
// gives back the lease of a deleted owner.
func (s *IndexingStore) Release(ctx context.Context, task pipeline.Task, delay time.Duration) error {
	tag, err := s.pool.Exec(ctx, `
		UPDATE indexing_tasks SET lease_token = NULL, lease_expires_at = NULL,
			due_at = clock_timestamp() + make_interval(secs => $3), updated_at = now()
		WHERE id = $1 AND lease_token = $2`, task.ID, task.Token, delay.Seconds())
	if err != nil {
		return fmt.Errorf("release indexing lease: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return pipeline.ErrLeaseLost
	}
	return nil
}

// ensureTasks queues, in the transaction of a catalog page, the task of
// every entry of the page under the profiles of its organization, the served
// one and the one being built: a new task for an entry that has none, and a
// pending one again for a newer revision. A task at the current revision
// keeps its state, so an unchanged document is not indexed again.
func ensureTasks(ctx context.Context, tx pgx.Tx, scope sources.Scope, sourceID string, providerIDs []string, storages []int) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO indexing_tasks (tenant_id, organization_id, source_id, entry_id, storage_number, revision)
		SELECT e.tenant_id, e.organization_id, e.source_id, e.id, p.storage_number, e.content_revision
		FROM catalog_entries e CROSS JOIN unnest($5::integer[]) AS p(storage_number)
		WHERE e.tenant_id = $1 AND e.organization_id = $2 AND e.source_id = $3 AND e.provider_id = ANY($4::text[])
		ON CONFLICT (entry_id, storage_number) DO UPDATE SET revision = EXCLUDED.revision, state = 'pending', reason = NULL, attempts = 0,
			priority = 0, passages = NULL, due_at = now(), lease_token = NULL, lease_expires_at = NULL, updated_at = now()
		WHERE indexing_tasks.revision < EXCLUDED.revision`,
		scope.TenantID(), scope.OrganizationID(), sourceID, providerIDs, storages)
	return err
}

// lockEntries locks catalog entries before their tasks, in the order the
// indexing writes take.
func lockEntries(ctx context.Context, tx pgx.Tx, scope sources.Scope, sourceID string, entryIDs []string) error {
	_, err := tx.Exec(ctx, `SELECT 1 FROM catalog_entries WHERE tenant_id = $1 AND organization_id = $2 AND source_id = $3 AND id = ANY($4::uuid[]) ORDER BY id FOR UPDATE`,
		scope.TenantID(), scope.OrganizationID(), sourceID, entryIDs)
	return err
}

// deleteTasks removes the tasks of catalog entries before they, or their
// index content, are deleted. It waits for a fenced index write in flight,
// which holds the row of its task.
func deleteTasks(ctx context.Context, tx pgx.Tx, scope sources.Scope, sourceID string, entryIDs []string) error {
	_, err := tx.Exec(ctx, `DELETE FROM indexing_tasks WHERE tenant_id = $1 AND organization_id = $2 AND source_id = $3 AND entry_id = ANY($4::uuid[])`,
		scope.TenantID(), scope.OrganizationID(), sourceID, entryIDs)
	return err
}
