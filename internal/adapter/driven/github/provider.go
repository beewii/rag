package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	gothgithub "github.com/markbates/goth/providers/github"
	"golang.org/x/oauth2"

	"github.com/kvitrvn/go-saas/internal/core/auth/domain"
	"github.com/kvitrvn/go-saas/internal/core/auth/port/driven"
)

const (
	providerID   = "github"
	displayName  = "GitHub"
	issuer       = "https://github.com"
	maxAPIResult = 1 << 20
)

var githubScopes = []string{"read:user", "user:email"}

type endpoints struct {
	auth    string
	token   string
	profile string
	email   string
}

var defaultEndpoints = endpoints{
	auth:    gothgithub.AuthURL,
	token:   gothgithub.TokenURL,
	profile: gothgithub.ProfileURL,
	email:   gothgithub.EmailURL,
}

// Provider implements direct GitHub OAuth with application-owned state and
// PKCE. Goth is used only for GitHub's profile mapping.
type Provider struct {
	clientID     string
	clientSecret string
	redirectURL  string
	endpoints    endpoints
	httpClient   *http.Client
	oauth        oauth2.Config
	origins      []string
}

var _ driven.IdentityProvider = (*Provider)(nil)

func New(clientID, clientSecret, redirectURL string) *Provider {
	return newProvider(clientID, clientSecret, redirectURL, defaultEndpoints, nil)
}

func NewWithHTTPClient(clientID, clientSecret, redirectURL string, client *http.Client) *Provider {
	return newProvider(clientID, clientSecret, redirectURL, defaultEndpoints, client)
}

func newProvider(clientID, clientSecret, redirectURL string, endpoint endpoints, client *http.Client) *Provider {
	return &Provider{
		clientID:     clientID,
		clientSecret: clientSecret,
		redirectURL:  redirectURL,
		endpoints:    endpoint,
		httpClient:   client,
		oauth: oauth2.Config{
			ClientID:     clientID,
			ClientSecret: clientSecret,
			RedirectURL:  redirectURL,
			Endpoint: oauth2.Endpoint{
				AuthURL:  endpoint.auth,
				TokenURL: endpoint.token,
			},
			Scopes: append([]string(nil), githubScopes...),
		},
		origins: validOrigins(endpoint.auth),
	}
}

func (*Provider) ID() string { return providerID }

func (*Provider) DisplayName() string { return displayName }

func (p *Provider) FormActionOrigins() []string {
	return append([]string(nil), p.origins...)
}

func (p *Provider) AuthCodeURL(state, _ string, codeVerifier string) string {
	return p.oauth.AuthCodeURL(state, oauth2.S256ChallengeOption(codeVerifier))
}

func (p *Provider) Exchange(ctx context.Context, code, codeVerifier, _ string) (domain.Claims, error) {
	exchangeCtx := context.WithValue(ctx, oauth2.HTTPClient, contextualClient(ctx, p.httpClient))
	token, err := p.oauth.Exchange(exchangeCtx, code, oauth2.VerifierOption(codeVerifier))
	if err != nil {
		return domain.Claims{}, fmt.Errorf("exchange GitHub authorization code: %w", err)
	}
	if !token.Valid() || token.AccessToken == "" {
		return domain.Claims{}, errors.New("github returned an invalid access token")
	}

	client := contextualClient(ctx, p.httpClient)
	gothProvider := gothgithub.NewCustomisedURL(
		p.clientID,
		p.clientSecret,
		p.redirectURL,
		p.endpoints.auth,
		p.endpoints.token,
		p.endpoints.profile,
		p.endpoints.email,
		"read:user",
	)
	gothProvider.HTTPClient = client
	user, err := gothProvider.FetchUser(&gothgithub.Session{AccessToken: token.AccessToken})
	if err != nil {
		return domain.Claims{}, fmt.Errorf("fetch GitHub profile: %w", err)
	}
	if user.UserID == "" || user.UserID == "0" {
		return domain.Claims{}, errors.New("github profile carries no numeric user ID")
	}

	email, verified, err := p.primaryEmail(ctx, client, token.AccessToken)
	if err != nil {
		return domain.Claims{}, err
	}
	if email == "" {
		email = strings.TrimSpace(user.Email)
	}

	return domain.Claims{
		Issuer:        issuer,
		Subject:       user.UserID,
		Email:         email,
		EmailVerified: verified,
		DisplayName:   firstNonBlank(user.Name, user.NickName, emailLocalPart(email)),
	}, nil
}

func (*Provider) EndSessionURL(string) string { return "" }

func (p *Provider) primaryEmail(ctx context.Context, client *http.Client, accessToken string) (string, bool, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, p.endpoints.email, nil)
	if err != nil {
		return "", false, fmt.Errorf("create GitHub email request: %w", err)
	}
	request.Header.Set("Authorization", "Bearer "+accessToken)
	request.Header.Set("Accept", "application/vnd.github+json")
	response, err := client.Do(request)
	if err != nil {
		return "", false, fmt.Errorf("fetch GitHub emails: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return "", false, fmt.Errorf("github email API returned status %d", response.StatusCode)
	}

	var emails []struct {
		Email    string `json:"email"`
		Primary  bool   `json:"primary"`
		Verified bool   `json:"verified"`
	}
	decoder := json.NewDecoder(io.LimitReader(response.Body, maxAPIResult+1))
	if err := decoder.Decode(&emails); err != nil {
		return "", false, fmt.Errorf("decode GitHub emails: %w", err)
	}
	for _, candidate := range emails {
		if candidate.Primary && candidate.Verified {
			return strings.TrimSpace(candidate.Email), true, nil
		}
	}
	for _, candidate := range emails {
		if candidate.Primary {
			return strings.TrimSpace(candidate.Email), false, nil
		}
	}
	return "", false, nil
}

type contextualTransport struct {
	ctx  context.Context
	base http.RoundTripper
}

func (t contextualTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	response, err := t.base.RoundTrip(request.Clone(t.ctx))
	if err != nil {
		return nil, err
	}
	if response.Body != nil {
		response.Body = http.MaxBytesReader(nil, response.Body, maxAPIResult)
	}
	return response, nil
}

func contextualClient(ctx context.Context, source *http.Client) *http.Client {
	base := http.DefaultTransport
	client := &http.Client{}
	if source != nil {
		*client = *source
		if source.Transport != nil {
			base = source.Transport
		}
	}
	client.Transport = contextualTransport{ctx: ctx, base: base}
	return client
}

func validOrigins(rawURLs ...string) []string {
	var origins []string
	for _, raw := range rawURLs {
		parsed, err := url.Parse(raw)
		if err == nil && (parsed.Scheme == "http" || parsed.Scheme == "https") && parsed.Host != "" {
			origins = append(origins, parsed.Scheme+"://"+parsed.Host)
		}
	}
	return origins
}

func firstNonBlank(values ...string) string {
	for _, value := range values {
		if value = strings.TrimSpace(value); value != "" {
			return value
		}
	}
	return ""
}

func emailLocalPart(email string) string {
	local, _, _ := strings.Cut(email, "@")
	return local
}

func (p *Provider) VerifyLogoutToken(context.Context, string) (domain.LogoutClaims, error) {
	return domain.LogoutClaims{}, domain.ErrLogoutUnsupported
}
