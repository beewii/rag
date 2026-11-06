package persistence

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	core "github.com/kvitrvn/go-saas/internal/core/webhook"
)

type WebhookStore struct{ pool *pgxpool.Pool }

func NewWebhookStore(pool *pgxpool.Pool) *WebhookStore { return &WebhookStore{pool: pool} }

func (s *WebhookStore) Ensure(ctx context.Context, sub core.Subscription, secrets []string, condition *core.Condition) (core.Subscription, error) {
	if _, err := NewChangeStore(s.pool).CaptureChangePosition(ctx); err != nil {
		return core.Subscription{}, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return core.Subscription{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if condition != nil {
		var version time.Time
		err = tx.QueryRow(ctx, `SELECT updated_at FROM webhook_subscriptions WHERE id=$1 FOR UPDATE`, sub.ID).Scan(&version)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && !condition.Any && !slices.Contains(condition.UpdatedAtMicros, version.UnixMicro())) {
			return core.Subscription{}, core.ErrPrecondition
		}
		if err != nil {
			return core.Subscription{}, fmt.Errorf("check webhook version: %w", err)
		}
	}
	err = tx.QueryRow(ctx, `INSERT INTO webhook_subscriptions(id,url,status,secrets,last_sequence)
 VALUES($1,$2,$3,$4,(SELECT horizon FROM change_publication_state WHERE singleton))
 ON CONFLICT(id) DO UPDATE SET url=EXCLUDED.url,status=EXCLUDED.status,secrets=EXCLUDED.secrets,
 updated_at=CASE WHEN (webhook_subscriptions.url,webhook_subscriptions.status) IS DISTINCT FROM (EXCLUDED.url,EXCLUDED.status) THEN clock_timestamp() ELSE webhook_subscriptions.updated_at END,
 generation=webhook_subscriptions.generation+CASE WHEN (webhook_subscriptions.url,webhook_subscriptions.status,webhook_subscriptions.secrets) IS DISTINCT FROM (EXCLUDED.url,EXCLUDED.status,EXCLUDED.secrets) THEN 1 ELSE 0 END
 RETURNING updated_at`, sub.ID, sub.URL, sub.Status, secrets).Scan(&sub.UpdatedAt)
	if err != nil {
		return core.Subscription{}, fmt.Errorf("ensure webhook subscription: %w", err)
	}
	if err = tx.Commit(ctx); err != nil {
		return core.Subscription{}, err
	}
	return sub, nil
}
func (s *WebhookStore) Read(ctx context.Context, id string) (core.Subscription, error) {
	var sub core.Subscription
	err := s.pool.QueryRow(ctx, `SELECT id,url,status,updated_at FROM webhook_subscriptions WHERE id=$1`, id).Scan(&sub.ID, &sub.URL, &sub.Status, &sub.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return sub, core.ErrNotFound
	}
	return sub, err
}
func (s *WebhookStore) List(ctx context.Context, after string, limit int) ([]core.Subscription, error) {
	rows, err := s.pool.Query(ctx, `SELECT id,url,status,updated_at FROM webhook_subscriptions WHERE ($1='' OR id>NULLIF($1,'')::uuid) ORDER BY id LIMIT $2`, after, limit+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	subs := make([]core.Subscription, 0)
	for rows.Next() {
		var sub core.Subscription
		if err := rows.Scan(&sub.ID, &sub.URL, &sub.Status, &sub.UpdatedAt); err != nil {
			return nil, err
		}
		subs = append(subs, sub)
	}
	return subs, rows.Err()
}
func (s *WebhookStore) Status(ctx context.Context, id string) (core.Status, error) {
	var status core.Status
	err := s.pool.QueryRow(ctx, `SELECT s.last_sequence,s.history_lost_at,s.last_delivered_at,
 (SELECT count(*) FROM webhook_deliveries d WHERE d.subscription_id=s.id AND d.status IN ('pending','processing')),
 (SELECT count(*) FROM webhook_deliveries d WHERE d.subscription_id=s.id AND d.status='failed'),
 (SELECT min(event_at) FROM webhook_deliveries d WHERE d.subscription_id=s.id AND d.status IN ('pending','processing')),
 (SELECT count(*) FROM change_publication p WHERE p.sequence>s.last_sequence AND p.sequence<=(SELECT horizon FROM change_publication_state WHERE singleton)),
 (SELECT min(occurred_at) FROM change_publication p WHERE p.sequence>s.last_sequence AND p.sequence<=(SELECT horizon FROM change_publication_state WHERE singleton))
 FROM webhook_subscriptions s WHERE s.id=$1`, id).Scan(&status.Position, &status.HistoryLostAt, &status.LastDeliveredAt, &status.Pending, &status.Failed, &status.OldestPendingAt, &status.Unqueued, &status.OldestUnqueuedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return status, core.ErrNotFound
	}
	return status, err
}

func (s *WebhookStore) Enqueue(ctx context.Context) (bool, error) {
	if _, err := NewChangeStore(s.pool).CaptureChangePosition(ctx); err != nil {
		return false, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// Maintenance updates the floor before deleting. Holding this row prevents
	// a purge between reading the bounds and copying a publication fact.
	var horizon, floor int64
	if err = tx.QueryRow(ctx, `SELECT horizon,retention_floor FROM change_publication_state WHERE singleton FOR SHARE`).Scan(&horizon, &floor); err != nil {
		return false, err
	}
	var id string
	var after int64
	err = tx.QueryRow(ctx, `SELECT s.id,s.last_sequence FROM webhook_subscriptions s
 WHERE s.status='active' AND s.last_sequence<$1 AND NOT EXISTS(SELECT 1 FROM webhook_deliveries d WHERE d.subscription_id=s.id AND d.status IN ('pending','processing'))
 ORDER BY s.last_sequence,s.id FOR UPDATE OF s SKIP LOCKED LIMIT 1`, horizon).Scan(&id, &after)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	// A competing enqueue may commit after the candidate query's snapshot but
	// before its row lock. Recheck the queue in a fresh snapshot under that lock.
	var pending bool
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM webhook_deliveries WHERE subscription_id=$1 AND status IN ('pending','processing'))`, id).Scan(&pending); err != nil {
		return false, err
	}
	if pending {
		return false, nil
	}
	if after < floor {
		if _, err = tx.Exec(ctx, `UPDATE webhook_subscriptions SET history_lost_at=clock_timestamp() WHERE id=$1`, id); err != nil {
			return false, err
		}
		after = floor
	}
	var sequence int64
	err = tx.QueryRow(ctx, `INSERT INTO webhook_deliveries(subscription_id,event_id,sequence,event_at,body)
 SELECT $1,p.id,p.sequence,p.occurred_at,convert_to(jsonb_build_object('specversion','1.0','id',p.id,'source','urn:uuid:'||i.id::text,
 'type',p.event_type,'time',to_char(p.occurred_at AT TIME ZONE 'UTC','YYYY-MM-DD"T"HH24:MI:SS.US"Z"'),
 'datacontenttype','application/json','sequence',p.sequence::text,'requestid',p.request_id,
 'data',jsonb_build_object('resource_type',p.resource_type,'key',p.resource_key,'etag',p.etag))::text,'UTF8')
 FROM change_publication p CROSS JOIN change_feed_identity i
 WHERE p.sequence>$2 AND p.sequence<=$3 ORDER BY p.sequence LIMIT 1 RETURNING sequence`, id, after, horizon).Scan(&sequence)
	if errors.Is(err, pgx.ErrNoRows) {
		sequence = horizon
	} else if err != nil {
		return false, fmt.Errorf("enqueue webhook: %w", err)
	}
	if _, err = tx.Exec(ctx, `UPDATE webhook_subscriptions SET last_sequence=$2 WHERE id=$1`, id, sequence); err != nil {
		return false, err
	}
	return true, tx.Commit(ctx)
}

func (s *WebhookStore) Claim(ctx context.Context, now time.Time, lease time.Duration, maxAttempts int, lifetime time.Duration) (core.Delivery, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return core.Delivery{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	_, err = tx.Exec(ctx, `UPDATE webhook_deliveries SET status='failed',lease_id=NULL,lease_until=NULL,last_error_code='delivery_exhausted',updated_at=$1
 WHERE (status='pending' OR (status='processing' AND lease_until<=$1)) AND (attempts>=$2 OR created_at<=$3)`, now, maxAttempts, now.Add(-lifetime))
	if err != nil {
		return core.Delivery{}, err
	}
	var d core.Delivery
	err = tx.QueryRow(ctx, `WITH candidate AS (
 SELECT d.subscription_id,d.event_id,s.url,s.secrets,s.generation FROM webhook_deliveries d JOIN webhook_subscriptions s ON s.id=d.subscription_id
 WHERE s.status='active' AND d.available_at<=$1 AND (d.status='pending' OR (d.status='processing' AND d.lease_until<=$1))
 ORDER BY d.available_at,d.created_at FOR UPDATE OF d SKIP LOCKED LIMIT 1)
 UPDATE webhook_deliveries d SET status='processing',attempts=d.attempts+1,lease_id=gen_random_uuid(),lease_until=$2,generation=c.generation,updated_at=$1
 FROM candidate c WHERE d.subscription_id=c.subscription_id AND d.event_id=c.event_id
 RETURNING d.subscription_id,d.event_id,d.lease_id,c.url,c.secrets,d.body,d.attempts,d.created_at,d.event_at`, now, now.Add(lease)).Scan(&d.SubscriptionID, &d.ID, &d.LeaseID, &d.URL, &d.Secrets, &d.Body, &d.Attempt, &d.CreatedAt, &d.EventAt)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return d, err
	}
	if commitErr := tx.Commit(ctx); commitErr != nil {
		return d, commitErr
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return d, core.ErrNotFound
	}
	return d, nil
}

func (s *WebhookStore) Finish(ctx context.Context, d core.Delivery, code string, permanent bool, at time.Time) error {
	status := "sent"
	if code != "" {
		status = "pending"
		if permanent {
			status = "failed"
		}
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// Lock in the same subscription-then-delivery order as enqueue. Configuration
	// changes invalidate an old attempt even if its HTTP request already escaped.
	var generation int64
	if err = tx.QueryRow(ctx, `SELECT generation FROM webhook_subscriptions WHERE id=$1 FOR UPDATE`, d.SubscriptionID).Scan(&generation); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `UPDATE webhook_deliveries SET status=$4,available_at=$5,updated_at=clock_timestamp(),lease_id=NULL,lease_until=NULL,last_error_code=NULLIF($6,'')
 WHERE subscription_id=$1 AND event_id=$2 AND lease_id=$3 AND status='processing' AND generation=$7`, d.SubscriptionID, d.ID, d.LeaseID, status, at, code, generation)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return core.ErrNotFound
	}
	if status == "sent" {
		if _, err = tx.Exec(ctx, `UPDATE webhook_subscriptions SET last_delivered_at=$2 WHERE id=$1`, d.SubscriptionID, at); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}
func (s *WebhookStore) Maintain(ctx context.Context, audit, pub, orphan, delivery time.Time) error {
	if _, err := s.pool.Exec(ctx, `SELECT purge_logout_replays()`); err != nil {
		return fmt.Errorf("purge logout replay guards: %w", err)
	}
	_, err := s.pool.Exec(ctx, `SELECT maintain_webhook_history($1,$2,$3,$4)`, audit, pub, orphan, delivery)
	return err
}
