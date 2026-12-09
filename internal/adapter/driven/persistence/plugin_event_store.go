package persistence

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/beewii/rag/internal/core/plugins/domain"
	"github.com/beewii/rag/internal/core/plugins/port/driven"
)

// maxPluginEventFailures is how many failed events the store keeps per
// plugin, the latest ones.
const maxPluginEventFailures = 100

// PluginEventStore keeps the position of each subscribed plugin in the
// change feed, which it reads through next_plugin_event only: the
// application role reads no publication row itself.
type PluginEventStore struct {
	pool *pgxpool.Pool
}

var _ driven.EventStore = (*PluginEventStore)(nil)

func NewPluginEventStore(pool *pgxpool.Pool) *PluginEventStore {
	return &PluginEventStore{pool: pool}
}

// Subscribe places a new plugin at the horizon settled just before, so a
// writer still in flight is not skipped; an existing position stays.
func (s *PluginEventStore) Subscribe(ctx context.Context, plugin string) error {
	horizon, err := NewChangeStore(s.pool).CaptureChangePosition(ctx)
	if err != nil {
		return err
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO plugin_event_cursors (plugin_name, sequence) VALUES ($1, $2) ON CONFLICT DO NOTHING`, plugin, horizon); err != nil {
		return fmt.Errorf("subscribe plugin to events: %w", err)
	}
	return nil
}

// Claim locks the position of plugin, skipping one another replica holds,
// and leases its next event before any call, in a committed transaction.
func (s *PluginEventStore) Claim(ctx context.Context, plugin string, eventTypes []string, lease time.Duration) (domain.EventClaim, bool, error) {
	if _, err := NewChangeStore(s.pool).CaptureChangePosition(ctx); err != nil {
		return domain.EventClaim{}, false, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return domain.EventClaim{}, false, fmt.Errorf("begin plugin event claim: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var position int64
	var pending *int64
	var attempts int
	err = tx.QueryRow(ctx, `SELECT sequence, pending_sequence, attempts FROM plugin_event_cursors
		WHERE plugin_name = $1 AND available_at <= clock_timestamp() AND (lease_until IS NULL OR lease_until <= clock_timestamp())
		FOR UPDATE SKIP LOCKED`, plugin).Scan(&position, &pending, &attempts)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.EventClaim{}, false, nil
	}
	if err != nil {
		return domain.EventClaim{}, false, fmt.Errorf("lock plugin event cursor: %w", err)
	}
	var horizon, floor int64
	var sequence *int64
	var id, tenantID, eventType, resourceType, etag *string
	var key []byte
	var occurredAt *time.Time
	if err := tx.QueryRow(ctx, `SELECT horizon, retention_floor, sequence, id::text, tenant_id::text, event_type, resource_type, resource_key, etag, occurred_at
		FROM next_plugin_event($1, $2)`, position, eventTypes).Scan(&horizon, &floor, &sequence, &id, &tenantID, &eventType, &resourceType, &key, &etag, &occurredAt); err != nil {
		return domain.EventClaim{}, false, fmt.Errorf("read next plugin event: %w", err)
	}
	// Retention pruned events the plugin had not received yet.
	lost := position < floor
	if sequence == nil {
		_, err = tx.Exec(ctx, `UPDATE plugin_event_cursors SET sequence = GREATEST(sequence, $2), pending_sequence = NULL, attempts = 0, last_error = NULL,
			history_lost_at = CASE WHEN $3 THEN clock_timestamp() ELSE history_lost_at END, updated_at = clock_timestamp()
			WHERE plugin_name = $1`, plugin, horizon, lost)
		if err != nil {
			return domain.EventClaim{}, false, fmt.Errorf("advance plugin event cursor: %w", err)
		}
		return domain.EventClaim{}, false, commitPluginEvents(ctx, tx)
	}
	if pending == nil || *pending != *sequence {
		attempts = 0
	}
	var leaseID string
	err = tx.QueryRow(ctx, `UPDATE plugin_event_cursors SET pending_sequence = $2, attempts = $3, lease_id = gen_random_uuid(),
		lease_until = clock_timestamp() + $4 * interval '1 microsecond',
		history_lost_at = CASE WHEN $5 THEN clock_timestamp() ELSE history_lost_at END, updated_at = clock_timestamp()
		WHERE plugin_name = $1 RETURNING lease_id::text`, plugin, *sequence, attempts, lease.Microseconds(), lost).Scan(&leaseID)
	if err != nil {
		return domain.EventClaim{}, false, fmt.Errorf("lease plugin event: %w", err)
	}
	if err := commitPluginEvents(ctx, tx); err != nil {
		return domain.EventClaim{}, false, err
	}
	return domain.EventClaim{Plugin: plugin, Lease: leaseID, Attempts: attempts, Event: domain.Event{
		ID: *id, Sequence: *sequence, Type: *eventType, TenantID: *tenantID, ResourceType: *resourceType,
		ResourceKey: json.RawMessage(key), ETag: *etag, OccurredAt: occurredAt.UTC(),
	}}, true, nil
}

func (s *PluginEventStore) Complete(ctx context.Context, claim domain.EventClaim, delivered bool) error {
	return s.fenced(ctx, claim, `UPDATE plugin_event_cursors SET sequence = $3, pending_sequence = NULL, attempts = 0, lease_id = NULL, lease_until = NULL,
		available_at = clock_timestamp(), last_error = NULL, last_delivered_at = CASE WHEN $4 THEN clock_timestamp() ELSE last_delivered_at END,
		updated_at = clock_timestamp() WHERE plugin_name = $1 AND lease_id = $2`, claim.Event.Sequence, delivered)
}

func (s *PluginEventStore) Retry(ctx context.Context, claim domain.EventClaim, failure domain.Failure, delay time.Duration) error {
	return s.fenced(ctx, claim, `UPDATE plugin_event_cursors SET attempts = attempts + 1, last_error = $3, lease_id = NULL, lease_until = NULL,
		available_at = clock_timestamp() + $4 * interval '1 microsecond', updated_at = clock_timestamp()
		WHERE plugin_name = $1 AND lease_id = $2`, string(failure), delay.Microseconds())
}

func (s *PluginEventStore) Release(ctx context.Context, claim domain.EventClaim, delay time.Duration) error {
	return s.fenced(ctx, claim, `UPDATE plugin_event_cursors SET lease_id = NULL, lease_until = NULL,
		available_at = clock_timestamp() + $3 * interval '1 microsecond', updated_at = clock_timestamp()
		WHERE plugin_name = $1 AND lease_id = $2`, delay.Microseconds())
}

// Fail records the event among the last failures of the plugin and moves
// past it, in one transaction.
func (s *PluginEventStore) Fail(ctx context.Context, claim domain.EventClaim, failure domain.Failure) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin plugin event failure: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	tag, err := tx.Exec(ctx, `UPDATE plugin_event_cursors SET sequence = $3, pending_sequence = NULL, attempts = 0, lease_id = NULL, lease_until = NULL,
		available_at = clock_timestamp(), last_error = $4, updated_at = clock_timestamp() WHERE plugin_name = $1 AND lease_id = $2`,
		claim.Plugin, claim.Lease, claim.Event.Sequence, string(failure))
	if err != nil {
		return fmt.Errorf("move past failed plugin event: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return domain.ErrLeaseLost
	}
	if _, err := tx.Exec(ctx, `INSERT INTO plugin_event_failures (plugin_name, sequence, event_id, event_type, attempts, reason)
		VALUES ($1, $2, $3, $4, $5, $6) ON CONFLICT DO NOTHING`, claim.Plugin, claim.Event.Sequence, claim.Event.ID, claim.Event.Type, claim.Attempts+1, string(failure)); err != nil {
		return fmt.Errorf("record failed plugin event: %w", err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM plugin_event_failures WHERE plugin_name = $1 AND sequence < (
		SELECT sequence FROM plugin_event_failures WHERE plugin_name = $1 ORDER BY sequence DESC OFFSET $2 LIMIT 1)`, claim.Plugin, maxPluginEventFailures-1); err != nil {
		return fmt.Errorf("prune failed plugin events: %w", err)
	}
	return commitPluginEvents(ctx, tx)
}

func (s *PluginEventStore) Statuses(ctx context.Context) ([]domain.EventStatus, error) {
	rows, err := s.pool.Query(ctx, `SELECT c.plugin_name, c.sequence, COALESCE(c.pending_sequence, 0), c.attempts, c.available_at, COALESCE(c.last_error, ''),
		c.last_delivered_at, c.history_lost_at, count(f.sequence), max(f.failed_at)
		FROM plugin_event_cursors c LEFT JOIN plugin_event_failures f ON f.plugin_name = c.plugin_name
		GROUP BY c.plugin_name ORDER BY c.plugin_name`)
	if err != nil {
		return nil, fmt.Errorf("read plugin event statuses: %w", err)
	}
	defer rows.Close()
	statuses := []domain.EventStatus{}
	for rows.Next() {
		var status domain.EventStatus
		var lastError string
		if err := rows.Scan(&status.Plugin, &status.Sequence, &status.PendingSequence, &status.Attempts, &status.NextAttemptAt, &lastError,
			&status.LastDeliveredAt, &status.HistoryLostAt, &status.Failures, &status.LastFailureAt); err != nil {
			return nil, fmt.Errorf("scan plugin event status: %w", err)
		}
		status.LastError = domain.Failure(lastError)
		statuses = append(statuses, status)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read plugin event statuses: %w", err)
	}
	return statuses, nil
}

// fenced runs an outcome update that holds only under the lease of claim.
func (s *PluginEventStore) fenced(ctx context.Context, claim domain.EventClaim, statement string, args ...any) error {
	tag, err := s.pool.Exec(ctx, statement, append([]any{claim.Plugin, claim.Lease}, args...)...)
	if err != nil {
		return fmt.Errorf("record plugin event outcome: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return domain.ErrLeaseLost
	}
	return nil
}

func commitPluginEvents(ctx context.Context, tx pgx.Tx) error {
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit plugin event cursor: %w", err)
	}
	return nil
}
