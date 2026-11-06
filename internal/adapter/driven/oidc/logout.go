package oidc

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	coreoidc "github.com/coreos/go-oidc/v3/oidc"
	"github.com/kvitrvn/go-saas/internal/core/auth/domain"
)

const logoutEvent = "http://schemas.openid.net/event/backchannel-logout"

func (p *Provider) VerifyLogoutToken(ctx context.Context, raw string) (domain.LogoutClaims, error) {
	invalid := domain.ErrInvalidLogout
	if len(raw) == 0 || len(raw) > 16<<10 {
		return domain.LogoutClaims{}, invalid
	}
	if p.httpClient != nil {
		ctx = coreoidc.ClientContext(ctx, p.httpClient)
	}
	token, err := p.verifier.Verify(ctx, raw)
	if err != nil {
		return domain.LogoutClaims{}, invalid
	}
	var claims struct {
		IssuedAt        *int64                     `json:"iat"`
		ExpiresAt       *int64                     `json:"exp"`
		ID              string                     `json:"jti"`
		Nonce           json.RawMessage            `json:"nonce"`
		Events          map[string]json.RawMessage `json:"events"`
		AuthorizedParty string                     `json:"azp"`
	}
	if token.Claims(&claims) != nil {
		return domain.LogoutClaims{}, invalid
	}
	now := time.Now()
	// Bound both acceptance age and replay retention. No expiry grace is used.
	if token.Issuer != p.issuer || token.Subject == "" || len(token.Subject) > 255 || strings.TrimSpace(claims.ID) == "" || len(claims.ID) > 255 || claims.Nonce != nil || claims.IssuedAt == nil || claims.ExpiresAt == nil || len(token.Audience) != 1 || token.Audience[0] != p.clientID || (claims.AuthorizedParty != "" && claims.AuthorizedParty != p.clientID) {
		return domain.LogoutClaims{}, invalid
	}
	issued, expires := time.Unix(*claims.IssuedAt, 0), time.Unix(*claims.ExpiresAt, 0)
	if issued.After(now.Add(time.Minute)) || issued.Before(now.Add(-5*time.Minute)) || !expires.After(now) || !expires.After(issued) || expires.After(issued.Add(5*time.Minute)) {
		return domain.LogoutClaims{}, invalid
	}
	var event map[string]json.RawMessage
	if json.Unmarshal(claims.Events[logoutEvent], &event) != nil || event == nil {
		return domain.LogoutClaims{}, invalid
	}
	return domain.LogoutClaims{Issuer: token.Issuer, Subject: token.Subject, ID: claims.ID, ExpiresAt: expires}, nil
}
