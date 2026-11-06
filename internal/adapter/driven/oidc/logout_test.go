package oidc

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/kvitrvn/go-saas/internal/core/auth/domain"
)

func TestLogoutTokenValidation(t *testing.T) {
	fake := newFakeIdentityProvider(t)
	provider := newProvider(t, fake)
	valid := func() map[string]any {
		return map[string]any{"iss": fake.issuer(), "sub": testSubject, "aud": testClientID, "iat": time.Now().Unix(), "exp": time.Now().Add(4 * time.Minute).Unix(), "jti": "logout-1", "events": map[string]any{logoutEvent: map[string]any{}}}
	}
	cases := []struct {
		name   string
		mutate func(map[string]any)
	}{
		{"issuer", func(c map[string]any) { c["iss"] = "https://other.example" }},
		{"audience", func(c map[string]any) { c["aud"] = "other" }},
		{"multiple audiences", func(c map[string]any) { c["aud"] = []string{testClientID, "other"} }},
		{"authorized party", func(c map[string]any) { c["azp"] = "other" }},
		{"missing issued at", func(c map[string]any) { delete(c, "iat") }},
		{"future", func(c map[string]any) { c["iat"] = time.Now().Add(2 * time.Minute).Unix() }},
		{"old", func(c map[string]any) { c["iat"] = time.Now().Add(-6 * time.Minute).Unix() }},
		{"expired", func(c map[string]any) { c["exp"] = time.Now().Add(-time.Second).Unix() }},
		{"missing expiry", func(c map[string]any) { delete(c, "exp") }},
		{"long lifetime", func(c map[string]any) { c["exp"] = time.Now().Add(time.Hour).Unix() }},
		{"expiry before issue", func(c map[string]any) {
			c["iat"] = time.Now().Add(30 * time.Second).Unix()
			c["exp"] = time.Now().Add(10 * time.Second).Unix()
		}},
		{"missing jti", func(c map[string]any) { delete(c, "jti") }},
		{"long jti", func(c map[string]any) { c["jti"] = strings.Repeat("x", 256) }},
		{"sid only", func(c map[string]any) { delete(c, "sub"); c["sid"] = "session" }},
		{"nonce", func(c map[string]any) { c["nonce"] = "nonce" }},
		{"empty nonce", func(c map[string]any) { c["nonce"] = "" }},
		{"null nonce", func(c map[string]any) { c["nonce"] = nil }},
		{"missing events", func(c map[string]any) { delete(c, "events") }},
		{"wrong event", func(c map[string]any) { c["events"] = map[string]any{"other": map[string]any{}} }},
		{"null event", func(c map[string]any) { c["events"] = map[string]any{logoutEvent: nil} }},
		{"array event", func(c map[string]any) { c["events"] = map[string]any{logoutEvent: []string{}} }},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			claims := valid()
			tt.mutate(claims)
			if _, err := provider.VerifyLogoutToken(context.Background(), signJWT(t, fake.signing, claims)); !errors.Is(err, domain.ErrInvalidLogout) {
				t.Fatalf("error=%v", err)
			}
		})
	}
	for _, sid := range []bool{false, true} {
		claims := valid()
		if sid {
			claims["sid"] = "ignored-for-principal-scope"
		}
		got, err := provider.VerifyLogoutToken(context.Background(), signJWT(t, fake.signing, claims))
		if err != nil || got.Issuer != fake.issuer() || got.Subject != testSubject || got.ID != "logout-1" {
			t.Fatalf("valid logout: %+v %v", got, err)
		}
	}
	for _, raw := range []string{"", "not-a-jwt", strings.Repeat("x", (16<<10)+1), signJWT(t, newKey(t), valid()), encodeSegment(t, map[string]any{"alg": "none"}) + "." + encodeSegment(t, valid()) + "."} {
		if _, err := provider.VerifyLogoutToken(context.Background(), raw); !errors.Is(err, domain.ErrInvalidLogout) {
			t.Fatalf("forgery error=%v", err)
		}
	}
	// An ordinary ID token cannot be substituted for a logout token.
	if _, err := provider.VerifyLogoutToken(context.Background(), signJWT(t, fake.signing, fake.claims)); !errors.Is(err, domain.ErrInvalidLogout) {
		t.Fatal(err)
	}
}
