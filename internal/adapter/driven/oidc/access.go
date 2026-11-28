package oidc

import (
	"context"
	"crypto/subtle"
	"strings"
	"unicode"

	coreoidc "github.com/coreos/go-oidc/v3/oidc"

	"github.com/beewii/rag/internal/core/auth/domain"
)

// maxAccessTokenBytes bounds a bearer token before any parsing.
const maxAccessTokenBytes = 16 << 10

// VerifyAccessToken checks a delegated access token of the retrieval API: a
// signed JWT of this provider, verified against its published keys with the
// algorithms its ID tokens use, of this issuer, with an exp claim not past, a
// subject of 1 to 255 bytes without a control character, and an audience
// that contains the API audience among any others. It returns the identity
// claims only, never the platform permissions: the API never reads or writes
// the platform role. Every refusal is domain.ErrInvalidAccessToken, which
// carries neither the token nor the failed check.
func (p *Provider) VerifyAccessToken(ctx context.Context, raw string) (domain.Claims, error) {
	invalid := domain.ErrInvalidAccessToken
	// An opaque token is not three base64url segments.
	if p.accessVerifier == nil || p.apiAudience == "" || len(raw) == 0 || len(raw) > maxAccessTokenBytes || strings.Count(raw, ".") != 2 {
		return domain.Claims{}, invalid
	}
	if p.httpClient != nil {
		ctx = coreoidc.ClientContext(ctx, p.httpClient)
	}
	token, err := p.accessVerifier.Verify(ctx, raw)
	if err != nil {
		return domain.Claims{}, invalid
	}
	if token.Issuer != p.issuer || token.Expiry.IsZero() || token.Subject == "" || len(token.Subject) > 255 || strings.ContainsFunc(token.Subject, unicode.IsControl) {
		return domain.Claims{}, invalid
	}
	audience := false
	for _, value := range token.Audience {
		if subtle.ConstantTimeCompare([]byte(value), []byte(p.apiAudience)) == 1 {
			audience = true
		}
	}
	if !audience {
		return domain.Claims{}, invalid
	}
	var payload struct {
		Email             string `json:"email"`
		EmailVerified     bool   `json:"email_verified"`
		Name              string `json:"name"`
		PreferredUsername string `json:"preferred_username"`
	}
	if token.Claims(&payload) != nil {
		return domain.Claims{}, invalid
	}
	return domain.Claims{
		Issuer:        token.Issuer,
		Subject:       token.Subject,
		Email:         payload.Email,
		EmailVerified: payload.EmailVerified,
		DisplayName:   displayName(payload.Name, payload.PreferredUsername, payload.Email),
	}, nil
}
