package cli

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/beewii/rag/internal/adapter/driven/persistence"
	"github.com/beewii/rag/internal/config"
	authdomain "github.com/beewii/rag/internal/core/auth/domain"
	authdriven "github.com/beewii/rag/internal/core/auth/port/driven"
)

// tokenProvider is an identity provider that also verifies access tokens,
// counting the tokens it was asked about.
type tokenProvider struct {
	id       string
	verified int
}

func (p *tokenProvider) ID() string                  { return p.id }
func (p *tokenProvider) DisplayName() string         { return p.id }
func (p *tokenProvider) FormActionOrigins() []string { return nil }
func (p *tokenProvider) AuthCodeURL(string, string, string) string {
	return ""
}
func (p *tokenProvider) Exchange(context.Context, string, string, string) (authdomain.Claims, error) {
	return authdomain.Claims{}, nil
}
func (p *tokenProvider) EndSessionURL(string) string { return "" }
func (p *tokenProvider) VerifyLogoutToken(context.Context, string) (authdomain.LogoutClaims, error) {
	return authdomain.LogoutClaims{}, nil
}
func (p *tokenProvider) VerifyAccessToken(context.Context, string) (authdomain.Claims, error) {
	p.verified++
	return authdomain.Claims{}, authdomain.ErrInvalidAccessToken
}

func TestOnlyTheGenericProviderVerifiesAPITokens(t *testing.T) {
	cfg := config.Config{APIRateLimitPerMember: 60, APIRateLimitWindow: 60e9, APIMaxBodyBytes: 64 << 10}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	google, generic := &tokenProvider{id: "google"}, &tokenProvider{id: "oidc"}
	for name, tc := range map[string]struct {
		providers []authdriven.IdentityProvider
		asked     *tokenProvider
	}{
		"without the generic provider": {providers: []authdriven.IdentityProvider{google}},
		"with the generic provider":    {providers: []authdriven.IdentityProvider{google, generic}, asked: generic},
	} {
		api, err := newRetrievalAPI(cfg, logger, tc.providers, persistence.NewUserStore(nil), nil, nil)
		if err == nil {
			request := httptest.NewRequest(http.MethodGet, "/api/v1/organizations/7c1d2e3f-4a5b-4c6d-8e7f-901a2b3c4d5e/collections", nil)
			request.Header.Set("Authorization", "Bearer a.b.c")
			recorder := httptest.NewRecorder()
			api.ServeTenant(recorder, request, "0b9f6d1e-5a52-4d0a-9d3e-6f1f0a3c2b10")
			if recorder.Code != http.StatusUnauthorized {
				t.Errorf("%s: status %d", name, recorder.Code)
			}
		} else {
			t.Fatalf("%s: %v", name, err)
		}
		if google.verified != 0 {
			t.Fatalf("%s: the Google provider verified an API token", name)
		}
		if tc.asked != nil && tc.asked.verified != 1 {
			t.Fatalf("%s: the generic provider verified %d tokens", name, tc.asked.verified)
		}
	}
}
