package persistence

// Historical migration fixtures use the pre-000006 schema only.
import (
	"context"
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5"
	"github.com/kvitrvn/go-saas/internal/core/auth/domain"
	"time"
)

func (s *UserStore) UserByExternalIdentity(ctx context.Context, tenantID, issuer, subject string) (domain.User, error) {
	var user domain.User
	err := withTenantReadOnly(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
			SELECT u.id, u.tenant_id, u.email, COALESCE(u.display_name, ''), u.tenant_role, u.disabled_at IS NOT NULL
			FROM users u JOIN external_identities i
			  ON i.tenant_id = u.tenant_id AND i.user_id = u.id
			WHERE i.tenant_id = $1 AND i.issuer = $2 AND i.subject = $3`, tenantID, issuer, subject).
			Scan(&user.ID, &user.TenantID, &user.Email, &user.DisplayName, &user.TenantRole, &user.Disabled)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.User{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.User{}, fmt.Errorf("query user by external identity: %w", err)
	}
	return user, nil
}

func (s *UserStore) UserByEmail(ctx context.Context, tenantID, email string) (domain.User, error) {
	var user domain.User
	err := withTenantReadOnly(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT id, tenant_id, email, COALESCE(display_name, ''), tenant_role, disabled_at IS NOT NULL FROM users WHERE tenant_id = $1 AND email = $2`, tenantID, email).
			Scan(&user.ID, &user.TenantID, &user.Email, &user.DisplayName, &user.TenantRole, &user.Disabled)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.User{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.User{}, fmt.Errorf("query user by email: %w", err)
	}
	return user, nil
}

func (s *UserStore) LinkExternalIdentity(ctx context.Context, tenantID, userID, issuer, subject string, at time.Time) error {
	var id string
	err := withTenant(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
			INSERT INTO external_identities (tenant_id, user_id, issuer, subject, created_at)
			VALUES ($1, $2, $3, $4, $5)
			ON CONFLICT (tenant_id, issuer, subject) DO UPDATE SET subject = EXCLUDED.subject
			WHERE external_identities.user_id = EXCLUDED.user_id
			RETURNING id`, tenantID, userID, issuer, subject, at).Scan(&id)
	})
	if errors.Is(err, pgx.ErrNoRows) || isForeignKey(err) {
		return domain.ErrAlreadyExists
	}
	if err != nil {
		return fmt.Errorf("insert external identity: %w", err)
	}
	return nil
}

func (s *UserStore) RecordSignIn(ctx context.Context, tenantID, userID, issuer, subject string, at time.Time) error {
	err := withTenant(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			WITH stamped_user AS (
				UPDATE users SET first_login_at = COALESCE(first_login_at, $5), last_login_at = $5
				WHERE tenant_id = $1 AND id = $2 RETURNING id
			)
			UPDATE external_identities SET last_login_at = $5
			WHERE tenant_id = $1 AND user_id = $2 AND issuer = $3 AND subject = $4`, tenantID, userID, issuer, subject, at)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return pgx.ErrNoRows
		}
		return nil
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("record sign-in: %w", err)
	}
	return nil
}

func (s *SessionStore) Rotate(ctx context.Context, tenantID, userID, providerID string, tokenHash, previousTokenHash []byte, now, expiresAt time.Time) error {
	err := withTenant(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM sessions WHERE tenant_id = $1 AND expires_at <= $2`, tenantID, now); err != nil {
			return fmt.Errorf("purge expired sessions: %w", err)
		}
		if len(previousTokenHash) != 0 {
			if _, err := tx.Exec(ctx, `DELETE FROM sessions WHERE tenant_id = $1 AND token_hash = $2`, tenantID, previousTokenHash); err != nil {
				return fmt.Errorf("delete previous session: %w", err)
			}
		}
		_, err := tx.Exec(ctx, `INSERT INTO sessions (tenant_id, user_id, provider_id, token_hash, expires_at) VALUES ($1, $2, $3, $4, $5)`, tenantID, userID, providerID, tokenHash, expiresAt)
		return err
	})
	if err != nil {
		return fmt.Errorf("rotate session: %w", err)
	}
	return nil
}

func (s *SessionStore) IdentityByTokenHash(ctx context.Context, tenantID string, tokenHash []byte, now time.Time) (domain.Identity, error) {
	var identity domain.Identity
	err := withTenantReadOnly(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
			SELECT u.id, u.tenant_id, u.email, COALESCE(u.display_name, ''), u.tenant_role
			FROM sessions s JOIN users u ON u.tenant_id = s.tenant_id AND u.id = s.user_id
			WHERE s.tenant_id = $1 AND s.token_hash = $2 AND s.expires_at > $3 AND u.disabled_at IS NULL`, tenantID, tokenHash, now).
			Scan(&identity.ID, &identity.TenantID, &identity.Email, &identity.DisplayName, &identity.TenantRole)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Identity{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.Identity{}, fmt.Errorf("query session: %w", err)
	}
	return identity, nil
}

func (s *SessionStore) Delete(ctx context.Context, tenantID string, tokenHash []byte) (string, error) {
	var providerID string
	err := withTenant(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `DELETE FROM sessions WHERE tenant_id = $1 AND token_hash = $2 RETURNING provider_id`, tenantID, tokenHash).Scan(&providerID)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", domain.ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("delete session: %w", err)
	}
	return providerID, nil
}

// Seed current-schema sessions for persistence fixtures.
func (s *SessionStore) RotateForHost(ctx context.Context, principalID, hostname, activeTenantID, providerID string, tokenHash, previousTokenHash []byte, now, expiresAt time.Time) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin host session rotation: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `DELETE FROM sessions WHERE expires_at <= $1`, now); err != nil {
		return fmt.Errorf("purge expired host sessions: %w", err)
	}
	if len(previousTokenHash) != 0 {
		if _, err := tx.Exec(ctx, `DELETE FROM sessions WHERE hostname = $1 AND token_hash = $2`, hostname, previousTokenHash); err != nil {
			return fmt.Errorf("delete previous host session: %w", err)
		}
	}
	if _, err := tx.Exec(ctx, `INSERT INTO sessions (principal_id, hostname, active_tenant_id, provider_id, token_hash, expires_at) VALUES ($1, $2, NULLIF($3, '')::uuid, $4, $5, $6)`, principalID, hostname, activeTenantID, providerID, tokenHash, expiresAt); err != nil {
		return fmt.Errorf("insert host session: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit host session rotation: %w", err)
	}
	return nil
}
