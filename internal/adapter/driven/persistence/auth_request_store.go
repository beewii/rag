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

type AuthRequestStore struct{ pool *pgxpool.Pool }

var _ driven.AuthRequestStore = (*AuthRequestStore)(nil)

func NewAuthRequestStore(pool *pgxpool.Pool) *AuthRequestStore { return &AuthRequestStore{pool: pool} }

func (s *AuthRequestStore) CreateStart(ctx context.Context, tenantID, hostname string, startHash, tenantBindingHash []byte, providerID string, expiresAt time.Time) error {
	if _, err := s.pool.Exec(ctx, `DELETE FROM auth_requests WHERE expires_at <= now()`); err != nil {
		return fmt.Errorf("purge authorization requests: %w", err)
	}
	_, err := s.pool.Exec(ctx, `INSERT INTO auth_requests (target_tenant_id, target_hostname, start_token_hash, browser_binding_hash, provider_id, expires_at) VALUES (NULLIF($1, '')::uuid, $2, $3, $4, $5, $6)`, tenantID, hostname, startHash, tenantBindingHash, providerID, expiresAt)
	if err != nil {
		return fmt.Errorf("insert authorization request: %w", err)
	}
	return nil
}

func (s *AuthRequestStore) Continue(ctx context.Context, tenantID string, startHash, stateHash, oidcBindingHash []byte, nonce, verifier string, now time.Time) (domain.AuthRequest, error) {
	var request domain.AuthRequest
	err := s.pool.QueryRow(ctx, `
		UPDATE auth_requests SET state_hash = $2, oidc_binding_hash = $3, nonce = $4, code_verifier = $5, continued_at = $6
		WHERE start_token_hash = $1 AND continued_at IS NULL AND expires_at > $6
		RETURNING COALESCE(target_tenant_id::text, ''), target_hostname, provider_id, browser_binding_hash`, startHash, stateHash, oidcBindingHash, nonce, verifier, now).
		Scan(&request.TenantID, &request.TenantHostname, &request.ProviderID, &request.TenantBindingHash)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.AuthRequest{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.AuthRequest{}, fmt.Errorf("continue authorization request: %w", err)
	}
	return request, nil
}

func (s *AuthRequestStore) ConsumeProvider(ctx context.Context, tenantID string, stateHash, oidcBindingHash []byte, now time.Time) (domain.AuthRequest, error) {
	var request domain.AuthRequest
	err := s.pool.QueryRow(ctx, `
		DELETE FROM auth_requests
		WHERE state_hash = $1 AND oidc_binding_hash = $2 AND continued_at IS NOT NULL AND expires_at > $3
		RETURNING COALESCE(target_tenant_id::text, ''), target_hostname, provider_id, nonce, code_verifier, browser_binding_hash, created_at`, stateHash, oidcBindingHash, now).
		Scan(&request.TenantID, &request.TenantHostname, &request.ProviderID, &request.Nonce, &request.CodeVerifier, &request.TenantBindingHash, &request.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.AuthRequest{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.AuthRequest{}, fmt.Errorf("consume authorization request: %w", err)
	}
	return request, nil
}
