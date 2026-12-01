package oidc

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

const (
	testClientID = "rag-test"
	testSubject  = "subject-1"
	testKeyID    = "test-key"
)

// fakeIdentityProvider serves the three endpoints a relying party needs: the
// discovery document, the JWKS, and the token endpoint. The ID token is signed
// with the standard library so the test depends on no JWT library of its own.
type fakeIdentityProvider struct {
	server *httptest.Server
	// published is the key advertised in the JWKS; signing is the key that
	// actually signs the ID token. They differ only in the forgery test.
	published *rsa.PrivateKey
	signing   *rsa.PrivateKey

	claims      map[string]any
	omitIDToken bool
	// withEndSession advertises an end_session_endpoint.
	withEndSession bool

	seenForm url.Values
}

func newFakeIdentityProvider(t *testing.T) *fakeIdentityProvider {
	t.Helper()
	key := newKey(t)
	provider := &fakeIdentityProvider{published: key, signing: key}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		document := map[string]any{
			"issuer":                                provider.issuer(),
			"authorization_endpoint":                provider.issuer() + "/authorize",
			"token_endpoint":                        provider.issuer() + "/token",
			"jwks_uri":                              provider.issuer() + "/jwks",
			"response_types_supported":              []string{"code"},
			"subject_types_supported":               []string{"public"},
			"id_token_signing_alg_values_supported": []string{"RS256"},
		}
		if provider.withEndSession {
			document["end_session_endpoint"] = provider.issuer() + "/end-session"
		}
		writeJSON(w, document)
	})
	mux.HandleFunc("GET /jwks", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{"keys": []any{publicJWK(&provider.published.PublicKey)}})
	})
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "bad form", http.StatusBadRequest)
			return
		}
		provider.seenForm = r.PostForm
		response := map[string]any{
			"access_token": "an-access-token",
			"token_type":   "Bearer",
			"expires_in":   3600,
		}
		if !provider.omitIDToken {
			response["id_token"] = signJWT(t, provider.signing, provider.claims)
		}
		writeJSON(w, response)
	})

	provider.server = httptest.NewServer(mux)
	t.Cleanup(provider.server.Close)
	provider.claims = map[string]any{
		"iss":                provider.issuer(),
		"sub":                testSubject,
		"aud":                testClientID,
		"exp":                time.Now().Add(time.Hour).Unix(),
		"iat":                time.Now().Unix(),
		"nonce":              "the-nonce",
		"email":              "ada@example.com",
		"email_verified":     true,
		"name":               "Ada Lovelace",
		"preferred_username": "ada",
		"permissions":        []string{"member", "admin:platform"},
	}
	return provider
}

func (f *fakeIdentityProvider) issuer() string {
	return f.server.URL
}

func newKey(t *testing.T) *rsa.PrivateKey {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	return key
}

func publicJWK(key *rsa.PublicKey) map[string]any {
	exponent := make([]byte, 8)
	binary.BigEndian.PutUint64(exponent, uint64(key.E))
	return map[string]any{
		"kty": "RSA",
		"kid": testKeyID,
		"alg": "RS256",
		"use": "sig",
		"n":   base64.RawURLEncoding.EncodeToString(key.N.Bytes()),
		"e":   base64.RawURLEncoding.EncodeToString(bytes.TrimLeft(exponent, "\x00")),
	}
}

func signJWT(t *testing.T, key *rsa.PrivateKey, claims map[string]any) string {
	t.Helper()
	header := encodeSegment(t, map[string]any{"alg": "RS256", "typ": "JWT", "kid": testKeyID})
	payload := encodeSegment(t, claims)
	input := header + "." + payload
	digest := sha256.Sum256([]byte(input))
	signature, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
	if err != nil {
		t.Fatalf("sign ID token: %v", err)
	}
	return input + "." + base64.RawURLEncoding.EncodeToString(signature)
}

func encodeSegment(t *testing.T, value any) string {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal JWT segment: %v", err)
	}
	return base64.RawURLEncoding.EncodeToString(encoded)
}

func writeJSON(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(value)
}

func newProvider(t *testing.T, fake *fakeIdentityProvider) *Provider {
	t.Helper()
	provider, err := New(context.Background(), Config{
		ID:                       "oidc",
		IssuerURL:                fake.issuer(),
		ClientID:                 testClientID,
		ClientSecret:             "the-secret",
		RedirectURL:              "https://app.example.com/oidc/callback",
		Scopes:                   []string{"openid", "profile", "email"},
		DisplayName:              "Test IdP",
		PlatformPermissionsClaim: "permissions",
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	return provider
}

func TestNewFailsOnAnUnreachableIssuer(t *testing.T) {
	// Listen then close immediately to get a port that is guaranteed dead.
	server := httptest.NewServer(http.NotFoundHandler())
	issuer := server.URL
	server.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, err := New(ctx, Config{IssuerURL: issuer, ClientID: testClientID}); err == nil {
		t.Fatal("New() error = nil, want a discovery failure")
	}
}

func TestAuthCodeURLCarriesStateNonceAndPKCE(t *testing.T) {
	fake := newFakeIdentityProvider(t)
	provider := newProvider(t, fake)

	const verifier = "a-code-verifier-long-enough-for-rfc7636-xx"
	raw := provider.AuthCodeURL("the-state", "the-nonce", verifier)
	parsed, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("parse authorization URL: %v", err)
	}
	query := parsed.Query()

	for key, want := range map[string]string{
		"state":                 "the-state",
		"nonce":                 "the-nonce",
		"response_type":         "code",
		"client_id":             testClientID,
		"redirect_uri":          "https://app.example.com/oidc/callback",
		"scope":                 "openid profile email",
		"code_challenge_method": "S256",
	} {
		if got := query.Get(key); got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
	if query.Get("code_challenge") == "" {
		t.Error("missing code_challenge")
	}
	// The verifier itself must never travel: only its S256 challenge does.
	if strings.Contains(raw, verifier) {
		t.Error("the PKCE verifier must not appear in the authorization URL")
	}
}

func TestExchangeReturnsVerifiedClaims(t *testing.T) {
	fake := newFakeIdentityProvider(t)
	provider := newProvider(t, fake)

	claims, err := provider.Exchange(context.Background(), "the-code", "the-verifier", "the-nonce")
	if err != nil {
		t.Fatalf("Exchange() error = %v", err)
	}

	if claims.Issuer != fake.issuer() || claims.Subject != testSubject {
		t.Errorf("issuer/subject = %q/%q, want %q/%q", claims.Issuer, claims.Subject, fake.issuer(), testSubject)
	}
	if claims.Email != "ada@example.com" || !claims.EmailVerified {
		t.Errorf("email = %q, verified = %v", claims.Email, claims.EmailVerified)
	}
	if claims.DisplayName != "Ada Lovelace" {
		t.Errorf("display name = %q, want %q", claims.DisplayName, "Ada Lovelace")
	}
	if len(claims.PlatformPermissions) != 2 || claims.PlatformPermissions[1] != "admin:platform" {
		t.Fatalf("platform permissions=%v", claims.PlatformPermissions)
	}
	if got := fake.seenForm.Get("code_verifier"); got != "the-verifier" {
		t.Errorf("code_verifier = %q, want the-verifier", got)
	}
	if got := fake.seenForm.Get("grant_type"); got != "authorization_code" {
		t.Errorf("grant_type = %q, want authorization_code", got)
	}
}

func TestExchangeRejectsInvalidTokens(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(t *testing.T, f *fakeIdentityProvider)
	}{
		{
			name:   "nonce mismatch",
			mutate: func(_ *testing.T, f *fakeIdentityProvider) { f.claims["nonce"] = "another-nonce" },
		},
		{
			name:   "no nonce at all",
			mutate: func(_ *testing.T, f *fakeIdentityProvider) { delete(f.claims, "nonce") },
		},
		{
			name:   "wrong audience",
			mutate: func(_ *testing.T, f *fakeIdentityProvider) { f.claims["aud"] = "another-client" },
		},
		{
			name: "multiple audiences without an authorized party",
			mutate: func(_ *testing.T, f *fakeIdentityProvider) {
				f.claims["aud"] = []string{testClientID, "another-client"}
			},
		},
		{
			name: "multiple audiences authorized for another client",
			mutate: func(_ *testing.T, f *fakeIdentityProvider) {
				f.claims["aud"], f.claims["azp"] = []string{testClientID, "another-client"}, "another-client"
			},
		},
		{
			name: "authorized party without this client as audience",
			mutate: func(_ *testing.T, f *fakeIdentityProvider) {
				f.claims["aud"], f.claims["azp"] = []string{"a-project", "another-client"}, testClientID
			},
		},
		{
			name:   "wrong authorized party",
			mutate: func(_ *testing.T, f *fakeIdentityProvider) { f.claims["azp"] = "another-client" },
		},
		{
			name: "expired token",
			mutate: func(_ *testing.T, f *fakeIdentityProvider) {
				f.claims["exp"] = time.Now().Add(-time.Hour).Unix()
			},
		},
		{
			name:   "wrong issuer",
			mutate: func(_ *testing.T, f *fakeIdentityProvider) { f.claims["iss"] = "https://attacker.example" },
		},
		{
			name:   "signed by another key",
			mutate: func(t *testing.T, f *fakeIdentityProvider) { f.signing = newKey(t) },
		},
		{
			name:   "no ID token in the response",
			mutate: func(_ *testing.T, f *fakeIdentityProvider) { f.omitIDToken = true },
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := newFakeIdentityProvider(t)
			provider := newProvider(t, fake)
			tt.mutate(t, fake)

			if _, err := provider.Exchange(context.Background(), "the-code", "the-verifier", "the-nonce"); err == nil {
				t.Fatal("Exchange() error = nil, want the token to be rejected")
			}
		})
	}
}

// A provider may add audiences of its own to an ID token, as Zitadel does
// with the project of the client. The token signs in when this client is its
// authorized party.
func TestExchangeAcceptsAnotherAudienceWithThisClientAsAuthorizedParty(t *testing.T) {
	fake := newFakeIdentityProvider(t)
	provider := newProvider(t, fake)
	fake.claims["aud"], fake.claims["azp"] = []string{"a-project", testClientID}, testClientID
	claims, err := provider.Exchange(context.Background(), "the-code", "the-verifier", "the-nonce")
	if err != nil || claims.Subject != testSubject {
		t.Fatalf("Exchange() = %+v, %v", claims, err)
	}
}

func TestEndSessionURL(t *testing.T) {
	t.Run("advertised", func(t *testing.T) {
		fake := newFakeIdentityProvider(t)
		fake.withEndSession = true
		provider := newProvider(t, fake)

		raw := provider.EndSessionURL("https://app.example.com/sign-in")
		parsed, err := url.Parse(raw)
		if err != nil {
			t.Fatalf("parse end-session URL: %v", err)
		}
		if parsed.Path != "/end-session" {
			t.Errorf("path = %q, want /end-session", parsed.Path)
		}
		if got := parsed.Query().Get("client_id"); got != testClientID {
			t.Errorf("client_id = %q, want %q", got, testClientID)
		}
		if got := parsed.Query().Get("post_logout_redirect_uri"); got != "https://app.example.com/sign-in" {
			t.Errorf("post_logout_redirect_uri = %q", got)
		}
	})

	t.Run("not advertised", func(t *testing.T) {
		fake := newFakeIdentityProvider(t)
		provider := newProvider(t, fake)

		if got := provider.EndSessionURL("https://app.example.com/sign-in"); got != "" {
			t.Errorf("EndSessionURL() = %q, want empty", got)
		}
	})
}

func TestDisplayNameFallsBack(t *testing.T) {
	tests := []struct {
		name              string
		claimName         string
		preferredUsername string
		email             string
		want              string
	}{
		{name: "name wins", claimName: "Ada Lovelace", preferredUsername: "ada", email: "ada@example.com", want: "Ada Lovelace"},
		{name: "username next", preferredUsername: "ada", email: "ada@example.com", want: "ada"},
		{name: "email local part last", email: "ada@example.com", want: "ada"},
		{name: "blank name is ignored", claimName: "   ", preferredUsername: "ada", want: "ada"},
		{name: "nothing usable", want: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := displayName(tt.claimName, tt.preferredUsername, tt.email); got != tt.want {
				t.Errorf("displayName() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestProviderDisplayName(t *testing.T) {
	provider := newProvider(t, newFakeIdentityProvider(t))
	if got := provider.DisplayName(); got != "Test IdP" {
		t.Errorf("DisplayName() = %q, want %q", got, "Test IdP")
	}
	if provider.ID() != "oidc" {
		t.Errorf("ID() = %q, want oidc", provider.ID())
	}
	if origins := provider.FormActionOrigins(); len(origins) != 1 || !strings.HasPrefix(origins[0], "http://") {
		t.Errorf("FormActionOrigins() = %v", origins)
	}
}

func TestValidateEndpointRejectsInsecureOrMalformedDiscoveryURLs(t *testing.T) {
	for _, raw := range []string{
		"http://idp.example.com/token",
		"https://user@idp.example.com/token",
		"https://idp.example.com/token#fragment",
		"/token",
	} {
		if err := validateEndpoint("token_endpoint", raw, true); err == nil {
			t.Errorf("validateEndpoint(%q) error = nil", raw)
		}
	}
	if err := validateEndpoint("token_endpoint", "https://idp.example.com/token", true); err != nil {
		t.Errorf("valid HTTPS endpoint rejected: %v", err)
	}
}
