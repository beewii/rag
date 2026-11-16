package oidc

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/beewii/rag/internal/core/auth/domain"
)

func newAccessProvider(t *testing.T, fake *fakeIdentityProvider, audience string) *Provider {
	t.Helper()
	provider, err := New(context.Background(), Config{
		ID:                       "oidc",
		IssuerURL:                fake.issuer(),
		ClientID:                 testClientID,
		ClientSecret:             "the-secret",
		RedirectURL:              "https://app.example.com/oidc/callback",
		Scopes:                   []string{"openid"},
		DisplayName:              "Test IdP",
		PlatformPermissionsClaim: "permissions",
		APIAudience:              audience,
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	return provider
}

// accessClaims are the claims of a token Dex issues to chat for its trusted
// peers: several audiences, chat as the authorized party.
func accessClaims(fake *fakeIdentityProvider) map[string]any {
	return map[string]any{
		"iss":            fake.issuer(),
		"sub":            testSubject,
		"aud":            []string{"xolo", "rag", "chat"},
		"azp":            "chat",
		"exp":            time.Now().Add(time.Hour).Unix(),
		"iat":            time.Now().Unix(),
		"email":          "ada@example.com",
		"email_verified": true,
		"name":           "Ada Lovelace",
		"permissions":    []string{"admin:platform"},
	}
}

func TestVerifyAccessTokenAcceptsATokenWhoseAudienceContainsTheAPI(t *testing.T) {
	fake := newFakeIdentityProvider(t)
	provider := newAccessProvider(t, fake, "rag")
	for name, audience := range map[string]any{
		"several audiences": []string{"xolo", "rag", "chat"},
		"one audience":      "rag",
	} {
		claims := accessClaims(fake)
		claims["aud"] = audience
		got, err := provider.VerifyAccessToken(context.Background(), signJWT(t, fake.signing, claims))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got.Issuer != fake.issuer() || got.Subject != testSubject || got.Email != "ada@example.com" || !got.EmailVerified || got.DisplayName != "Ada Lovelace" {
			t.Fatalf("%s: claims = %+v", name, got)
		}
		// The API never reads the platform permissions.
		if got.PlatformPermissions != nil {
			t.Fatalf("%s: platform permissions read: %v", name, got.PlatformPermissions)
		}
	}
}

func TestVerifyAccessTokenRefusesWithoutSayingWhy(t *testing.T) {
	fake := newFakeIdentityProvider(t)
	provider := newAccessProvider(t, fake, "rag")
	other := newKey(t)
	for name, tc := range map[string]struct {
		change func(map[string]any)
		key    bool
		raw    string
	}{
		"another audience":     {change: func(c map[string]any) { c["aud"] = []string{"xolo", "chat"} }},
		"an audience prefix":   {change: func(c map[string]any) { c["aud"] = "rag-other" }},
		"another issuer":       {change: func(c map[string]any) { c["iss"] = "https://other.example" }},
		"a past expiry":        {change: func(c map[string]any) { c["exp"] = time.Now().Add(-time.Minute).Unix() }},
		"no expiry":            {change: func(c map[string]any) { delete(c, "exp") }},
		"no subject":           {change: func(c map[string]any) { delete(c, "sub") }},
		"a long subject":       {change: func(c map[string]any) { c["sub"] = strings.Repeat("s", 256) }},
		"a control in subject": {change: func(c map[string]any) { c["sub"] = "sub\x00ject" }},
		"a forged signature":   {key: true},
		"an opaque token":      {raw: "an-opaque-access-token"},
		"an empty token":       {raw: "-"},
		"an oversized token":   {raw: strings.Repeat("a.", maxAccessTokenBytes)},
	} {
		raw := tc.raw
		if raw == "-" {
			raw = ""
		}
		if raw == "" && tc.raw == "" {
			claims := accessClaims(fake)
			if tc.change != nil {
				tc.change(claims)
			}
			key := fake.signing
			if tc.key {
				key = other
			}
			raw = signJWT(t, key, claims)
		}
		got, err := provider.VerifyAccessToken(context.Background(), raw)
		if !errors.Is(err, domain.ErrInvalidAccessToken) || err.Error() != domain.ErrInvalidAccessToken.Error() || got.Subject != "" || got.Issuer != "" {
			t.Errorf("%s = %+v, %v", name, got, err)
		}
	}
}

func TestVerifyAccessTokenWithoutAnAudienceRefusesEverything(t *testing.T) {
	fake := newFakeIdentityProvider(t)
	provider := newAccessProvider(t, fake, "")
	if _, err := provider.VerifyAccessToken(context.Background(), signJWT(t, fake.signing, accessClaims(fake))); !errors.Is(err, domain.ErrInvalidAccessToken) {
		t.Fatalf("no API audience = %v", err)
	}
}
