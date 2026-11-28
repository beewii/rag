package service

import (
	"context"
	"errors"
	"regexp"
	"time"

	"github.com/beewii/rag/internal/core/auth/domain"
	"github.com/beewii/rag/internal/core/auth/port/driven"
)

var canonicalID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// APIMembers authenticates the requests of the retrieval API: it verifies
// the delegated access token, then resolves the member it stands for in an
// organization of the tenant of the request host, on every request. It holds
// no session and never touches the platform role.
type APIMembers struct {
	verifier driven.AccessTokenVerifier
	store    driven.APIMemberStore
	now      func() time.Time
}

// NewAPIMembers builds the authentication of the retrieval API. A nil
// verifier, a deployment without the generic OpenID Connect provider,
// refuses every token.
func NewAPIMembers(verifier driven.AccessTokenVerifier, store driven.APIMemberStore) (*APIMembers, error) {
	if store == nil {
		return nil, errors.New("API authentication needs a member store")
	}
	return &APIMembers{verifier: verifier, store: store, now: time.Now}, nil
}

// Verify checks a raw access token and returns its identity claims, or
// domain.ErrInvalidAccessToken.
func (m *APIMembers) Verify(ctx context.Context, raw string) (domain.Claims, error) {
	if m.verifier == nil {
		return domain.Claims{}, domain.ErrInvalidAccessToken
	}
	claims, err := m.verifier.VerifyAccessToken(ctx, raw)
	if err != nil {
		return domain.Claims{}, domain.ErrInvalidAccessToken
	}
	return claims, nil
}

// Resolve returns the active member the verified claims stand for in the
// organization of the tenant, or domain.ErrAPIMemberRefused, which writes
// nothing. Another error is a failure of the store.
func (m *APIMembers) Resolve(ctx context.Context, claims domain.Claims, tenantID, organizationID string) (domain.APIMember, error) {
	if !canonicalID.MatchString(tenantID) || !canonicalID.MatchString(organizationID) || claims.Issuer == "" || claims.Subject == "" {
		return domain.APIMember{}, domain.ErrAPIMemberRefused
	}
	return m.store.ResolveAPIMember(ctx, claims, tenantID, organizationID, m.now())
}
