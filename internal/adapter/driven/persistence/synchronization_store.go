package persistence

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/beewii/rag/internal/core/sources/catalog"
	"github.com/beewii/rag/internal/core/sources/domain"
	"github.com/beewii/rag/internal/core/sources/synchronization"
	tenancy "github.com/beewii/rag/internal/core/tenancy/domain"
)

// SynchronizationStore persists the schedule of sources and their runs. The
// claim reads the schedule across tenants, without row-level security; every
// other write runs under the tenant context with the lifecycle write barrier,
// and checks the lease of its claim on the schedule row.
//
// Lock order, shared with SourceStore.Delete: the lifecycle barrier, the
// source row, the schedule row, then the runs and the catalog entries.
type SynchronizationStore struct{ pool *pgxpool.Pool }

var (
	_ synchronization.Store    = (*SynchronizationStore)(nil)
	_ synchronization.Triggers = (*SynchronizationStore)(nil)
)

func NewSynchronizationStore(pool *pgxpool.Pool) *SynchronizationStore {
	return &SynchronizationStore{pool: pool}
}

// claimAttempts bounds the tenants a claim skips because a concurrent claim
// filled their cap after the candidate was chosen.
const claimAttempts = 8

func synchronizationError(err error, operation string) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, tenancy.ErrDeleted):
		return domain.ErrOwnerDeleted
	case errors.Is(err, tenancy.ErrNotFound):
		return domain.ErrNotFound
	case errors.Is(err, synchronization.ErrLeaseLost), errors.Is(err, synchronization.ErrInactive),
		errors.Is(err, synchronization.ErrSourceChanged), errors.Is(err, synchronization.ErrNothingDue),
		errors.Is(err, domain.ErrNotFound), errors.Is(err, domain.ErrOwnerDeleted), errors.Is(err, catalog.ErrInvalidEntry):
		return err
	default:
		return fmt.Errorf("%s: %w", operation, err)
	}
}

// Claim leases the source due the longest. The candidate query skips the
// tenants at their cap; the count is then taken again under an advisory lock
// on the tenant, which every claim takes, so that concurrent claims of one
// tenant across processes never exceed it. A claim holds one such lock at a
// time.
func (s *SynchronizationStore) Claim(ctx context.Context, lease time.Duration, tenantLimit int) (synchronization.Claim, error) {
	if lease <= 0 || tenantLimit < 1 {
		return synchronization.Claim{}, errors.New("claim needs a positive lease and tenant limit")
	}
	excluded := []string{}
	for range claimAttempts {
		claim, full, err := s.claim(ctx, lease, tenantLimit, excluded)
		if err != nil || full == "" {
			return claim, synchronizationError(err, "claim source")
		}
		excluded = append(excluded, full)
	}
	return synchronization.Claim{}, synchronization.ErrNothingDue
}

// claim returns the tenant of its candidate when that tenant is at its cap.
func (s *SynchronizationStore) claim(ctx context.Context, lease time.Duration, tenantLimit int, excluded []string) (synchronization.Claim, string, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return synchronization.Claim{}, "", err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var sourceID, tenantID string
	err = tx.QueryRow(ctx, `
		SELECT s.source_id, s.tenant_id FROM source_schedules s
		WHERE s.next_due_at <= now() AND (s.lease_expires_at IS NULL OR s.lease_expires_at <= now())
		  AND NOT (s.tenant_id = ANY($2::uuid[]))
		  AND (SELECT count(*) FROM source_schedules l WHERE l.tenant_id = s.tenant_id AND l.lease_expires_at > now()) < $1
		ORDER BY s.next_due_at
		LIMIT 1
		FOR UPDATE OF s SKIP LOCKED`, tenantLimit, excluded).Scan(&sourceID, &tenantID)
	if errors.Is(err, pgx.ErrNoRows) {
		return synchronization.Claim{}, "", synchronization.ErrNothingDue
	}
	if err != nil {
		return synchronization.Claim{}, "", err
	}
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('rag.source_schedules.' || $1::text, 0))`, tenantID); err != nil {
		return synchronization.Claim{}, "", err
	}
	var leased int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM source_schedules WHERE tenant_id = $1 AND lease_expires_at > clock_timestamp()`, tenantID).Scan(&leased); err != nil {
		return synchronization.Claim{}, "", err
	}
	if leased >= tenantLimit {
		return synchronization.Claim{}, tenantID, nil
	}
	claim := synchronization.Claim{SourceID: sourceID, Lease: lease}
	var organizationID string
	err = tx.QueryRow(ctx, `
		UPDATE source_schedules SET lease_token = gen_random_uuid(), lease_expires_at = clock_timestamp() + make_interval(secs => $2)
		WHERE source_id = $1
		RETURNING lease_token, organization_id, failures, removed_at IS NOT NULL`, sourceID, lease.Seconds()).
		Scan(&claim.Token, &organizationID, &claim.Failures, &claim.Removed)
	if err != nil {
		return synchronization.Claim{}, "", err
	}
	if claim.Scope, err = domain.NewScope(tenantID, organizationID); err != nil {
		return synchronization.Claim{}, "", err
	}
	if err := tx.Commit(ctx); err != nil {
		return synchronization.Claim{}, "", err
	}
	return claim, "", nil
}

// fence locks the schedule row of a claim and refuses a lease that is no
// longer its own. It returns whether a manual trigger is pending.
func fence(ctx context.Context, tx pgx.Tx, claim synchronization.Claim) (bool, error) {
	var mine, manual bool
	err := tx.QueryRow(ctx, `
		SELECT lease_token IS NOT DISTINCT FROM $2::uuid AND lease_expires_at > clock_timestamp() AND (removed_at IS NOT NULL) = $5, manual
		FROM source_schedules WHERE source_id = $1 AND tenant_id = $3 AND organization_id = $4
		FOR UPDATE`, claim.SourceID, claim.Token, claim.Scope.TenantID(), claim.Scope.OrganizationID(), claim.Removed).Scan(&mine, &manual)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !mine) {
		return false, synchronization.ErrLeaseLost
	}
	return manual, err
}

func renew(ctx context.Context, tx pgx.Tx, claim synchronization.Claim) error {
	_, err := tx.Exec(ctx, `UPDATE source_schedules SET lease_expires_at = clock_timestamp() + make_interval(secs => $2) WHERE source_id = $1`,
		claim.SourceID, claim.Lease.Seconds())
	return err
}

// write runs a write of a claim under its tenant, with the lifecycle barrier,
// after refusing a deleted owner.
func (s *SynchronizationStore) write(ctx context.Context, claim synchronization.Claim, operation string, write func(pgx.Tx) error) error {
	err := withTenant(ctx, s.pool, claim.Scope.TenantID(), func(tx pgx.Tx) error {
		if err := RequireLiveResource(ctx, tx, "organization", claim.Scope.TenantID(), claim.Scope.OrganizationID()); err != nil {
			return err
		}
		return write(tx)
	})
	return synchronizationError(err, operation)
}

// activeSource locks the source row of a claim FOR KEY SHARE, as a catalog
// write does, and reports whether it is synchronized: the source is enabled
// and neither its tenant nor its organization is suspended.
func activeSource(ctx context.Context, tx pgx.Tx, scope domain.Scope, sourceID string) (domain.Source, bool, error) {
	item, err := scanSource(tx.QueryRow(ctx, `SELECT `+sourceColumns+` FROM sources WHERE tenant_id=$1 AND organization_id=$2 AND id=$3 FOR KEY SHARE`,
		scope.TenantID(), scope.OrganizationID(), sourceID))
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Source{}, false, domain.ErrNotFound
	}
	if err != nil {
		return domain.Source{}, false, err
	}
	var live bool
	err = tx.QueryRow(ctx, `
		SELECT t.disabled_at IS NULL AND o.disabled_at IS NULL
		FROM tenants t JOIN organizations o ON o.tenant_id = t.id
		WHERE t.id = $1 AND o.id = $2`, scope.TenantID(), scope.OrganizationID()).Scan(&live)
	if err != nil {
		return domain.Source{}, false, err
	}
	return item, live && item.State == domain.StateActive, nil
}

func (s *SynchronizationStore) Begin(ctx context.Context, claim synchronization.Claim, interval, full time.Duration) (synchronization.Start, error) {
	var (
		start    synchronization.Start
		inactive bool
	)
	err := s.write(ctx, claim, "begin synchronization run", func(tx pgx.Tx) error {
		source, active, err := activeSource(ctx, tx, claim.Scope, claim.SourceID)
		if err != nil {
			return err
		}
		manual, err := fence(ctx, tx, claim)
		if err != nil {
			return err
		}
		run := &start.Run
		var version time.Time
		err = tx.QueryRow(ctx, `
			SELECT id, trigger, mode, COALESCE(cursor, ''), COALESCE(change_token, ''), discovered, source_version, items_seen, items_new, items_changed, items_unchanged, items_newly_missed, items_removed
			FROM source_runs WHERE tenant_id = $1 AND organization_id = $2 AND source_id = $3 AND state = 'running'
			FOR UPDATE`, claim.Scope.TenantID(), claim.Scope.OrganizationID(), claim.SourceID).
			Scan(&run.ID, &run.Trigger, &run.Mode, &run.Cursor, &run.ChangeToken, &run.Discovered, &version, &run.Counters.Seen, &run.Counters.New, &run.Counters.Changed,
				&run.Counters.Unchanged, &run.Counters.NewlyMissed, &run.Counters.Removed)
		resumed := err == nil
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if !active {
			inactive = true
			if resumed {
				if _, err := tx.Exec(ctx, `UPDATE source_runs SET state = 'cancelled', cursor = NULL, `+keptChangeToken+`, ended_at = now(), heartbeat_at = now() WHERE id = $1`, run.ID); err != nil {
					return err
				}
			}
			_, err := tx.Exec(ctx, `
				UPDATE source_schedules SET lease_token = NULL, lease_expires_at = NULL, next_due_at = now() + make_interval(secs => $2)
				WHERE source_id = $1`, claim.SourceID, interval.Seconds())
			return err
		}
		switch {
		case resumed && !version.Equal(source.UpdatedAt):
			// The source changed while the run walked it: the discovery
			// restarts with the new configuration, and so does a run of
			// changes, whose token belongs to the previous one.
			run.Mode, run.Cursor, run.ChangeToken, run.Discovered, run.Counters = synchronization.ModeDiscovery, "", "", false, synchronization.Counters{}
			if _, err := tx.Exec(ctx, `
				UPDATE source_runs SET mode = 'discovery', change_token = NULL, discovered_at = NULL, cursor = NULL, discovered = false, source_version = $2, items_seen = 0, items_new = 0, items_changed = 0,
					items_unchanged = 0, items_newly_missed = 0, items_removed = 0
				WHERE id = $1`, run.ID, source.UpdatedAt); err != nil {
				return err
			}
		case !resumed:
			*run = synchronization.Run{Trigger: synchronization.TriggerScheduled, Mode: synchronization.ModeDiscovery}
			if manual {
				run.Trigger = synchronization.TriggerManual
			}
			// The latest ended run tells where the changes resume: its
			// token, when it read the same version of the source and the
			// complete discovery it follows is recent enough.
			var discoveredAt *time.Time
			err := tx.QueryRow(ctx, `
				SELECT change_token, discovered_at FROM (
					SELECT change_token, discovered_at, source_version FROM source_runs
					WHERE tenant_id = $1 AND organization_id = $2 AND source_id = $3 AND state <> 'running'
					ORDER BY started_at DESC, id DESC LIMIT 1) latest
				WHERE change_token IS NOT NULL AND source_version = $4 AND discovered_at > now() - make_interval(secs => $5)`,
				claim.Scope.TenantID(), claim.Scope.OrganizationID(), claim.SourceID, source.UpdatedAt, full.Seconds()).Scan(&run.ChangeToken, &discoveredAt)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			if err == nil {
				run.Mode = synchronization.ModeChanges
			}
			if err := tx.QueryRow(ctx, `
				INSERT INTO source_runs (tenant_id, organization_id, source_id, trigger, state, source_version, mode, change_token, discovered_at)
				VALUES ($1, $2, $3, $4, 'running', $5, $6, NULLIF($7, ''), $8) RETURNING id`,
				claim.Scope.TenantID(), claim.Scope.OrganizationID(), claim.SourceID, string(run.Trigger), source.UpdatedAt,
				string(run.Mode), run.ChangeToken, discoveredAt).Scan(&run.ID); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE source_schedules SET manual = false WHERE source_id = $1`, claim.SourceID); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE source_runs SET heartbeat_at = now() WHERE id = $1`, run.ID); err != nil {
			return err
		}
		start.Source = source
		return renew(ctx, tx, claim)
	})
	if err != nil {
		return synchronization.Start{}, err
	}
	if inactive {
		return synchronization.Start{}, synchronization.ErrInactive
	}
	return start, nil
}

func (s *SynchronizationStore) Commit(ctx context.Context, claim synchronization.Claim, page synchronization.Page) error {
	if len(page.Entries) > 0 {
		if err := catalog.ValidatePage(page.Entries); err != nil {
			return err
		}
	}
	if len(page.Next) > synchronization.MaxCursorBytes {
		return errors.New("commit synchronization page: the cursor is too long")
	}
	if len(page.ChangeToken) > synchronization.MaxChangeTokenBytes || (page.ChangeToken != "" && page.Next != "") {
		return errors.New("commit synchronization page: a change token ends a discovery, in at most 8192 bytes")
	}
	return s.write(ctx, claim, "commit synchronization page", func(tx pgx.Tx) error {
		source, active, err := activeSource(ctx, tx, claim.Scope, claim.SourceID)
		if err != nil {
			return err
		}
		if _, err := fence(ctx, tx, claim); err != nil {
			return err
		}
		if !active {
			return synchronization.ErrInactive
		}
		if !source.UpdatedAt.Equal(page.SourceVersion) {
			return synchronization.ErrSourceChanged
		}
		c := page.Counters
		tag, err := tx.Exec(ctx, `
			UPDATE source_runs SET cursor = NULLIF($5, ''), heartbeat_at = now(),
				items_seen = items_seen + $6, items_new = items_new + $7, items_changed = items_changed + $8,
				items_unchanged = items_unchanged + $9, items_newly_missed = items_newly_missed + $10, items_removed = items_removed + $11
			WHERE tenant_id = $1 AND organization_id = $2 AND source_id = $3 AND id = $4 AND state = 'running' AND mode = 'discovery'`,
			claim.Scope.TenantID(), claim.Scope.OrganizationID(), claim.SourceID, page.RunID, page.Next,
			c.Seen, c.New, c.Changed, c.Unchanged, c.NewlyMissed, c.Removed)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return synchronization.ErrLeaseLost
		}
		if len(page.Entries) > 0 {
			if _, err := recordCatalogPage(ctx, tx, claim.Scope, claim.SourceID, page.RunID, page.Entries, page.Changed); err != nil {
				return err
			}
		}
		if page.Next == "" {
			// The run walked its whole discovery: a resumed run sweeps. The
			// change token it reported is kept from now on.
			if _, err := tx.Exec(ctx, `
				UPDATE source_runs SET discovered = true, change_token = NULLIF($2, ''), discovered_at = CASE WHEN $2 = '' THEN NULL ELSE now() END
				WHERE id = $1`, page.RunID, page.ChangeToken); err != nil {
				return err
			}
		}
		return renew(ctx, tx, claim)
	})
}

// sweepable runs a sweep step of a discovered run under its lease. With
// current, it also makes the checks Commit makes: an active source, at the
// version its discovery walked.
func (s *SynchronizationStore) sweepable(ctx context.Context, claim synchronization.Claim, sweep synchronization.Sweep, current bool, operation string, write func(pgx.Tx) error) error {
	return s.write(ctx, claim, operation, func(tx pgx.Tx) error {
		if current {
			source, active, err := activeSource(ctx, tx, claim.Scope, claim.SourceID)
			if err != nil {
				return err
			}
			if !active {
				return synchronization.ErrInactive
			}
			if !source.UpdatedAt.Equal(sweep.SourceVersion) {
				return synchronization.ErrSourceChanged
			}
		}
		if _, err := fence(ctx, tx, claim); err != nil {
			return err
		}
		var discovered bool
		err := tx.QueryRow(ctx, `SELECT discovered FROM source_runs WHERE tenant_id = $1 AND organization_id = $2 AND source_id = $3 AND id = $4 AND state = 'running' FOR UPDATE`,
			claim.Scope.TenantID(), claim.Scope.OrganizationID(), claim.SourceID, sweep.RunID).Scan(&discovered)
		if errors.Is(err, pgx.ErrNoRows) {
			return synchronization.ErrLeaseLost
		}
		if err != nil {
			return err
		}
		if !discovered {
			return errors.New("the run has not walked its whole discovery")
		}
		return write(tx)
	})
}

// removableEntries are the entries of a source an earlier complete discovery
// missed and the run did not see.
const removableEntries = `tenant_id = $1 AND organization_id = $2 AND source_id = $3 AND missed AND last_seen_run_id <> $4`

// Removable makes every check of Commit before the worker deletes any index
// content: nothing is removed for a source disabled or edited since its
// discovery. It marks the entries it returns for reprocessing first, in the
// same transaction: if their removal stops after part of their index content
// is gone and the document comes back unchanged, the entry is still
// processed again.
func (s *SynchronizationStore) Removable(ctx context.Context, claim synchronization.Claim, sweep synchronization.Sweep, limit int) ([]string, error) {
	var ids []string
	err := s.sweepable(ctx, claim, sweep, true, "read removable entries", func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			UPDATE catalog_entries SET content_state = CASE WHEN content_state = 'new' THEN 'new' ELSE 'changed' END, updated_at = now()
			WHERE id IN (SELECT id FROM catalog_entries WHERE `+removableEntries+` ORDER BY id LIMIT $5)
			RETURNING id`,
			claim.Scope.TenantID(), claim.Scope.OrganizationID(), claim.SourceID, sweep.RunID, limit)
		if err != nil {
			return err
		}
		if ids, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
			return err
		}
		// Their tasks go before their index content: a fenced write in flight
		// is waited for, and none can start afterwards.
		if err := deleteTasks(ctx, tx, claim.Scope, claim.SourceID, ids); err != nil {
			return err
		}
		return renew(ctx, tx, claim)
	})
	return ids, err
}

// Remove deletes only entries still removable, so a retry after a failure
// neither deletes an entry seen since nor counts one twice. It does not
// refuse a source disabled or edited since Removable: their index content is
// already deleted, and an entry kept without it would never be indexed
// again. A document the edited source still holds comes back as new.
func (s *SynchronizationStore) Remove(ctx context.Context, claim synchronization.Claim, sweep synchronization.Sweep, entryIDs []string) (int, error) {
	var removed int64
	err := s.sweepable(ctx, claim, sweep, false, "remove missed entries", func(tx pgx.Tx) error {
		if err := lockEntries(ctx, tx, claim.Scope, claim.SourceID, entryIDs); err != nil {
			return err
		}
		if err := deleteTasks(ctx, tx, claim.Scope, claim.SourceID, entryIDs); err != nil {
			return err
		}
		// The entries leave their collections with them, as the entries
		// themselves leave, without a fact.
		if _, err := removeCollectionLinks(ctx, tx, claim.Scope.TenantID(), claim.Scope.OrganizationID(), nil,
			`entry_id IN (SELECT id FROM catalog_entries WHERE `+removableEntries+` AND id = ANY($5::uuid[]))`, claim.SourceID, sweep.RunID, entryIDs); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `DELETE FROM catalog_entries WHERE `+removableEntries+` AND id = ANY($5::uuid[])`,
			claim.Scope.TenantID(), claim.Scope.OrganizationID(), claim.SourceID, sweep.RunID, entryIDs)
		if err != nil {
			return err
		}
		removed = tag.RowsAffected()
		if _, err := tx.Exec(ctx, `UPDATE source_runs SET items_removed = items_removed + $2, heartbeat_at = now() WHERE id = $1`, sweep.RunID, removed); err != nil {
			return err
		}
		return renew(ctx, tx, claim)
	})
	return int(removed), err
}

func (s *SynchronizationStore) Complete(ctx context.Context, claim synchronization.Claim, sweep synchronization.Sweep) (int, error) {
	var missed int64
	err := s.sweepable(ctx, claim, sweep, true, "complete synchronization run", func(tx pgx.Tx) error {
		var left bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM catalog_entries WHERE `+removableEntries+`)`,
			claim.Scope.TenantID(), claim.Scope.OrganizationID(), claim.SourceID, sweep.RunID).Scan(&left); err != nil {
			return err
		}
		if left {
			return errors.New("removable entries remain")
		}
		tag, err := tx.Exec(ctx, `
			UPDATE catalog_entries SET missed = true, updated_at = now()
			WHERE tenant_id = $1 AND organization_id = $2 AND source_id = $3 AND NOT missed AND last_seen_run_id <> $4`,
			claim.Scope.TenantID(), claim.Scope.OrganizationID(), claim.SourceID, sweep.RunID)
		if err != nil {
			return err
		}
		missed = tag.RowsAffected()
		if _, err := tx.Exec(ctx, `
			UPDATE source_runs SET state = 'succeeded', ended_at = now(), heartbeat_at = now(), items_newly_missed = $2
			WHERE id = $1`, sweep.RunID, missed); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `
			UPDATE source_schedules SET lease_token = NULL, lease_expires_at = NULL, failures = 0,
				next_due_at = CASE WHEN manual THEN now() ELSE now() + make_interval(secs => $2) END
			WHERE source_id = $1`, claim.SourceID, sweep.Interval.Seconds())
		return err
	})
	return int(missed), err
}

// keptChangeToken is what a run that ends without succeeding keeps of its
// change token: a run of changes keeps the token after its last committed
// page, and a discovery, which did not sweep, keeps none.
const keptChangeToken = `change_token = CASE WHEN mode = 'changes' THEN change_token END, discovered_at = CASE WHEN mode = 'changes' THEN discovered_at END`

// changing runs a write of a run of changes under its lease, after the
// checks Commit makes: an active source, at the version the changes were
// read with.
func (s *SynchronizationStore) changing(ctx context.Context, claim synchronization.Claim, changes synchronization.Changes, operation string, write func(pgx.Tx) error) error {
	return s.write(ctx, claim, operation, func(tx pgx.Tx) error {
		source, active, err := activeSource(ctx, tx, claim.Scope, claim.SourceID)
		if err != nil {
			return err
		}
		if _, err := fence(ctx, tx, claim); err != nil {
			return err
		}
		if !active {
			return synchronization.ErrInactive
		}
		if !source.UpdatedAt.Equal(changes.SourceVersion) {
			return synchronization.ErrSourceChanged
		}
		var running bool
		err = tx.QueryRow(ctx, `SELECT true FROM source_runs WHERE tenant_id = $1 AND organization_id = $2 AND source_id = $3 AND id = $4 AND state = 'running' AND mode = 'changes' FOR UPDATE`,
			claim.Scope.TenantID(), claim.Scope.OrganizationID(), claim.SourceID, changes.RunID).Scan(&running)
		if errors.Is(err, pgx.ErrNoRows) {
			return synchronization.ErrLeaseLost
		}
		if err != nil {
			return err
		}
		return write(tx)
	})
}

// Vanished marks the entries it returns for reprocessing, as Removable
// does: if their removal stops after part of their index content is gone,
// the page of changes is read again and removes them again.
func (s *SynchronizationStore) Vanished(ctx context.Context, claim synchronization.Claim, changes synchronization.Changes, providerIDs []string) ([]string, error) {
	var ids []string
	err := s.changing(ctx, claim, changes, "read vanished entries", func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			UPDATE catalog_entries SET content_state = CASE WHEN content_state = 'new' THEN 'new' ELSE 'changed' END, updated_at = now()
			WHERE tenant_id = $1 AND organization_id = $2 AND source_id = $3 AND provider_id = ANY($4::text[])
			RETURNING id`,
			claim.Scope.TenantID(), claim.Scope.OrganizationID(), claim.SourceID, providerIDs)
		if err != nil {
			return err
		}
		if ids, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
			return err
		}
		slices.Sort(ids)
		if err := deleteTasks(ctx, tx, claim.Scope, claim.SourceID, ids); err != nil {
			return err
		}
		return renew(ctx, tx, claim)
	})
	return ids, err
}

func (s *SynchronizationStore) CommitChanges(ctx context.Context, claim synchronization.Claim, changes synchronization.Changes) (int, error) {
	if len(changes.Entries) > 0 {
		if err := catalog.ValidatePage(changes.Entries); err != nil {
			return 0, err
		}
	}
	if changes.Token == "" || len(changes.Token) > synchronization.MaxChangeTokenBytes {
		return 0, errors.New("commit synchronization changes: the change token is missing or too long")
	}
	var removed int64
	err := s.changing(ctx, claim, changes, "commit synchronization changes", func(tx pgx.Tx) error {
		// An entry the page both removes and reports is written after its
		// removal, as new.
		if len(changes.Removed) > 0 {
			if err := lockEntries(ctx, tx, claim.Scope, claim.SourceID, changes.Removed); err != nil {
				return err
			}
			if err := deleteTasks(ctx, tx, claim.Scope, claim.SourceID, changes.Removed); err != nil {
				return err
			}
			// The entries leave their collections with them, without a fact.
			if _, err := removeCollectionLinks(ctx, tx, claim.Scope.TenantID(), claim.Scope.OrganizationID(), nil,
				`entry_id IN (SELECT id FROM catalog_entries WHERE tenant_id = $1 AND organization_id = $2 AND source_id = $3 AND id = ANY($4::uuid[]))`, claim.SourceID, changes.Removed); err != nil {
				return err
			}
			tag, err := tx.Exec(ctx, `DELETE FROM catalog_entries WHERE tenant_id = $1 AND organization_id = $2 AND source_id = $3 AND id = ANY($4::uuid[])`,
				claim.Scope.TenantID(), claim.Scope.OrganizationID(), claim.SourceID, changes.Removed)
			if err != nil {
				return err
			}
			removed = tag.RowsAffected()
		}
		if len(changes.Entries) > 0 {
			if _, err := recordCatalogPage(ctx, tx, claim.Scope, claim.SourceID, changes.RunID, changes.Entries, changes.Changed); err != nil {
				return err
			}
		}
		c := changes.Counters
		if _, err := tx.Exec(ctx, `
			UPDATE source_runs SET change_token = $2, heartbeat_at = now(),
				items_seen = items_seen + $3, items_new = items_new + $4, items_changed = items_changed + $5,
				items_unchanged = items_unchanged + $6, items_removed = items_removed + $7
			WHERE id = $1`, changes.RunID, changes.Token, c.Seen, c.New, c.Changed, c.Unchanged, removed); err != nil {
			return err
		}
		if !changes.Last {
			return renew(ctx, tx, claim)
		}
		if _, err := tx.Exec(ctx, `UPDATE source_runs SET state = 'succeeded', ended_at = now() WHERE id = $1`, changes.RunID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
			UPDATE source_schedules SET lease_token = NULL, lease_expires_at = NULL, failures = 0,
				next_due_at = CASE WHEN manual THEN now() ELSE now() + make_interval(secs => $2) END
			WHERE source_id = $1`, claim.SourceID, changes.Interval.Seconds())
		return err
	})
	return int(removed), err
}

func (s *SynchronizationStore) Restart(ctx context.Context, claim synchronization.Claim, runID string) error {
	return s.write(ctx, claim, "restart synchronization run", func(tx pgx.Tx) error {
		if _, err := fence(ctx, tx, claim); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `
			UPDATE source_runs SET mode = 'discovery', change_token = NULL, discovered_at = NULL, cursor = NULL, discovered = false, heartbeat_at = now(),
				items_seen = 0, items_new = 0, items_changed = 0, items_unchanged = 0, items_newly_missed = 0, items_removed = 0
			WHERE tenant_id = $1 AND organization_id = $2 AND source_id = $3 AND id = $4 AND state = 'running'`,
			claim.Scope.TenantID(), claim.Scope.OrganizationID(), claim.SourceID, runID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return synchronization.ErrLeaseLost
		}
		return renew(ctx, tx, claim)
	})
}

// Fail checks the source as Commit does, so that a source disabled or an
// owner suspended during a page that failed ends its run cancelled.
func (s *SynchronizationStore) Fail(ctx context.Context, claim synchronization.Claim, failure synchronization.Failure) error {
	if !slices.Contains(synchronization.Reasons(), failure.Reason) {
		return errors.New("fail synchronization run: unknown reason")
	}
	inactive := false
	err := s.write(ctx, claim, "fail synchronization run", func(tx pgx.Tx) error {
		_, active, err := activeSource(ctx, tx, claim.Scope, claim.SourceID)
		if err != nil {
			return err
		}
		if _, err := fence(ctx, tx, claim); err != nil {
			return err
		}
		state, reason, delay := "failed", string(failure.Reason), failure.Delay
		if !active {
			inactive, state, reason, delay = true, "cancelled", "", failure.Interval
		}
		tag, err := tx.Exec(ctx, `
			UPDATE source_runs SET state = $5, reason = NULLIF($6, ''), cursor = NULL, `+keptChangeToken+`, ended_at = now(), heartbeat_at = now()
			WHERE tenant_id = $1 AND organization_id = $2 AND source_id = $3 AND id = $4 AND state = 'running'`,
			claim.Scope.TenantID(), claim.Scope.OrganizationID(), claim.SourceID, failure.RunID, state, reason)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return synchronization.ErrLeaseLost
		}
		_, err = tx.Exec(ctx, `
			UPDATE source_schedules SET lease_token = NULL, lease_expires_at = NULL,
				failures = failures + CASE WHEN $2 THEN 0 ELSE 1 END,
				next_due_at = CASE WHEN manual THEN now() ELSE now() + make_interval(secs => $3) END
			WHERE source_id = $1`, claim.SourceID, inactive, delay.Seconds())
		return err
	})
	if err == nil && inactive {
		return synchronization.ErrInactive
	}
	return err
}

// Release needs no tenant context: it writes the schedule row only, which
// also lets it give back the lease of a deleted owner.
func (s *SynchronizationStore) Release(ctx context.Context, claim synchronization.Claim, delay time.Duration, failed bool) error {
	tag, err := s.pool.Exec(ctx, `
		UPDATE source_schedules SET lease_token = NULL, lease_expires_at = NULL,
			failures = failures + CASE WHEN $3 THEN 1 ELSE 0 END,
			next_due_at = CASE WHEN manual THEN now() ELSE now() + make_interval(secs => $4) END
		WHERE source_id = $1 AND lease_token = $2`, claim.SourceID, claim.Token, failed, delay.Seconds())
	if err != nil {
		return fmt.Errorf("release synchronization lease: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return synchronization.ErrLeaseLost
	}
	return nil
}

// Leftovers reads the entries of a removed source. CatalogStore refuses
// them, since it requires the source: the cleanup is their only reader.
func (s *SynchronizationStore) Leftovers(ctx context.Context, claim synchronization.Claim, limit int) ([]string, error) {
	var ids []string
	err := s.write(ctx, claim, "read source leftovers", func(tx pgx.Tx) error {
		if _, err := fence(ctx, tx, claim); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT id FROM catalog_entries WHERE tenant_id = $1 AND organization_id = $2 AND source_id = $3 ORDER BY id LIMIT $4`,
			claim.Scope.TenantID(), claim.Scope.OrganizationID(), claim.SourceID, limit)
		if err != nil {
			return err
		}
		if ids, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
			return err
		}
		return renew(ctx, tx, claim)
	})
	return ids, err
}

func (s *SynchronizationStore) Forget(ctx context.Context, claim synchronization.Claim, entryIDs []string) error {
	return s.write(ctx, claim, "delete source leftovers", func(tx pgx.Tx) error {
		if _, err := fence(ctx, tx, claim); err != nil {
			return err
		}
		if err := lockEntries(ctx, tx, claim.Scope, claim.SourceID, entryIDs); err != nil {
			return err
		}
		if err := deleteTasks(ctx, tx, claim.Scope, claim.SourceID, entryIDs); err != nil {
			return err
		}
		// The removal of the source took their links already; any left would
		// hold the entries back.
		if _, err := removeCollectionLinks(ctx, tx, claim.Scope.TenantID(), claim.Scope.OrganizationID(), nil,
			`entry_id IN (SELECT id FROM catalog_entries WHERE tenant_id = $1 AND organization_id = $2 AND source_id = $3 AND id = ANY($4::uuid[]))`, claim.SourceID, entryIDs); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM catalog_entries WHERE tenant_id = $1 AND organization_id = $2 AND source_id = $3 AND id = ANY($4::uuid[])`,
			claim.Scope.TenantID(), claim.Scope.OrganizationID(), claim.SourceID, entryIDs); err != nil {
			return err
		}
		return renew(ctx, tx, claim)
	})
}

func (s *SynchronizationStore) Close(ctx context.Context, claim synchronization.Claim) error {
	return s.write(ctx, claim, "close source cleanup", func(tx pgx.Tx) error {
		if _, err := fence(ctx, tx, claim); err != nil {
			return err
		}
		var left bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM catalog_entries WHERE tenant_id = $1 AND organization_id = $2 AND source_id = $3)`,
			claim.Scope.TenantID(), claim.Scope.OrganizationID(), claim.SourceID).Scan(&left); err != nil {
			return err
		}
		if left {
			return errors.New("entries are left")
		}
		_, err := tx.Exec(ctx, `DELETE FROM source_schedules WHERE source_id = $1`, claim.SourceID)
		return err
	})
}

// pruneBatch bounds the runs one prune statement deletes.
const pruneBatch = 1000

// Prune deletes the ended runs of each tenant that holds a schedule, one
// bounded batch per transaction. A source that has runs has a schedule: its
// removal deletes both.
func (s *SynchronizationStore) Prune(ctx context.Context, endedBefore time.Time) (int, error) {
	rows, err := s.pool.Query(ctx, `SELECT DISTINCT tenant_id FROM source_schedules`)
	if err != nil {
		return 0, fmt.Errorf("list synchronized tenants: %w", err)
	}
	tenants, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return 0, fmt.Errorf("list synchronized tenants: %w", err)
	}
	total := 0
	for _, tenantID := range tenants {
		for {
			var deleted int64
			err := withTenant(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
				tag, err := tx.Exec(ctx, `
					DELETE FROM source_runs WHERE id IN (
						SELECT id FROM source_runs WHERE tenant_id = $1 AND ended_at < $2 ORDER BY ended_at LIMIT $3)`,
					tenantID, endedBefore, pruneBatch)
				deleted = tag.RowsAffected()
				return err
			})
			if err != nil {
				return total, fmt.Errorf("prune synchronization runs: %w", err)
			}
			total += int(deleted)
			if deleted < pruneBatch {
				break
			}
		}
	}
	return total, nil
}

// Trigger makes a source due now. It locks the source row as a catalog write
// does, so that a trigger never lands after a removal, and refuses a source
// that is disabled or whose owner is suspended with ErrInactive.
func (s *SynchronizationStore) Trigger(ctx context.Context, scope domain.Scope, sourceID string) error {
	err := withTenant(ctx, s.pool, scope.TenantID(), func(tx pgx.Tx) error {
		if err := RequireLiveResource(ctx, tx, "organization", scope.TenantID(), scope.OrganizationID()); err != nil {
			return err
		}
		_, active, err := activeSource(ctx, tx, scope, sourceID)
		if err != nil {
			return err
		}
		if !active {
			return synchronization.ErrInactive
		}
		_, err = tx.Exec(ctx, `
			INSERT INTO source_schedules (source_id, tenant_id, organization_id, manual) VALUES ($1, $2, $3, true)
			ON CONFLICT (source_id) DO UPDATE SET manual = true, next_due_at = now()`,
			sourceID, scope.TenantID(), scope.OrganizationID())
		return err
	})
	return synchronizationError(err, "trigger synchronization")
}

var _ synchronization.Runs = (*SynchronizationStore)(nil)

// runColumns read a run without its cursor.
const runColumns = `id, source_id, trigger, mode, state, COALESCE(reason, ''), items_seen, items_new, items_changed, items_unchanged,
	items_newly_missed, items_removed, started_at, heartbeat_at, ended_at`

func scanRun(row pgx.Row) (synchronization.RunRecord, error) {
	var (
		run   synchronization.RunRecord
		ended *time.Time
	)
	c := &run.Counters
	err := row.Scan(&run.ID, &run.SourceID, &run.Trigger, &run.Mode, &run.State, &run.Reason, &c.Seen, &c.New, &c.Changed, &c.Unchanged,
		&c.NewlyMissed, &c.Removed, &run.StartedAt, &run.HeartbeatAt, &ended)
	if ended != nil {
		run.EndedAt = *ended
	}
	return run, err
}

// readRuns reads the history of a source in one read-only snapshot that
// also proves the source, as the catalog reads do.
func (s *SynchronizationStore) readRuns(ctx context.Context, scope domain.Scope, sourceID, operation string, read func(pgx.Tx) error) error {
	options := pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}
	err := withTenantTx(ctx, s.pool, options, scope.TenantID(), func(tx pgx.Tx) error {
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM sources WHERE tenant_id=$1 AND organization_id=$2 AND id=$3)`,
			scope.TenantID(), scope.OrganizationID(), sourceID).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return domain.ErrNotFound
		}
		return read(tx)
	})
	if errors.Is(err, catalog.ErrStaleCursor) {
		return err
	}
	return synchronizationError(err, operation)
}

// ListRuns pages the runs of a source, the latest first, by start time then
// UUID. The cursor is the UUID of the last run of the previous page; a run
// pruned since is a stale cursor rather than a page that skips runs.
func (s *SynchronizationStore) ListRuns(ctx context.Context, scope domain.Scope, sourceID string, request synchronization.RunListRequest) (synchronization.RunPage, error) {
	if err := validateCatalogScope(scope, sourceID); err != nil {
		return synchronization.RunPage{}, err
	}
	if err := request.Validate(); err != nil {
		return synchronization.RunPage{}, err
	}
	var page synchronization.RunPage
	err := s.readRuns(ctx, scope, sourceID, "list synchronization runs", func(tx pgx.Tx) error {
		query := `SELECT ` + runColumns + ` FROM source_runs WHERE tenant_id = $1 AND organization_id = $2 AND source_id = $3`
		args := []any{scope.TenantID(), scope.OrganizationID(), sourceID}
		if request.After != "" {
			var started time.Time
			err := tx.QueryRow(ctx, `SELECT started_at FROM source_runs WHERE tenant_id = $1 AND organization_id = $2 AND source_id = $3 AND id = $4`,
				scope.TenantID(), scope.OrganizationID(), sourceID, request.After).Scan(&started)
			if errors.Is(err, pgx.ErrNoRows) {
				return catalog.ErrStaleCursor
			}
			if err != nil {
				return err
			}
			query += ` AND (started_at, id) < ($4, $5::uuid)`
			args = append(args, started, request.After)
		}
		args = append(args, request.Limit+1)
		query += ` ORDER BY started_at DESC, id DESC LIMIT $` + strconv.Itoa(len(args))
		rows, err := tx.Query(ctx, query, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			run, err := scanRun(rows)
			if err != nil {
				return err
			}
			page.Runs = append(page.Runs, run)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if len(page.Runs) > request.Limit {
			page.Runs = page.Runs[:request.Limit]
			page.Next = page.Runs[request.Limit-1].ID
		}
		return nil
	})
	if err != nil {
		return synchronization.RunPage{}, err
	}
	return page, nil
}

func (s *SynchronizationStore) Run(ctx context.Context, scope domain.Scope, sourceID, runID string) (synchronization.RunRecord, error) {
	if err := validateCatalogScope(scope, sourceID); err != nil {
		return synchronization.RunRecord{}, err
	}
	if domain.ValidateID(runID) != nil {
		return synchronization.RunRecord{}, domain.ErrNotFound
	}
	var run synchronization.RunRecord
	err := s.readRuns(ctx, scope, sourceID, "read synchronization run", func(tx pgx.Tx) error {
		var err error
		run, err = scanRun(tx.QueryRow(ctx, `SELECT `+runColumns+` FROM source_runs WHERE tenant_id = $1 AND organization_id = $2 AND source_id = $3 AND id = $4`,
			scope.TenantID(), scope.OrganizationID(), sourceID, runID))
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.ErrNotFound
		}
		return err
	})
	if err != nil {
		return synchronization.RunRecord{}, err
	}
	return run, nil
}
