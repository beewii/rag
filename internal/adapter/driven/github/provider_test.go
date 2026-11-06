package github

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

type fakeGitHub struct {
	server *httptest.Server

	tokenStatus   int
	profileStatus int
	emailStatus   int
	profileBody   string
	emails        any

	tokenForm       url.Values
	profileAuth     string
	emailAuth       string
	tokenWasExposed string
}

func newFakeGitHub(t *testing.T) *fakeGitHub {
	t.Helper()
	fake := &fakeGitHub{
		tokenStatus:   http.StatusOK,
		profileStatus: http.StatusOK,
		emailStatus:   http.StatusOK,
		profileBody:   `{"id":12345,"login":"octocat","name":"Octo Cat","email":null}`,
		emails: []map[string]any{
			{"email": "other@example.com", "primary": false, "verified": true},
			{"email": "octo@example.com", "primary": true, "verified": true},
		},
		tokenWasExposed: "github-secret-access-token",
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "bad form", http.StatusBadRequest)
			return
		}
		fake.tokenForm = r.PostForm
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(fake.tokenStatus)
		if fake.tokenStatus == http.StatusOK {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": fake.tokenWasExposed,
				"token_type":   "bearer",
			})
		}
	})
	mux.HandleFunc("GET /user", func(w http.ResponseWriter, r *http.Request) {
		fake.profileAuth = r.Header.Get("Authorization")
		w.WriteHeader(fake.profileStatus)
		_, _ = w.Write([]byte(fake.profileBody))
	})
	mux.HandleFunc("GET /user/emails", func(w http.ResponseWriter, r *http.Request) {
		fake.emailAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(fake.emailStatus)
		if fake.emails != nil {
			_ = json.NewEncoder(w).Encode(fake.emails)
		}
	})
	fake.server = httptest.NewServer(mux)
	t.Cleanup(fake.server.Close)
	return fake
}

func (f *fakeGitHub) provider() *Provider {
	return newProvider("client-id", "client-secret", "https://app.example.com/auth/github/callback", endpoints{
		auth:    f.server.URL + "/authorize",
		token:   f.server.URL + "/token",
		profile: f.server.URL + "/user",
		email:   f.server.URL + "/user/emails",
	}, f.server.Client())
}

func TestAuthCodeURLUsesFixedScopesAndPKCES256(t *testing.T) {
	fake := newFakeGitHub(t)
	provider := fake.provider()
	const verifier = "a-code-verifier-long-enough-for-rfc7636-xx"
	raw := provider.AuthCodeURL("the-state", "ignored-nonce", verifier)
	parsed, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("parse authorization URL: %v", err)
	}
	query := parsed.Query()
	if query.Get("state") != "the-state" || query.Get("scope") != "read:user user:email" {
		t.Errorf("authorization query = %v", query)
	}
	if query.Get("redirect_uri") != "https://app.example.com/auth/github/callback" {
		t.Errorf("redirect_uri = %q", query.Get("redirect_uri"))
	}
	challenge := sha256.Sum256([]byte(verifier))
	wantChallenge := base64.RawURLEncoding.EncodeToString(challenge[:])
	if query.Get("code_challenge_method") != "S256" || query.Get("code_challenge") != wantChallenge {
		t.Errorf("PKCE query = %v", query)
	}
	if strings.Contains(raw, verifier) {
		t.Error("authorization URL exposes the PKCE verifier")
	}
}

func TestExchangeBuildsClaimsFromProfileAndVerifiedPrimaryEmail(t *testing.T) {
	fake := newFakeGitHub(t)
	provider := fake.provider()
	claims, err := provider.Exchange(context.Background(), "the-code", "the-verifier", "")
	if err != nil {
		t.Fatalf("Exchange() error = %v", err)
	}
	if claims.Issuer != issuer || claims.Subject != "12345" {
		t.Errorf("identity = %q/%q", claims.Issuer, claims.Subject)
	}
	if claims.Email != "octo@example.com" || !claims.EmailVerified || claims.DisplayName != "Octo Cat" {
		t.Errorf("claims = %+v", claims)
	}
	if fake.tokenForm.Get("code") != "the-code" || fake.tokenForm.Get("code_verifier") != "the-verifier" {
		t.Errorf("token form = %v", fake.tokenForm)
	}
	wantAuthorization := "Bearer " + fake.tokenWasExposed
	if fake.profileAuth != wantAuthorization || fake.emailAuth != wantAuthorization {
		t.Errorf("API authorization headers = %q / %q", fake.profileAuth, fake.emailAuth)
	}
	if strings.Contains(fmt.Sprintf("%+v", provider), fake.tokenWasExposed) {
		t.Error("provider retained the access token")
	}
}

func TestExchangeDoesNotTrustPublicOrUnverifiedEmail(t *testing.T) {
	tests := []struct {
		name        string
		profileBody string
		emails      any
		wantEmail   string
	}{
		{
			name:        "public email is replaced by verified primary",
			profileBody: `{"id":12345,"login":"octocat","name":"","email":"public@example.com"}`,
			emails:      []map[string]any{{"email": "primary@example.com", "primary": true, "verified": true}},
			wantEmail:   "primary@example.com",
		},
		{
			name:        "unverified primary remains unverified",
			profileBody: `{"id":12345,"login":"octocat","name":"","email":"public@example.com"}`,
			emails:      []map[string]any{{"email": "primary@example.com", "primary": true, "verified": false}},
			wantEmail:   "primary@example.com",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := newFakeGitHub(t)
			fake.profileBody = tt.profileBody
			fake.emails = tt.emails
			claims, err := fake.provider().Exchange(context.Background(), "code", "verifier", "")
			if err != nil {
				t.Fatalf("Exchange() error = %v", err)
			}
			if claims.Email != tt.wantEmail {
				t.Errorf("email = %q, want %q", claims.Email, tt.wantEmail)
			}
			wantVerified := tt.name == "public email is replaced by verified primary"
			if claims.EmailVerified != wantVerified {
				t.Errorf("EmailVerified = %v, want %v", claims.EmailVerified, wantVerified)
			}
			if claims.DisplayName != "octocat" {
				t.Errorf("DisplayName = %q, want login fallback", claims.DisplayName)
			}
		})
	}
}

func TestExchangePropagatesCanceledContext(t *testing.T) {
	fake := newFakeGitHub(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := fake.provider().Exchange(ctx, "code", "verifier", "")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Exchange() error = %v, want context.Canceled", err)
	}
}

func TestExchangeRejectsInvalidResponses(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*fakeGitHub)
	}{
		{name: "token status", mutate: func(f *fakeGitHub) { f.tokenStatus = http.StatusBadGateway }},
		{name: "profile status", mutate: func(f *fakeGitHub) { f.profileStatus = http.StatusBadGateway }},
		{name: "invalid profile", mutate: func(f *fakeGitHub) { f.profileBody = `{` }},
		{name: "oversized profile", mutate: func(f *fakeGitHub) { f.profileBody = strings.Repeat(" ", maxAPIResult+1) }},
		{name: "missing numeric ID", mutate: func(f *fakeGitHub) { f.profileBody = `{"login":"octocat"}` }},
		{name: "email status", mutate: func(f *fakeGitHub) { f.emailStatus = http.StatusBadGateway }},
		{name: "invalid emails", mutate: func(f *fakeGitHub) { f.emails = map[string]any{"unexpected": true} }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := newFakeGitHub(t)
			tt.mutate(fake)
			if _, err := fake.provider().Exchange(context.Background(), "code", "verifier", ""); err == nil {
				t.Fatal("Exchange() error = nil, want invalid response rejection")
			}
		})
	}
}

func TestProviderMetadata(t *testing.T) {
	provider := New("id", "secret", "https://app.example.com/auth/github/callback")
	if provider.ID() != "github" || provider.DisplayName() != "GitHub" || provider.EndSessionURL("https://app.example.com") != "" {
		t.Errorf("unexpected provider metadata")
	}
	if origins := provider.FormActionOrigins(); len(origins) != 1 || origins[0] != "https://github.com" {
		t.Errorf("FormActionOrigins() = %v", origins)
	}
}
