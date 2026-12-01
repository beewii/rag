package oidc

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	coreoidc "github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"

	"github.com/beewii/rag/internal/core/auth/domain"
	"github.com/beewii/rag/internal/core/auth/port/driven"
)

// Config carries everything the relying party needs. Endpoints are never
// configured: they come from the provider's discovery document.
type Config struct {
	ID                       string
	IssuerURL                string
	ClientID                 string
	ClientSecret             string
	RedirectURL              string
	Scopes                   []string
	DisplayName              string
	HTTPClient               *http.Client
	PlatformPermissionsClaim string
	// APIAudience is the audience a delegated access token must contain for
	// VerifyAccessToken. Empty refuses every access token.
	APIAudience string
}

// Provider is the OpenID Connect implementation of the auth
// driven.IdentityProvider port.
type Provider struct {
	issuer                   string
	oauth                    oauth2.Config
	verifier                 *coreoidc.IDTokenVerifier
	accessVerifier           *coreoidc.IDTokenVerifier
	apiAudience              string
	clientID                 string
	providerID               string
	displayName              string
	formActionOrigins        []string
	endSessionEndpoint       string
	httpClient               *http.Client
	platformPermissionsClaim string
}

var _ driven.IdentityProvider = (*Provider)(nil)

// New runs OpenID Connect discovery against the issuer. It fails rather than
// deferring the error to the first sign-in, so a misconfigured issuer is a
// startup failure like an unreachable database.
func New(ctx context.Context, cfg Config) (*Provider, error) {
	// The issuer is passed through untouched: it must match the "issuer" claim
	// of the discovery document byte for byte, trailing slash included.
	if cfg.HTTPClient != nil {
		ctx = coreoidc.ClientContext(ctx, cfg.HTTPClient)
	}
	provider, err := coreoidc.NewProvider(ctx, cfg.IssuerURL)
	if err != nil {
		return nil, fmt.Errorf("discover OpenID Connect provider: %w", err)
	}

	var discovery struct {
		AuthorizationEndpoint string `json:"authorization_endpoint"`
		TokenEndpoint         string `json:"token_endpoint"`
		JWKSURI               string `json:"jwks_uri"`
		EndSessionEndpoint    string `json:"end_session_endpoint"`
	}
	if err := provider.Claims(&discovery); err != nil {
		return nil, fmt.Errorf("read discovery document: %w", err)
	}
	requireHTTPS := strings.HasPrefix(cfg.IssuerURL, "https://")
	for name, raw := range map[string]string{
		"authorization_endpoint": discovery.AuthorizationEndpoint,
		"token_endpoint":         discovery.TokenEndpoint,
		"jwks_uri":               discovery.JWKSURI,
	} {
		if err := validateEndpoint(name, raw, requireHTTPS); err != nil {
			return nil, err
		}
	}
	if discovery.EndSessionEndpoint != "" {
		if err := validateEndpoint("end_session_endpoint", discovery.EndSessionEndpoint, requireHTTPS); err != nil {
			return nil, err
		}
	}

	return &Provider{
		issuer: cfg.IssuerURL,
		oauth: oauth2.Config{
			ClientID:     cfg.ClientID,
			ClientSecret: cfg.ClientSecret,
			Endpoint:     provider.Endpoint(),
			RedirectURL:  cfg.RedirectURL,
			Scopes:       cfg.Scopes,
		},
		verifier: provider.Verifier(&coreoidc.Config{ClientID: cfg.ClientID}),
		// An access token names its own audiences, checked by
		// VerifyAccessToken, with the signature algorithms of the ID token.
		accessVerifier:           provider.Verifier(&coreoidc.Config{SkipClientIDCheck: true}),
		apiAudience:              cfg.APIAudience,
		clientID:                 cfg.ClientID,
		providerID:               cfg.ID,
		displayName:              cfg.DisplayName,
		formActionOrigins:        validatedOrigins(provider.Endpoint().AuthURL, discovery.EndSessionEndpoint),
		endSessionEndpoint:       discovery.EndSessionEndpoint,
		httpClient:               cfg.HTTPClient,
		platformPermissionsClaim: strings.TrimSpace(cfg.PlatformPermissionsClaim),
	}, nil
}

func (p *Provider) ID() string {
	return p.providerID
}

func (p *Provider) DisplayName() string {
	return p.displayName
}

func (p *Provider) FormActionOrigins() []string {
	return append([]string(nil), p.formActionOrigins...)
}

func (p *Provider) AuthCodeURL(state, nonce, codeVerifier string) string {
	return p.oauth.AuthCodeURL(
		state,
		coreoidc.Nonce(nonce),
		oauth2.S256ChallengeOption(codeVerifier),
	)
}

func validatedOrigins(rawURLs ...string) []string {
	seen := make(map[string]struct{})
	var origins []string
	for _, raw := range rawURLs {
		parsed, err := url.Parse(raw)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
			continue
		}
		origin := parsed.Scheme + "://" + parsed.Host
		if _, exists := seen[origin]; exists {
			continue
		}
		seen[origin] = struct{}{}
		origins = append(origins, origin)
	}
	return origins
}

func (p *Provider) Exchange(ctx context.Context, code, codeVerifier, nonce string) (domain.Claims, error) {
	if p.httpClient != nil {
		ctx = coreoidc.ClientContext(ctx, p.httpClient)
		ctx = context.WithValue(ctx, oauth2.HTTPClient, p.httpClient)
	}
	token, err := p.oauth.Exchange(ctx, code, oauth2.VerifierOption(codeVerifier))
	if err != nil {
		return domain.Claims{}, fmt.Errorf("exchange authorization code: %w", err)
	}
	rawIDToken, ok := token.Extra("id_token").(string)
	if !ok {
		return domain.Claims{}, errors.New("token response carries no id_token")
	}
	idToken, err := p.verifier.Verify(ctx, rawIDToken)
	if err != nil {
		return domain.Claims{}, fmt.Errorf("verify ID token: %w", err)
	}
	if subtle.ConstantTimeCompare([]byte(idToken.Nonce), []byte(nonce)) != 1 {
		return domain.Claims{}, errors.New("ID token nonce does not match the authorization request")
	}

	var payload struct {
		Email             string `json:"email"`
		EmailVerified     bool   `json:"email_verified"`
		Name              string `json:"name"`
		PreferredUsername string `json:"preferred_username"`
		AuthorizedParty   string `json:"azp"`
	}
	if err := idToken.Claims(&payload); err != nil {
		return domain.Claims{}, fmt.Errorf("read ID token claims: %w", err)
	}
	var platformPermissions []string
	if p.platformPermissionsClaim != "" {
		var allClaims map[string]json.RawMessage
		if err := idToken.Claims(&allClaims); err != nil {
			return domain.Claims{}, fmt.Errorf("read ID token platform claims: %w", err)
		}
		if raw, ok := allClaims[p.platformPermissionsClaim]; ok {
			if err := json.Unmarshal(raw, &platformPermissions); err != nil {
				return domain.Claims{}, fmt.Errorf("platform permissions claim %q must be an array of strings: %w", p.platformPermissionsClaim, err)
			}
		}
	}
	// The verifier already requires this client among the audiences. A token
	// with other audiences, such as the project Zitadel adds to every ID
	// token, must name this client as its authorized party (OpenID Connect
	// Core 3.1.3.7).
	if (payload.AuthorizedParty != "" || len(idToken.Audience) > 1) && subtle.ConstantTimeCompare([]byte(payload.AuthorizedParty), []byte(p.clientID)) != 1 {
		return domain.Claims{}, errors.New("ID token authorized party does not match this client")
	}

	return domain.Claims{
		Issuer:              idToken.Issuer,
		Subject:             idToken.Subject,
		Email:               payload.Email,
		EmailVerified:       payload.EmailVerified,
		DisplayName:         displayName(payload.Name, payload.PreferredUsername, payload.Email),
		PlatformPermissions: platformPermissions,
	}, nil
}

func validateEndpoint(name, raw string, requireHTTPS bool) error {
	parsed, err := url.Parse(raw)
	if err != nil || !parsed.IsAbs() || parsed.Host == "" || parsed.User != nil || parsed.Fragment != "" {
		return fmt.Errorf("discovery %s must be an absolute URL without credentials or fragment", name)
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return fmt.Errorf("discovery %s must use http or https", name)
	}
	if requireHTTPS && parsed.Scheme != "https" {
		return fmt.Errorf("discovery %s must use https", name)
	}
	return nil
}

// EndSessionURL builds the RP-initiated logout URL. The raw ID token is never
// persisted, so the request identifies the client with client_id rather than
// id_token_hint.
func (p *Provider) EndSessionURL(postLogoutRedirectURI string) string {
	if p.endSessionEndpoint == "" {
		return ""
	}
	endpoint, err := url.Parse(p.endSessionEndpoint)
	if err != nil {
		return ""
	}
	query := endpoint.Query()
	query.Set("client_id", p.clientID)
	if postLogoutRedirectURI != "" {
		query.Set("post_logout_redirect_uri", postLogoutRedirectURI)
	}
	endpoint.RawQuery = query.Encode()
	return endpoint.String()
}

// displayName prefers the provider's own label, then the username, and falls
// back to the local part of the email so the UI always has something to show.
func displayName(name, preferredUsername, email string) string {
	for _, candidate := range []string{name, preferredUsername} {
		if trimmed := strings.TrimSpace(candidate); trimmed != "" {
			return trimmed
		}
	}
	if local, _, found := strings.Cut(email, "@"); found {
		return local
	}
	return ""
}
