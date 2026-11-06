package persistence

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/kvitrvn/go-saas/internal/core/auth/domain"
	"github.com/kvitrvn/go-saas/internal/core/auth/port/driven"
)

type SessionStore struct{ pool *pgxpool.Pool }

var _ driven.HostSessionStore = (*SessionStore)(nil)

func NewSessionStore(pool *pgxpool.Pool) *SessionStore { return &SessionStore{pool: pool} }

func (s *SessionStore) IdentityByHostTokenHash(ctx context.Context, hostname, tenantID string, tokenHash []byte, now time.Time) (domain.Identity, error) {
	var identity domain.Identity
	var selectedTenant string
	var platformRole *string
	err := s.pool.QueryRow(ctx, `
		SELECT p.id, COALESCE(p.email, ''), p.platform_role, COALESCE(s.active_tenant_id::text, '')
		FROM sessions s JOIN principals p ON p.id = s.principal_id
		WHERE s.hostname = $1 AND s.token_hash = $2 AND s.expires_at > $3`, hostname, tokenHash, now).
		Scan(&identity.PrincipalID, &identity.Email, &platformRole, &selectedTenant)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Identity{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.Identity{}, fmt.Errorf("query host session: %w", err)
	}
	if platformRole != nil {
		identity.PlatformRole = *platformRole
	}
	requestedTenant := tenantID != ""
	if tenantID == "" {
		tenantID = selectedTenant
	}
	if tenantID == "" {
		return identity, nil
	}
	err = s.pool.QueryRow(ctx, `SELECT tenant_id, user_id, email, display_name, tenant_role, locale FROM resolve_active_principal_account($1, $2)`, identity.PrincipalID, tenantID).
		Scan(&identity.TenantID, &identity.ID, &identity.Email, &identity.DisplayName, &identity.TenantRole, &identity.Locale)
	if errors.Is(err, pgx.ErrNoRows) {
		if !requestedTenant && selectedTenant == tenantID {
			return identity, nil
		}
		return domain.Identity{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.Identity{}, fmt.Errorf("resolve host session account: %w", err)
	}
	return identity, nil
}

func (s *SessionStore) SelectTenant(ctx context.Context, hostname string, tokenHash []byte, tenantID string, now time.Time) (domain.Identity, error) {
	identity, err := s.IdentityByHostTokenHash(ctx, hostname, "", tokenHash, now)
	if err != nil {
		return domain.Identity{}, err
	}
	var selected domain.Identity
	selected.PrincipalID, selected.PlatformRole = identity.PrincipalID, identity.PlatformRole
	err = s.pool.QueryRow(ctx, `SELECT tenant_id, user_id, email, display_name, tenant_role, locale FROM resolve_active_principal_account($1, $2)`, identity.PrincipalID, tenantID).
		Scan(&selected.TenantID, &selected.ID, &selected.Email, &selected.DisplayName, &selected.TenantRole, &selected.Locale)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Identity{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.Identity{}, fmt.Errorf("resolve selected tenant: %w", err)
	}
	tag, err := s.pool.Exec(ctx, `UPDATE sessions SET active_tenant_id = $4 WHERE hostname = $1 AND token_hash = $2 AND principal_id = $3 AND expires_at > $5`, hostname, tokenHash, identity.PrincipalID, tenantID, now)
	if err != nil {
		return domain.Identity{}, fmt.Errorf("select session tenant: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return domain.Identity{}, domain.ErrNotFound
	}
	return selected, nil
}

func (s *SessionStore) DeleteForHost(ctx context.Context, hostname string, tokenHash []byte) (string, error) {
	var providerID string
	err := s.pool.QueryRow(ctx, `DELETE FROM sessions WHERE hostname = $1 AND token_hash = $2 RETURNING provider_id`, hostname, tokenHash).Scan(&providerID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", domain.ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("delete host session: %w", err)
	}
	return providerID, nil
}
