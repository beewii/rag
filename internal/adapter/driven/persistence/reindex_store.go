package persistence

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	indexing "github.com/beewii/rag/internal/core/indexing/domain"
	"github.com/beewii/rag/internal/core/indexing/reindex"
	sources "github.com/beewii/rag/internal/core/sources/domain"
)

// ReindexStore persists what each organization serves and builds. Its
// writes run under the tenant with the write barrier and lock the state row
// of the organization first. Lock order, shared with the catalog pages: the
// source, the state of the organization, the catalog entries, then the
// tasks.
type ReindexStore struct{ pool *pgxpool.Pool }

var _ reindex.Store = (*ReindexStore)(nil)

func NewReindexStore(pool *pgxpool.Pool) *ReindexStore { return &ReindexStore{pool: pool} }

// sourceOutages are the reasons of a build task whose source did not
// answer: they hold the switch, and their tasks are queued again.
const sourceOutages = `('unreachable', 'address_refused', 'credential_refused', 'credential_missing')`

// enabledSource holds for a task or an entry t whose source still exists
// and is enabled; the tasks of a disabled or removed source never hold a
// switch.
const enabledSource = `EXISTS (SELECT 1 FROM sources s WHERE s.tenant_id = t.tenant_id AND s.organization_id = t.organization_id AND s.id = t.source_id AND s.disabled_at IS NULL)`

// SetTarget refuses a retired profile. A retirement locks the state tables
// EXCLUSIVE: the update waits for it, then reads it.
func (s *ReindexStore) SetTarget(ctx context.Context, storage int) error {
	var usable bool
	err := s.pool.QueryRow(ctx, `
		WITH updated AS (
			UPDATE index_target SET storage_number = $1, updated_at = now()
			WHERE storage_number <> $1 AND EXISTS (SELECT 1 FROM index_profiles WHERE storage_number = $1 AND retired_at IS NULL)
			RETURNING 1)
		SELECT EXISTS (SELECT 1 FROM index_profiles WHERE storage_number = $1 AND retired_at IS NULL)`, storage).Scan(&usable)
	if err != nil {
		return fmt.Errorf("record the target index profile: %w", err)
	}
	if !usable {
		return fmt.Errorf("record the target index profile: storage %d is not registered or retired", storage)
	}
	return nil
}

func (s *ReindexStore) Organizations(ctx context.Context) ([]reindex.Organization, error) {
	rows, err := s.pool.Query(ctx, `SELECT tenant_id::text, organization_id::text, serving_storage, COALESCE(building_storage, 0) FROM organization_index_profiles ORDER BY tenant_id, organization_id`)
	if err != nil {
		return nil, fmt.Errorf("list organization index profiles: %w", err)
	}
	defer rows.Close()
	var organizations []reindex.Organization
	for rows.Next() {
		var (
			tenant, organization string
			state                reindex.State
		)
		if err := rows.Scan(&tenant, &organization, &state.Serving, &state.Building); err != nil {
			return nil, err
		}
		scope, err := indexing.NewScope(tenant, organization)
		if err != nil {
			return nil, err
		}
		organizations = append(organizations, reindex.Organization{Scope: scope, State: state})
	}
	return organizations, rows.Err()
}

// write runs a write for an organization under its tenant, with the
// barrier, its state row locked, and hands it the state.
func (s *ReindexStore) write(ctx context.Context, scope indexing.Scope, operation string, write func(pgx.Tx, *reindex.State) error) error {
	err := withTenant(ctx, s.pool, scope.TenantID(), func(tx pgx.Tx) error {
		if err := RequireLiveResource(ctx, tx, "organization", scope.TenantID(), scope.OrganizationID()); err != nil {
			return err
		}
		var state reindex.State
		err := tx.QueryRow(ctx, `
			SELECT serving_storage, COALESCE(building_storage, 0) FROM organization_index_profiles
			WHERE tenant_id = $1 AND organization_id = $2 FOR UPDATE`, scope.TenantID(), scope.OrganizationID()).Scan(&state.Serving, &state.Building)
		if errors.Is(err, pgx.ErrNoRows) {
			return reindex.ErrUnknownProfile
		}
		if err != nil {
			return err
		}
		return write(tx, &state)
	})
	return indexingError(err, operation)
}

func (s *ReindexStore) Start(ctx context.Context, scope indexing.Scope, storage int) error {
	return s.write(ctx, scope, "start index build", func(tx pgx.Tx, state *reindex.State) error {
		if storage == state.Serving {
			return errors.New("the organization already serves that profile")
		}
		if storage == state.Building {
			return nil
		}
		// A retirement locks the state table EXCLUSIVE: it waits for the
		// row lock of this build, or this build waited for it and reads it.
		var retired bool
		if err := tx.QueryRow(ctx, `SELECT retired_at IS NOT NULL FROM index_profiles WHERE storage_number = $1`, storage).Scan(&retired); err != nil {
			return err
		}
		if retired {
			return errors.New("the profile is retired")
		}
		if state.Building != 0 {
			if err := deleteProfileTasks(ctx, tx, scope, state.Building); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE organization_index_profiles SET building_storage = $3, updated_at = now() WHERE tenant_id = $1 AND organization_id = $2`,
			scope.TenantID(), scope.OrganizationID(), storage); err != nil {
			return err
		}
		return queueOrganization(ctx, tx, scope, storage, "")
	})
}

// queueOrganization queues, at reindex priority, the task of every entry of
// the organization, or of one source, that has none under the profile or
// one at an older revision.
func queueOrganization(ctx context.Context, tx pgx.Tx, scope indexing.Scope, storage int, sourceID string) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO indexing_tasks (tenant_id, organization_id, source_id, entry_id, storage_number, revision, priority)
		SELECT e.tenant_id, e.organization_id, e.source_id, e.id, $3, e.content_revision, 1
		FROM catalog_entries e
		WHERE e.tenant_id = $1 AND e.organization_id = $2 AND ($4 = '' OR e.source_id::text = $4)
		ON CONFLICT (entry_id, storage_number) DO UPDATE SET revision = EXCLUDED.revision, state = 'pending', reason = NULL, attempts = 0,
			priority = 1, passages = NULL, due_at = now(), lease_token = NULL, lease_expires_at = NULL, updated_at = now()
		WHERE indexing_tasks.revision < EXCLUDED.revision`,
		scope.TenantID(), scope.OrganizationID(), storage, sourceID)
	return err
}

func deleteProfileTasks(ctx context.Context, tx pgx.Tx, scope indexing.Scope, storage int) error {
	_, err := tx.Exec(ctx, `DELETE FROM indexing_tasks WHERE tenant_id = $1 AND organization_id = $2 AND storage_number = $3`,
		scope.TenantID(), scope.OrganizationID(), storage)
	return err
}

func (s *ReindexStore) Cancel(ctx context.Context, scope indexing.Scope) error {
	return s.write(ctx, scope, "cancel index build", func(tx pgx.Tx, state *reindex.State) error {
		if state.Building == 0 {
			return nil
		}
		if err := deleteProfileTasks(ctx, tx, scope, state.Building); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE organization_index_profiles SET building_storage = NULL, updated_at = now() WHERE tenant_id = $1 AND organization_id = $2`,
			scope.TenantID(), scope.OrganizationID())
		return err
	})
}

func (s *ReindexStore) Requeue(ctx context.Context, scope indexing.Scope, after time.Duration) error {
	return s.write(ctx, scope, "queue index build failures again", func(tx pgx.Tx, state *reindex.State) error {
		if state.Building == 0 {
			return nil
		}
		_, err := tx.Exec(ctx, `
			UPDATE indexing_tasks t SET state = 'pending', reason = NULL, attempts = 0, due_at = now(), updated_at = now()
			WHERE t.tenant_id = $1 AND t.organization_id = $2 AND t.storage_number = $3 AND t.state = 'failed' AND t.reason IN `+sourceOutages+`
			  AND t.updated_at < clock_timestamp() - make_interval(secs => $4) AND `+enabledSource,
			scope.TenantID(), scope.OrganizationID(), state.Building, after.Seconds())
		return err
	})
}

func (s *ReindexStore) Switch(ctx context.Context, scope indexing.Scope) (bool, error) {
	switched := false
	err := s.write(ctx, scope, "switch index profile", func(tx pgx.Tx, state *reindex.State) error {
		if state.Building == 0 {
			return nil
		}
		var held bool
		err := tx.QueryRow(ctx, `
			SELECT EXISTS (
				SELECT 1 FROM indexing_tasks t
				WHERE t.tenant_id = $1 AND t.organization_id = $2 AND t.storage_number = $3
				  AND (t.state = 'pending' OR (t.state = 'failed' AND t.reason IN `+sourceOutages+`)) AND `+enabledSource+`
			) OR EXISTS (
				SELECT 1 FROM catalog_entries t
				WHERE t.tenant_id = $1 AND t.organization_id = $2 AND `+enabledSource+`
				  AND NOT EXISTS (SELECT 1 FROM indexing_tasks k WHERE k.entry_id = t.id AND k.storage_number = $3 AND k.revision = t.content_revision)
			)`, scope.TenantID(), scope.OrganizationID(), state.Building).Scan(&held)
		if err != nil || held {
			return err
		}
		if _, err := tx.Exec(ctx, `
			UPDATE catalog_entries e SET content_state = CASE k.state WHEN 'indexed' THEN 'unchanged' ELSE 'failed' END, updated_at = now()
			FROM indexing_tasks k
			WHERE e.tenant_id = $1 AND e.organization_id = $2 AND k.entry_id = e.id AND k.storage_number = $3
			  AND k.state IN ('indexed', 'failed') AND k.revision = e.content_revision`,
			scope.TenantID(), scope.OrganizationID(), state.Building); err != nil {
			return err
		}
		if err := deleteProfileTasks(ctx, tx, scope, state.Serving); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			UPDATE organization_index_profiles SET serving_storage = building_storage, building_storage = NULL, updated_at = now()
			WHERE tenant_id = $1 AND organization_id = $2`, scope.TenantID(), scope.OrganizationID()); err != nil {
			return err
		}
		switched = true
		return nil
	})
	return switched, err
}

// Serving reads the state without the barrier: a search reads, it writes
// nothing. An organization without a state has no catalog yet and serves
// the target.
func (s *ReindexStore) Serving(ctx context.Context, scope indexing.Scope) (int, error) {
	var storage int
	err := s.pool.QueryRow(ctx, `
		SELECT COALESCE((SELECT serving_storage FROM organization_index_profiles WHERE tenant_id = $1 AND organization_id = $2),
			(SELECT storage_number FROM index_target))`, scope.TenantID(), scope.OrganizationID()).Scan(&storage)
	if err != nil {
		return 0, fmt.Errorf("read the served index profile: %w", err)
	}
	return storage, nil
}

func (s *ReindexStore) Progress(ctx context.Context, scope indexing.Scope) (reindex.Progress, error) {
	var progress reindex.Progress
	err := s.pool.QueryRow(ctx, `
		SELECT COALESCE((SELECT serving_storage FROM organization_index_profiles WHERE tenant_id = $1 AND organization_id = $2),
			(SELECT storage_number FROM index_target)),
			COALESCE((SELECT building_storage FROM organization_index_profiles WHERE tenant_id = $1 AND organization_id = $2), 0)`,
		scope.TenantID(), scope.OrganizationID()).Scan(&progress.State.Serving, &progress.State.Building)
	if err != nil {
		return reindex.Progress{}, fmt.Errorf("read the indexing state: %w", err)
	}
	rows, err := s.pool.Query(ctx, `
		SELECT storage_number, state, lease_expires_at > clock_timestamp(), count(*)
		FROM indexing_tasks WHERE tenant_id = $1 AND organization_id = $2 AND storage_number IN ($3, $4)
		GROUP BY 1, 2, 3`, scope.TenantID(), scope.OrganizationID(), progress.State.Serving, progress.State.Building)
	if err != nil {
		return reindex.Progress{}, fmt.Errorf("count indexing tasks: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			storage, count int
			state          string
			leased         *bool
		)
		if err := rows.Scan(&storage, &state, &leased, &count); err != nil {
			return reindex.Progress{}, err
		}
		counts := &progress.Serving
		if storage == progress.State.Building && storage != progress.State.Serving {
			counts = &progress.Building
		}
		switch {
		case state == "indexed":
			counts.Indexed += count
		case state == "failed":
			counts.Failed += count
		case leased != nil && *leased:
			counts.Indexing += count
		default:
			counts.Pending += count
		}
	}
	return progress, rows.Err()
}

func (s *ReindexStore) Reindex(ctx context.Context, scope indexing.Scope, sourceID string) error {
	if sourceID != "" {
		if err := validateEntryUUID(sourceID, "source"); err != nil {
			return err
		}
	}
	return s.write(ctx, scope, "reindex", func(tx pgx.Tx, state *reindex.State) error {
		// A task queued for a content change keeps its priority.
		if _, err := tx.Exec(ctx, `
			UPDATE indexing_tasks SET state = 'pending', reason = NULL, attempts = 0, passages = NULL, due_at = now(),
				priority = CASE WHEN state = 'pending' AND priority = 0 THEN 0 ELSE 1 END,
				lease_token = NULL, lease_expires_at = NULL, updated_at = now()
			WHERE tenant_id = $1 AND organization_id = $2 AND storage_number = $3 AND ($4 = '' OR source_id::text = $4)`,
			scope.TenantID(), scope.OrganizationID(), state.Serving, sourceID); err != nil {
			return err
		}
		return queueOrganization(ctx, tx, scope, state.Serving, sourceID)
	})
}

var _ reindex.ConsoleStore = (*ReindexStore)(nil)

// Failures reads the failed tasks of the served and the built profile with
// the name and the path of their entries, under the tenant, which the
// catalog needs. The queue has no row-level security: its rows are scoped by
// the tenant and the organization the query names.
func (s *ReindexStore) Failures(ctx context.Context, scope indexing.Scope, request reindex.FailureRequest) (reindex.FailurePage, error) {
	var page reindex.FailurePage
	err := withTenantReadOnly(ctx, s.pool, scope.TenantID(), func(tx pgx.Tx) error {
		if request.After != "" {
			var failed bool
			if err := tx.QueryRow(ctx, `
				SELECT EXISTS (
					SELECT 1 FROM indexing_tasks t
					WHERE t.tenant_id = $1 AND t.organization_id = $2 AND t.entry_id = $3 AND t.state = 'failed'
					  AND t.storage_number IN (
						COALESCE((SELECT serving_storage FROM organization_index_profiles WHERE tenant_id = $1 AND organization_id = $2),
							(SELECT storage_number FROM index_target)),
						(SELECT building_storage FROM organization_index_profiles WHERE tenant_id = $1 AND organization_id = $2)))`,
				scope.TenantID(), scope.OrganizationID(), request.After).Scan(&failed); err != nil {
				return err
			}
			if !failed {
				return reindex.ErrStaleCursor
			}
		}
		rows, err := tx.Query(ctx, `
			WITH profiles AS (
				SELECT COALESCE((SELECT serving_storage FROM organization_index_profiles WHERE tenant_id = $1 AND organization_id = $2),
					(SELECT storage_number FROM index_target)) AS serving,
					(SELECT building_storage FROM organization_index_profiles WHERE tenant_id = $1 AND organization_id = $2) AS building)
			SELECT e.id::text, e.source_id::text, e.name, e.path, t.storage_number, t.reason
			FROM indexing_tasks t
			JOIN catalog_entries e ON e.tenant_id = t.tenant_id AND e.organization_id = t.organization_id AND e.id = t.entry_id
			CROSS JOIN profiles p
			WHERE t.tenant_id = $1 AND t.organization_id = $2 AND t.state = 'failed'
			  AND (t.storage_number = p.serving OR t.storage_number = p.building)
			  AND ($3 = '' OR (e.path, e.id) > (SELECT a.path, a.id FROM catalog_entries a WHERE a.tenant_id = $1 AND a.organization_id = $2 AND a.id::text = $3))
			ORDER BY e.path, e.id, t.storage_number
			LIMIT $4`, scope.TenantID(), scope.OrganizationID(), request.After, request.Limit+1)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var failure reindex.Failure
			if err := rows.Scan(&failure.EntryID, &failure.SourceID, &failure.Name, &failure.Path, &failure.Storage, &failure.Reason); err != nil {
				return err
			}
			page.Failures = append(page.Failures, failure)
		}
		return rows.Err()
	})
	if errors.Is(err, reindex.ErrStaleCursor) {
		return reindex.FailurePage{}, err
	}
	if err != nil {
		return reindex.FailurePage{}, fmt.Errorf("list indexing failures: %w", err)
	}
	if len(page.Failures) > request.Limit {
		extra := page.Failures[request.Limit]
		kept := page.Failures[:request.Limit]
		// A document failed under both profiles has two rows, which a page
		// never splits: the cursor moves past the whole document.
		cut := len(kept)
		for cut > 0 && kept[cut-1].EntryID == extra.EntryID {
			cut--
		}
		if cut > 0 {
			kept = kept[:cut]
		} else {
			// The page holds that one document: it takes all its rows, two at
			// most.
			kept = page.Failures[:request.Limit+1]
		}
		page.Failures = kept
		page.Next = kept[len(kept)-1].EntryID
	}
	return page, nil
}

// Retry goes through the state lock, as a switch or a cancel does, and makes
// pending again only the failed tasks of the profiles read under it, of a
// source still enabled; it queues no entry. An organization without a state has no task to retry.
func (s *ReindexStore) Retry(ctx context.Context, scope indexing.Scope) error {
	err := s.write(ctx, scope, "retry indexing failures", func(tx pgx.Tx, state *reindex.State) error {
		_, err := tx.Exec(ctx, `
			UPDATE indexing_tasks t SET state = 'pending', reason = NULL, attempts = 0, passages = NULL, due_at = now(), priority = 1,
				lease_token = NULL, lease_expires_at = NULL, updated_at = now()
			WHERE t.tenant_id = $1 AND t.organization_id = $2 AND t.storage_number IN ($3, $4) AND t.state = 'failed' AND `+enabledSource,
			scope.TenantID(), scope.OrganizationID(), state.Serving, state.Building)
		return err
	})
	if errors.Is(err, reindex.ErrUnknownProfile) {
		return nil
	}
	return err
}

// lockOrganization gives the organization of a catalog page its state, the
// target profile for a first page, and locks it FOR SHARE, so that a page
// never misses the build a reindex starts beside it. It returns the
// profiles the page queues: the served one and the one being built.
func lockOrganization(ctx context.Context, tx pgx.Tx, scope sources.Scope) ([]int, error) {
	if _, err := tx.Exec(ctx, `
		INSERT INTO organization_index_profiles (tenant_id, organization_id, serving_storage)
		SELECT $1, $2, storage_number FROM index_target
		ON CONFLICT (tenant_id, organization_id) DO NOTHING`, scope.TenantID(), scope.OrganizationID()); err != nil {
		return nil, err
	}
	var serving, building int
	err := tx.QueryRow(ctx, `
		SELECT serving_storage, COALESCE(building_storage, 0) FROM organization_index_profiles
		WHERE tenant_id = $1 AND organization_id = $2 FOR SHARE`, scope.TenantID(), scope.OrganizationID()).Scan(&serving, &building)
	if err != nil {
		return nil, err
	}
	if building == 0 {
		return []int{serving}, nil
	}
	return []int{serving, building}, nil
}

// RetireIndexProfile drops the index schemas of a profile in every tenant
// and marks it retired, as the migration owner. It refuses the target
// profile and a profile an organization serves or builds. Its tasks are
// deleted first; the queue holds no other trace of it.
func RetireIndexProfile(ctx context.Context, pool *pgxpool.Pool, id string) (int, error) {
	dropped := 0
	err := func() error {
		tx, err := pool.Begin(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if err := retire(ctx, tx, id, &dropped); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}()
	if err != nil {
		return 0, fmt.Errorf("retire index profile: %w", err)
	}
	return dropped, nil
}

func retire(ctx context.Context, tx pgx.Tx, id string, dropped *int) error {
	// The state tables are locked EXCLUSIVE first, against the row locks of
	// a build and the update of the target: one in flight is waited for, and
	// none starts before this retirement ends. Writers lock those tables,
	// then check their foreign key on the profile row: taking that row
	// first would deadlock with them. FOR NO KEY UPDATE leaves the foreign
	// key checks of the queue free.
	if _, err := tx.Exec(ctx, `LOCK TABLE organization_index_profiles, index_target IN EXCLUSIVE MODE`); err != nil {
		return err
	}
	var (
		storage int
		retired bool
	)
	err := tx.QueryRow(ctx, `SELECT storage_number, retired_at IS NOT NULL FROM index_profiles WHERE id = $1 FOR NO KEY UPDATE`, id).Scan(&storage, &retired)
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("index profile %s is not registered", id)
	}
	if err != nil {
		return err
	}
	if retired {
		return fmt.Errorf("index profile %s is already retired", id)
	}
	var used bool
	err = tx.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM index_target WHERE storage_number = $1)
		    OR EXISTS (SELECT 1 FROM organization_index_profiles WHERE serving_storage = $1 OR building_storage = $1)`,
		storage).Scan(&used)
	if err != nil {
		return err
	}
	if used {
		return fmt.Errorf("index profile %s is the target, or an organization serves or builds it", id)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM indexing_tasks WHERE storage_number = $1`, storage); err != nil {
		return err
	}
	rows, err := tx.Query(ctx, `SELECT nspname FROM pg_namespace WHERE nspname ~ ('^idx_[0-9a-f]{32}_p' || $1::integer::text || '$')`, storage)
	if err != nil {
		return err
	}
	schemas, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, schema := range schemas {
		if _, err := tx.Exec(ctx, `DROP SCHEMA `+pgx.Identifier{schema}.Sanitize()+` CASCADE`); err != nil {
			return err
		}
	}
	*dropped = len(schemas)
	_, err = tx.Exec(ctx, `UPDATE index_profiles SET retired_at = now() WHERE storage_number = $1`, storage)
	return err
}
