package persistence

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/kvitrvn/go-saas/internal/core/accessmail/domain"
	"github.com/kvitrvn/go-saas/internal/core/accessmail/port/driven"
)

type AccessEmailStore struct{ pool *pgxpool.Pool }

var _ driven.Store = (*AccessEmailStore)(nil)

func NewAccessEmailStore(pool *pgxpool.Pool) *AccessEmailStore { return &AccessEmailStore{pool: pool} }

func (s *AccessEmailStore) Purge(ctx context.Context, completedBefore, orphanPrincipalBefore time.Time) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin access data purge: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `DELETE FROM access_email_outbox WHERE status IN ('sent','failed') AND updated_at < $1`, completedBefore); err != nil {
		return fmt.Errorf("purge completed access emails: %w", err)
	}
	if _, err := tx.Exec(ctx, `SELECT delete_orphan_principals($1)`, orphanPrincipalBefore); err != nil {
		return fmt.Errorf("purge orphan principals: %w", err)
	}
	if _, err := tx.Exec(ctx, `SELECT purge_logout_replays()`); err != nil {
		return fmt.Errorf("purge logout replay guards: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit access data purge: %w", err)
	}
	return nil
}

func (s *AccessEmailStore) Claim(ctx context.Context, now time.Time, lease time.Duration, maxAttempts int) (domain.Message, error) {
	var message domain.Message
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return message, fmt.Errorf("begin outbox claim: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `
		UPDATE access_email_outbox
		SET status='failed', lease_expires_at=NULL,
			last_error_code='lease_expired_after_final_attempt', updated_at=$1
		WHERE status='processing' AND lease_expires_at <= $1 AND attempts >= $2`, now, maxAttempts); err != nil {
		return domain.Message{}, fmt.Errorf("finalize exhausted outbox leases: %w", err)
	}
	err = tx.QueryRow(ctx, `
		WITH candidate AS (
			SELECT id FROM access_email_outbox
			WHERE attempts < $3 AND available_at <= $1
			  AND (status = 'pending' OR (status = 'processing' AND lease_expires_at <= $1))
			ORDER BY available_at, created_at
			FOR UPDATE SKIP LOCKED LIMIT 1
		)
		UPDATE access_email_outbox q
		SET status='processing', attempts=q.attempts+1, lease_expires_at=$2, updated_at=$1
		FROM candidate WHERE q.id=candidate.id
		RETURNING q.id, q.tenant_id, q.user_id, q.attempts, q.created_at`, now, now.Add(lease), maxAttempts).
		Scan(&message.ID, &message.TenantID, &message.UserID, &message.Attempt, &message.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		if err := tx.Commit(ctx); err != nil {
			return domain.Message{}, fmt.Errorf("commit exhausted outbox leases: %w", err)
		}
		return domain.Message{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.Message{}, fmt.Errorf("claim outbox row: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return domain.Message{}, fmt.Errorf("commit outbox claim: %w", err)
	}
	err = withTenantReadOnly(ctx, s.pool, message.TenantID, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT u.email, t.name FROM users u JOIN tenants t ON t.id=u.tenant_id WHERE u.tenant_id=$1 AND u.id=$2`, message.TenantID, message.UserID).Scan(&message.Recipient, &message.TenantName)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		_ = s.Retry(ctx, message.ID, "account_missing", now, true)
		return domain.Message{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.Message{}, fmt.Errorf("resolve access email recipient: %w", err)
	}
	return message, nil
}

func (s *AccessEmailStore) Complete(ctx context.Context, id string, at time.Time) error {
	tag, err := s.pool.Exec(ctx, `UPDATE access_email_outbox SET status='sent', sent_at=$2, lease_expires_at=NULL, last_error_code=NULL, updated_at=$2 WHERE id=$1 AND status='processing'`, id, at)
	if err != nil {
		return fmt.Errorf("mark outbox sent: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return domain.ErrNotFound
	}
	return nil
}

func (s *AccessEmailStore) Retry(ctx context.Context, id, code string, availableAt time.Time, permanent bool) error {
	status := "pending"
	if permanent {
		status = "failed"
	}
	tag, err := s.pool.Exec(ctx, `UPDATE access_email_outbox SET status=$2, available_at=$3, lease_expires_at=NULL, last_error_code=$4, updated_at=now() WHERE id=$1 AND status='processing'`, id, status, availableAt, code)
	if err != nil {
		return fmt.Errorf("reschedule outbox row: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return domain.ErrNotFound
	}
	return nil
}
