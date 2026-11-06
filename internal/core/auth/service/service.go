// Package service orchestrates tenant-aware provider authentication and
// host-local database sessions.
package service

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/kvitrvn/go-saas/internal/core/auth/domain"
	"github.com/kvitrvn/go-saas/internal/core/auth/port/driven"
)

var (
	ErrUnknownProvider       = errors.New("unknown identity provider")
	ErrInvalidState          = errors.New("invalid or expired authorization state")
	ErrInvalidHandoff        = errors.New("invalid or expired session handoff")
	ErrProvider              = errors.New("identity provider rejected the authorization")
	ErrUnusableClaims        = errors.New("identity provider returned unusable claims")
	ErrEmailNotVerified      = errors.New("email is not verified by the identity provider")
	ErrAccountNotProvisioned = errors.New("no account is provisioned for this identity")
	ErrAccountDisabled       = errors.New("account is disabled")
	ErrSessionNotFound       = errors.New("session not found")
	ErrInvalidAccount        = errors.New("invalid account representation")
)

const (
	tokenBytes     = 32
	flowTokenBytes = 16 + tokenBytes
)

type Dependencies struct {
	Users                 driven.UserStore
	Sessions              driven.HostSessionStore
	AuthRequests          driven.AuthRequestStore
	Handoffs              driven.HandoffStore
	Providers             []driven.IdentityProvider
	Logger                *slog.Logger
	Standalone            bool
	Development           bool
	DevPlatformAdminEmail string
}

type Service struct {
	users                 driven.UserStore
	sessions              driven.HostSessionStore
	authRequests          driven.AuthRequestStore
	handoffs              driven.HandoffStore
	providers             []driven.IdentityProvider
	providerByID          map[string]driven.IdentityProvider
	logger                *slog.Logger
	sessionTTL            time.Duration
	authRequestTTL        time.Duration
	handoffTTL            time.Duration
	now                   func() time.Time
	standalone            bool
	development           bool
	devPlatformAdminEmail string
}

func New(deps Dependencies, sessionTTL, authRequestTTL, handoffTTL time.Duration) (*Service, error) {
	if deps.Users == nil || deps.Sessions == nil || deps.AuthRequests == nil || deps.Handoffs == nil {
		return nil, errors.New("authentication stores must not be nil")
	}
	providerByID := make(map[string]driven.IdentityProvider, len(deps.Providers))
	for _, provider := range deps.Providers {
		if provider == nil || provider.ID() == "" {
			return nil, errors.New("identity provider ID must not be empty")
		}
		if _, exists := providerByID[provider.ID()]; exists {
			return nil, fmt.Errorf("duplicate identity provider ID %q", provider.ID())
		}
		providerByID[provider.ID()] = provider
	}
	logger := deps.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &Service{users: deps.Users, sessions: deps.Sessions, authRequests: deps.AuthRequests, handoffs: deps.Handoffs, providers: append([]driven.IdentityProvider(nil), deps.Providers...), providerByID: providerByID, logger: logger, sessionTTL: sessionTTL, authRequestTTL: authRequestTTL, handoffTTL: handoffTTL, now: time.Now, standalone: deps.Standalone, development: deps.Development, devPlatformAdminEmail: domain.NormalizeEmail(deps.DevPlatformAdminEmail)}, nil
}

func (s *Service) Providers() []domain.Provider {
	result := make([]domain.Provider, 0, len(s.providers))
	for _, provider := range s.providers {
		result = append(result, domain.Provider{ID: provider.ID(), Name: provider.DisplayName()})
	}
	return result
}

func (s *Service) FormActionOrigins() []string {
	seen := map[string]struct{}{}
	var result []string
	for _, provider := range s.providers {
		for _, origin := range provider.FormActionOrigins() {
			if origin == "" {
				continue
			}
			if _, ok := seen[origin]; ok {
				continue
			}
			seen[origin] = struct{}{}
			result = append(result, origin)
		}
	}
	return result
}

func (s *Service) StartTenantSignIn(ctx context.Context, tenantID, hostname, providerID string) (string, string, error) {
	if _, ok := s.providerByID[providerID]; !ok {
		return "", "", ErrUnknownProvider
	}
	start, startHash, err := newFlowToken(tenantID)
	if err != nil {
		return "", "", fmt.Errorf("generate sign-in start token: %w", err)
	}
	binding, bindingHash, err := newToken()
	if err != nil {
		return "", "", fmt.Errorf("generate tenant browser binding: %w", err)
	}
	if err := s.authRequests.CreateStart(ctx, tenantID, hostname, startHash, bindingHash, providerID, s.now().Add(s.authRequestTTL)); err != nil {
		return "", "", fmt.Errorf("create authorization request: %w", err)
	}
	return start, binding, nil
}

func (s *Service) ContinueSignIn(ctx context.Context, startToken string) (domain.ProviderRedirect, error) {
	tenantID, startHash, err := flowToken(startToken)
	if err != nil {
		return domain.ProviderRedirect{}, ErrInvalidState
	}
	state, stateHash, err := newFlowToken(tenantID)
	if err != nil {
		return domain.ProviderRedirect{}, fmt.Errorf("generate authorization state: %w", err)
	}
	browserBinding, browserBindingHash, err := newToken()
	if err != nil {
		return domain.ProviderRedirect{}, fmt.Errorf("generate browser binding: %w", err)
	}
	nonce, _, err := newToken()
	if err != nil {
		return domain.ProviderRedirect{}, fmt.Errorf("generate nonce: %w", err)
	}
	verifier, _, err := newToken()
	if err != nil {
		return domain.ProviderRedirect{}, fmt.Errorf("generate PKCE verifier: %w", err)
	}
	request, err := s.authRequests.Continue(ctx, tenantID, startHash, stateHash, browserBindingHash, nonce, verifier, s.now())
	if errors.Is(err, domain.ErrNotFound) {
		return domain.ProviderRedirect{}, ErrInvalidState
	}
	if err != nil {
		return domain.ProviderRedirect{}, fmt.Errorf("continue authorization request: %w", err)
	}
	provider, ok := s.providerByID[request.ProviderID]
	if !ok {
		return domain.ProviderRedirect{}, ErrUnknownProvider
	}
	return domain.ProviderRedirect{URL: provider.AuthCodeURL(state, nonce, verifier), BrowserBinding: browserBinding}, nil
}

func (s *Service) CompleteProviderSignIn(ctx context.Context, callback domain.ProviderCallback) (domain.SessionHandoff, error) {
	providerID := callback.ProviderID
	provider, ok := s.providerByID[providerID]
	if !ok {
		return domain.SessionHandoff{}, ErrUnknownProvider
	}
	tenantID, stateHash, err := flowToken(callback.State)
	if err != nil {
		return domain.SessionHandoff{}, ErrInvalidState
	}
	browserBindingHash, err := tokenHash(callback.BrowserBinding, tokenBytes)
	if err != nil {
		return domain.SessionHandoff{}, ErrInvalidState
	}
	request, err := s.authRequests.ConsumeProvider(ctx, tenantID, stateHash, browserBindingHash, s.now())
	if errors.Is(err, domain.ErrNotFound) {
		return domain.SessionHandoff{}, ErrInvalidState
	}
	if err != nil {
		return domain.SessionHandoff{}, fmt.Errorf("consume authorization request: %w", err)
	}
	if request.ProviderID != providerID {
		return domain.SessionHandoff{}, ErrInvalidState
	}
	claims, err := provider.Exchange(ctx, callback.Code, request.CodeVerifier, request.Nonce)
	if err != nil {
		s.logger.WarnContext(ctx, "authorization code exchange failed", "provider", providerID, "tenant_id", tenantID)
		return domain.SessionHandoff{}, ErrProvider
	}
	principalID, activeTenantID := "", ""
	principals := s.users
	platformRole := platformRoleForClaims(claims)
	if s.development && s.devPlatformAdminEmail != "" && claims.EmailVerified && domain.NormalizeEmail(claims.Email) == s.devPlatformAdminEmail {
		platformRole = "admin:platform"
	}
	principal, accesses, resolveErr := principals.ResolvePrincipal(ctx, claims, platformRole, s.standalone && platformRole == "admin:platform", s.now())
	if errors.Is(resolveErr, domain.ErrNotFound) {
		return domain.SessionHandoff{}, ErrAccountNotProvisioned
	}
	if resolveErr != nil {
		return domain.SessionHandoff{}, fmt.Errorf("resolve principal: %w", resolveErr)
	}
	principalID = principal.ID
	if request.TenantID != "" {
		for _, access := range accesses {
			if access.TenantID == request.TenantID {
				activeTenantID = access.TenantID
				break
			}
		}
		if activeTenantID == "" {
			return domain.SessionHandoff{}, ErrAccountNotProvisioned
		}
	} else if len(accesses) == 1 {
		activeTenantID = accesses[0].TenantID
	}
	if err := principals.RecordPrincipalSignIn(ctx, principal.ID, claims.Issuer, claims.Subject, s.now()); err != nil {
		return domain.SessionHandoff{}, fmt.Errorf("record principal sign-in: %w", err)
	}
	codeToken, codeHash, err := newToken()
	if err != nil {
		return domain.SessionHandoff{}, fmt.Errorf("generate session handoff: %w", err)
	}
	now := s.now()
	if err := s.handoffs.Create(ctx, activeTenantID, request.TenantHostname, principalID, providerID, codeHash, request.TenantBindingHash, now.Add(s.handoffTTL), request.CreatedAt); err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			return domain.SessionHandoff{}, ErrInvalidState
		}
		return domain.SessionHandoff{}, fmt.Errorf("create session handoff: %w", err)
	}
	return domain.SessionHandoff{TenantID: activeTenantID, Hostname: request.TenantHostname, Code: codeToken}, nil
}

func (s *Service) CancelProviderSignIn(ctx context.Context, callback domain.ProviderCallback) (string, error) {
	providerID := callback.ProviderID
	if _, ok := s.providerByID[providerID]; !ok {
		return "", ErrUnknownProvider
	}
	tenantID, stateHash, err := flowToken(callback.State)
	if err != nil {
		return "", ErrInvalidState
	}
	bindingHash, err := tokenHash(callback.BrowserBinding, tokenBytes)
	if err != nil {
		return "", ErrInvalidState
	}
	request, err := s.authRequests.ConsumeProvider(ctx, tenantID, stateHash, bindingHash, s.now())
	if errors.Is(err, domain.ErrNotFound) {
		return "", ErrInvalidState
	}
	if err != nil {
		return "", fmt.Errorf("consume refused authorization request: %w", err)
	}
	if request.ProviderID != providerID {
		return "", ErrInvalidState
	}
	return request.TenantHostname, nil
}

func (s *Service) CompleteSessionHandoff(ctx context.Context, handoff domain.SessionHandoffRequest) (string, error) {
	codeHash, err := tokenHash(handoff.Code, tokenBytes)
	if err != nil {
		return "", ErrInvalidHandoff
	}
	bindingHash, err := tokenHash(handoff.TenantBinding, tokenBytes)
	if err != nil {
		return "", ErrInvalidHandoff
	}
	raw, hash, err := newToken()
	if err != nil {
		return "", fmt.Errorf("generate session token: %w", err)
	}
	previousHash, _ := tokenHash(handoff.PreviousSession, tokenBytes)
	now := s.now()
	err = s.handoffs.Complete(ctx, domain.HandoffCompletion{TenantID: handoff.TenantID, Hostname: handoff.Hostname, CodeHash: codeHash, BindingHash: bindingHash, TokenHash: hash, PreviousTokenHash: previousHash, Now: now, ExpiresAt: now.Add(s.sessionTTL)})
	if errors.Is(err, domain.ErrNotFound) {
		return "", ErrInvalidHandoff
	}
	if err != nil {
		return "", fmt.Errorf("complete session handoff: %w", err)
	}
	return raw, nil
}

func (s *Service) ResolveHostSession(ctx context.Context, hostname, tenantID, rawToken string) (domain.Identity, error) {
	hash, err := tokenHash(rawToken, tokenBytes)
	if err != nil {
		return domain.Identity{}, ErrSessionNotFound
	}
	sessions := s.sessions
	identity, err := sessions.IdentityByHostTokenHash(ctx, hostname, tenantID, hash, s.now())
	if errors.Is(err, domain.ErrNotFound) {
		return domain.Identity{}, ErrSessionNotFound
	}
	if err != nil {
		return domain.Identity{}, fmt.Errorf("resolve hostname-bound session: %w", err)
	}
	if tenantID != "" && identity.TenantID != tenantID {
		return domain.Identity{}, ErrSessionNotFound
	}
	return identity, nil
}

func (s *Service) ListPrincipalTenants(ctx context.Context, principalID string) ([]domain.TenantAccess, error) {
	principals := s.users
	result, err := principals.ListPrincipalTenants(ctx, principalID)
	if err != nil {
		return nil, fmt.Errorf("list principal tenants: %w", err)
	}
	return result, nil
}

func (s *Service) SelectTenant(ctx context.Context, hostname, rawToken, tenantID string) (domain.Identity, error) {
	hash, err := tokenHash(rawToken, tokenBytes)
	if err != nil {
		return domain.Identity{}, ErrSessionNotFound
	}
	sessions := s.sessions
	identity, err := sessions.SelectTenant(ctx, hostname, hash, tenantID, s.now())
	if errors.Is(err, domain.ErrNotFound) {
		return domain.Identity{}, ErrAccountNotProvisioned
	}
	if err != nil {
		return domain.Identity{}, fmt.Errorf("select active tenant: %w", err)
	}
	return identity, nil
}

func (s *Service) SignOutHost(ctx context.Context, hostname, rawToken, postLogoutURL string) (string, error) {
	hash, err := tokenHash(rawToken, tokenBytes)
	if err != nil {
		return "", nil
	}
	sessions := s.sessions
	providerID, err := sessions.DeleteForHost(ctx, hostname, hash)
	if errors.Is(err, domain.ErrNotFound) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("delete hostname-bound session: %w", err)
	}
	provider, ok := s.providerByID[providerID]
	if !ok {
		return "", nil
	}
	return provider.EndSessionURL(postLogoutURL), nil
}

func (s *Service) EnsureUser(ctx context.Context, actor domain.ProvisioningActor, account domain.AccountProvisioning, condition *domain.WriteCondition) (domain.User, error) {
	if err := actor.Validate(); err != nil {
		return domain.User{}, err
	}
	email := domain.NormalizeEmail(account.Email)
	displayName := strings.TrimSpace(account.DisplayName)
	if _, err := parseUUID(account.TenantID); err != nil {
		return domain.User{}, ErrInvalidAccount
	}
	if _, err := parseUUID(account.UserID); err != nil {
		return domain.User{}, ErrInvalidAccount
	}
	if email == "" || !strings.Contains(email, "@") || len(email) > 320 || !utf8.ValidString(email) || hasControl(email) || len(displayName) > 200 || !utf8.ValidString(displayName) || hasControl(displayName) || (account.Status != domain.AccountActive && account.Status != domain.AccountSuspended) {
		return domain.User{}, ErrInvalidAccount
	}
	locale, ok := domain.NormalizeLocale(account.Locale)
	if !ok {
		return domain.User{}, ErrInvalidAccount
	}
	account.Email, account.DisplayName, account.Locale = email, displayName, locale
	if account.Identity != nil {
		i := account.Identity
		u, err := url.Parse(i.Issuer)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.ContainsAny(i.Issuer, "# ") || len(i.Issuer) > 2048 || strings.TrimSpace(i.Issuer) != i.Issuer || hasControl(i.Issuer) || !utf8.ValidString(i.Issuer) || len(i.Subject) == 0 || len(i.Subject) > 255 || strings.TrimSpace(i.Subject) == "" || hasControl(i.Subject) || !utf8.ValidString(i.Subject) {
			return domain.User{}, ErrInvalidAccount
		}
	}
	user, err := s.users.EnsureUser(ctx, actor, account, condition)
	if err != nil {
		return domain.User{}, fmt.Errorf("ensure user: %w", err)
	}
	return user, nil
}

// SetAccountLocale stores the language a signed-in person chose for their
// own account. It is the one member field the application writes whoever
// owns the member family; choosing the stored value again changes nothing.
func (s *Service) SetAccountLocale(ctx context.Context, change domain.LocaleChange) error {
	if _, err := parseUUID(change.TenantID); err != nil {
		return ErrInvalidAccount
	}
	if _, err := parseUUID(change.UserID); err != nil {
		return ErrInvalidAccount
	}
	if len(change.RequestID) != 32 || strings.ToLower(change.RequestID) != change.RequestID {
		return ErrInvalidAccount
	}
	if _, err := hex.DecodeString(change.RequestID); err != nil {
		return ErrInvalidAccount
	}
	locale, ok := domain.NormalizeLocale(change.Locale)
	if !ok {
		return ErrInvalidAccount
	}
	change.Locale = locale
	if err := s.users.SetLocale(ctx, change); err != nil {
		return fmt.Errorf("set account locale: %w", err)
	}
	return nil
}

func hasControl(value string) bool {
	for _, r := range value {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

func platformRoleForClaims(claims domain.Claims) string {
	for _, permission := range claims.PlatformPermissions {
		if permission == "admin:platform" {
			return permission
		}
	}
	return ""
}

func newToken() (string, []byte, error) {
	b := make([]byte, tokenBytes)
	if _, err := rand.Read(b); err != nil {
		return "", nil, err
	}
	raw := base64.RawURLEncoding.EncodeToString(b)
	hash := sha256.Sum256(b)
	return raw, hash[:], nil
}

func newFlowToken(tenantID string) (string, []byte, error) {
	id, err := parseOptionalUUID(tenantID)
	if err != nil {
		return "", nil, err
	}
	b := make([]byte, flowTokenBytes)
	copy(b, id)
	if _, err := rand.Read(b[16:]); err != nil {
		return "", nil, err
	}
	raw := base64.RawURLEncoding.EncodeToString(b)
	hash := sha256.Sum256(b)
	return raw, hash[:], nil
}

func flowToken(raw string) (string, []byte, error) {
	b, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil || len(b) != flowTokenBytes {
		return "", nil, errors.New("malformed flow token")
	}
	hash := sha256.Sum256(b)
	tenantID := formatUUID(b[:16])
	if tenantID == "00000000-0000-0000-0000-000000000000" {
		tenantID = ""
	}
	return tenantID, hash[:], nil
}

func parseOptionalUUID(value string) ([]byte, error) {
	if value == "" {
		return make([]byte, 16), nil
	}
	return parseUUID(value)
}

func tokenHash(raw string, size int) ([]byte, error) {
	b, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil || len(b) != size {
		return nil, errors.New("malformed token")
	}
	hash := sha256.Sum256(b)
	return hash[:], nil
}

func parseUUID(value string) ([]byte, error) {
	if len(value) != 36 || value[8] != '-' || value[13] != '-' || value[18] != '-' || value[23] != '-' || strings.ToLower(value) != value {
		return nil, errors.New("identifier must be a canonical UUID")
	}
	compact := strings.ReplaceAll(value, "-", "")
	b, err := hex.DecodeString(compact)
	if err != nil || len(b) != 16 {
		return nil, errors.New("identifier must be a canonical UUID")
	}
	return b, nil
}

func formatUUID(b []byte) string {
	hexValue := hex.EncodeToString(b)
	return hexValue[0:8] + "-" + hexValue[8:12] + "-" + hexValue[12:16] + "-" + hexValue[16:20] + "-" + hexValue[20:32]
}
