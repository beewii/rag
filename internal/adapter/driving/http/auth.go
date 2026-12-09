package httpadapter

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"time"

	authdomain "github.com/beewii/rag/internal/core/auth/domain"
	authservice "github.com/beewii/rag/internal/core/auth/service"
	tenantdomain "github.com/beewii/rag/internal/core/tenancy/domain"
	"github.com/beewii/rag/pkg/pluginsdk"
)

const (
	developmentSessionCookieName     = "session"
	productionSessionCookieName      = "__Host-session"
	developmentAuthRequestCookieName = "auth_request"
	productionAuthRequestCookieName  = "__Host-auth_request"
	developmentAuthHandoffCookieName = "auth_handoff"
	productionAuthHandoffCookieName  = "__Host-auth_handoff"
	callbackParamMaxLength           = 512
)

func sessionCookieName(development bool) string {
	if development {
		return developmentSessionCookieName
	}
	return productionSessionCookieName
}
func authRequestCookieName(development bool) string {
	if development {
		return developmentAuthRequestCookieName
	}
	return productionAuthRequestCookieName
}
func authHandoffCookieName(development bool) string {
	if development {
		return developmentAuthHandoffCookieName
	}
	return productionAuthHandoffCookieName
}

const (
	identityKey           contextKey = "identity"
	tenantKey             contextKey = "tenant"
	organizationAccessKey contextKey = "organization-access"
)

type authenticator interface {
	BackChannelLogout(context.Context, string, string) error
	Providers() []authdomain.Provider
	StartTenantSignIn(context.Context, string, string, string) (string, string, error)
	ContinueSignIn(context.Context, string) (authdomain.ProviderRedirect, error)
	CompleteProviderSignIn(context.Context, authdomain.ProviderCallback) (authdomain.SessionHandoff, error)
	CancelProviderSignIn(context.Context, authdomain.ProviderCallback) (string, error)
	CompleteSessionHandoff(context.Context, authdomain.SessionHandoffRequest) (string, error)
	ResolveHostSession(context.Context, string, string, string) (authdomain.Identity, error)
	ListPrincipalTenants(context.Context, string) ([]authdomain.TenantAccess, error)
	SelectTenant(context.Context, string, string, string) (authdomain.Identity, error)
	SignOutHost(context.Context, string, string, string) (string, error)
	SetAccountLocale(context.Context, authdomain.LocaleChange) error
}

type tenancyResolver interface {
	ResolveActiveTenantByHostname(context.Context, string) (tenantdomain.Tenant, error)
	ListAccessibleOrganizations(context.Context, string, string) ([]tenantdomain.Organization, error)
	ResolveAccessibleOrganization(context.Context, string, string, string) (tenantdomain.OrganizationAccess, error)

	ListTenantOrganizations(context.Context, tenantdomain.Actor) ([]tenantdomain.Organization, error)
	ListTenantAccounts(context.Context, tenantdomain.Actor) ([]tenantdomain.Account, error)
	ListAuditEvents(context.Context, tenantdomain.Actor, int) ([]tenantdomain.Event, error)
	ListTenantOrganizationMembers(context.Context, tenantdomain.Actor, string) (tenantdomain.Organization, []tenantdomain.OrganizationMember, error)
	CreateOrganization(context.Context, tenantdomain.Actor, string, string) (tenantdomain.Organization, error)
	SetOrganizationStatus(context.Context, tenantdomain.Actor, string, tenantdomain.Status) (tenantdomain.Organization, error)
	SetTenantOrganizationMembership(context.Context, tenantdomain.Actor, string, string, tenantdomain.OrganizationRole, tenantdomain.Status) (tenantdomain.OrganizationMembership, error)
	SetAccountStatus(context.Context, tenantdomain.Actor, string, tenantdomain.Status) (tenantdomain.Account, error)
	SetAccountTenantRole(context.Context, tenantdomain.Actor, string, tenantdomain.TenantRole) (tenantdomain.Account, error)

	ListOrganizationMembers(context.Context, tenantdomain.Actor, tenantdomain.OrganizationAccess) ([]tenantdomain.OrganizationMember, error)
	SetOrganizationMembership(context.Context, tenantdomain.Actor, tenantdomain.OrganizationAccess, string, tenantdomain.OrganizationRole, tenantdomain.Status) (tenantdomain.OrganizationMembership, error)
}

type tenantAccountCreator interface {
	CreateAccount(context.Context, tenantdomain.Actor, string, tenantdomain.TenantRole) (tenantdomain.Account, error)
}

type signInState struct {
	Providers []authdomain.Provider
	ErrorKey  string
}

func tenantFromRequest(r *http.Request) tenantdomain.Tenant {
	tenant, _ := r.Context().Value(tenantKey).(tenantdomain.Tenant)
	if tenant.ID == "" {
		identity, _ := r.Context().Value(identityKey).(authdomain.Identity)
		tenant.ID = identity.TenantID
	}
	return tenant
}

func (h *handler) requireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if cookie, err := r.Cookie(h.sessionCookieName); err == nil {
			identity, err := h.resolveRequestSession(r, cookie.Value)
			switch {
			case err == nil:
				r = h.withAccountLanguage(w, r, identity)
				next(w, r.WithContext(context.WithValue(r.Context(), identityKey, identity)))
				return
			case errors.Is(err, authservice.ErrSessionNotFound):
			default:
				h.logger.ErrorContext(r.Context(), "resolve session", "error", err)
				http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
				return
			}
		}
		http.Redirect(w, r, "/sign-in", http.StatusSeeOther)
	}
}

func identityFromRequest(r *http.Request) authdomain.Identity {
	identity, _ := r.Context().Value(identityKey).(authdomain.Identity)
	return identity
}

func (h *handler) signedInIdentity(r *http.Request) *authdomain.Identity {
	cookie, err := r.Cookie(h.sessionCookieName)
	if err != nil {
		return nil
	}
	identity, err := h.resolveRequestSession(r, cookie.Value)
	if err != nil {
		return nil
	}
	return &identity
}

func (h *handler) resolveRequestSession(r *http.Request, token string) (authdomain.Identity, error) {
	return h.auth.ResolveHostSession(r.Context(), tenantHostname(r), tenantFromRequest(r).ID, token)
}

func (h *handler) signInForm(w http.ResponseWriter, r *http.Request) {
	if h.signedInIdentity(r) != nil {
		http.Redirect(w, r, h.landingPath(r), http.StatusSeeOther)
		return
	}
	h.renderSignIn(w, r, http.StatusOK, "")
}

func (h *handler) signIn(w http.ResponseWriter, r *http.Request) {
	tenant := tenantFromRequest(r)
	start, binding, err := h.auth.StartTenantSignIn(r.Context(), tenant.ID, tenantHostname(r), r.PathValue("provider"))
	if errors.Is(err, authservice.ErrUnknownProvider) {
		h.notFound(w, r)
		return
	}
	if err != nil {
		h.logger.ErrorContext(r.Context(), "start sign-in", "error", err)
		h.renderSignIn(w, r, http.StatusOK, "sign_in.unavailable")
		return
	}
	h.setCookie(w, h.authHandoffCookieName, binding, h.authRequestTTL)
	http.Redirect(w, r, h.sharedURL("/oidc/continue", url.Values{"start": {start}}), http.StatusSeeOther)
}

func tenantHostname(r *http.Request) string {
	hostname, _ := normalizeRequestHostname(r.Host)
	return hostname
}

func (h *handler) continueSignIn(w http.ResponseWriter, r *http.Request) {
	start := r.URL.Query().Get("start")
	if start == "" || len(start) > callbackParamMaxLength {
		http.Error(w, t(r.Context(), "auth.error.continue_invalid"), http.StatusBadRequest)
		return
	}
	redirect, err := h.auth.ContinueSignIn(r.Context(), start)
	if errors.Is(err, authservice.ErrInvalidState) {
		http.Error(w, t(r.Context(), "auth.error.continue_expired"), http.StatusBadRequest)
		return
	}
	if err != nil {
		h.logger.ErrorContext(r.Context(), "continue sign-in", "error", err)
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	h.setCookie(w, h.authRequestCookieName, redirect.BrowserBinding, h.authRequestTTL)
	w.Header().Set("Location", redirect.URL)
	w.WriteHeader(http.StatusSeeOther)
}

func (h *handler) providerCallback(providerID string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		h.providerCallbackFor(w, r, providerID)
	}
}

func (h *handler) providerCallbackFor(w http.ResponseWriter, r *http.Request, providerID string) {
	state := r.URL.Query().Get("state")
	if state == "" || len(state) > callbackParamMaxLength {
		h.render(w, r, http.StatusBadRequest, authFailurePage("auth.error.invalid", ""))
		return
	}
	binding := ""
	if cookie, err := r.Cookie(h.authRequestCookieName); err == nil {
		binding = cookie.Value
	}
	h.clearCookie(w, h.authRequestCookieName)
	if r.URL.Query().Get("error") != "" {
		hostname, err := h.auth.CancelProviderSignIn(r.Context(), authdomain.ProviderCallback{ProviderID: providerID, State: state, BrowserBinding: binding})
		if err != nil {
			if errors.Is(err, authservice.ErrUnknownProvider) {
				h.notFound(w, r)
				return
			}
			h.render(w, r, http.StatusBadRequest, authFailurePage("auth.error.expired", ""))
			return
		}
		h.render(w, r, http.StatusOK, authFailurePage("auth.error.refused", h.trustedTenantURL(hostname, "/sign-in")))
		return
	}
	code := r.URL.Query().Get("code")
	if code == "" || len(code) > callbackParamMaxLength {
		h.render(w, r, http.StatusBadRequest, authFailurePage("auth.error.invalid", ""))
		return
	}
	handoff, err := h.auth.CompleteProviderSignIn(r.Context(), authdomain.ProviderCallback{ProviderID: providerID, State: state, BrowserBinding: binding, Code: code})
	if err != nil {
		if errors.Is(err, authservice.ErrUnknownProvider) {
			h.notFound(w, r)
			return
		}
		h.renderProviderError(w, r, err)
		return
	}
	destination, _ := url.Parse(h.trustedTenantURL(handoff.Hostname, "/auth/complete"))
	query := destination.Query()
	query.Set("code", handoff.Code)
	if handoff.TenantID != "" {
		query.Set("tenant", handoff.TenantID)
	}
	destination.RawQuery = query.Encode()
	http.Redirect(w, r, destination.String(), http.StatusSeeOther)
}

func (h *handler) renderProviderError(w http.ResponseWriter, r *http.Request, err error) {
	status, message := http.StatusOK, "auth.error.failed"
	if errors.Is(err, authservice.ErrInvalidState) {
		status, message = http.StatusBadRequest, "auth.error.expired"
	}
	if errors.Is(err, authservice.ErrAccountDisabled) {
		status, message = http.StatusForbidden, "auth.error.suspended"
	}
	if !errors.Is(err, authservice.ErrInvalidState) && !errors.Is(err, authservice.ErrAccountDisabled) && !errors.Is(err, authservice.ErrProvider) && !errors.Is(err, authservice.ErrEmailNotVerified) && !errors.Is(err, authservice.ErrAccountNotProvisioned) && !errors.Is(err, authservice.ErrUnusableClaims) {
		h.logger.ErrorContext(r.Context(), "complete provider sign-in", "error", err)
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	h.render(w, r, status, authFailurePage(message, ""))
}

func (h *handler) sessionHandoff(w http.ResponseWriter, r *http.Request) {
	code := r.URL.Query().Get("code")
	binding := ""
	if cookie, err := r.Cookie(h.authHandoffCookieName); err == nil {
		binding = cookie.Value
	}
	h.clearCookie(w, h.authHandoffCookieName)
	previous := ""
	if cookie, err := r.Cookie(h.sessionCookieName); err == nil {
		previous = cookie.Value
	}
	tenant := tenantFromRequest(r)
	tenantID := tenant.ID
	if tenantID == "" {
		tenantID = r.URL.Query().Get("tenant")
	}
	token, err := h.auth.CompleteSessionHandoff(r.Context(), authdomain.SessionHandoffRequest{
		TenantID:        tenantID,
		Hostname:        tenantHostname(r),
		Code:            code,
		TenantBinding:   binding,
		PreviousSession: previous,
	})
	if err != nil {
		h.renderPageOrFragment(w, r, http.StatusBadRequest, authFailurePage("auth.error.invalid_or_expired", "/sign-in"), authFailureMain("auth.error.invalid_or_expired", "/sign-in"))
		return
	}
	h.setCookie(w, h.sessionCookieName, token, h.sessionTTL)
	http.Redirect(w, r, h.landingPath(r), http.StatusSeeOther)
}

func (h *handler) signOut(w http.ResponseWriter, r *http.Request) {
	destination := "/sign-in"
	if cookie, err := r.Cookie(h.sessionCookieName); err == nil {
		providerURL, err := h.auth.SignOutHost(r.Context(), tenantHostname(r), cookie.Value, h.trustedTenantURL(tenantHostname(r), "/sign-in"))
		if err != nil {
			h.logger.ErrorContext(r.Context(), "sign-out", "error", err)
			http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
			return
		}
		if providerURL != "" {
			destination = providerURL
		}
	}
	h.clearCookie(w, h.sessionCookieName)
	http.Redirect(w, r, destination, http.StatusSeeOther)
}

func (h *handler) tenants(w http.ResponseWriter, r *http.Request) {
	identity := identityFromRequest(r)
	auth := h.auth
	accesses, err := auth.ListPrincipalTenants(r.Context(), identity.PrincipalID)
	if err != nil {
		h.logger.ErrorContext(r.Context(), "list principal tenants", "error", err)
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	state := tenantsState{Tenants: accesses, PlatformAdmin: identity.PlatformRole == "admin:platform" && h.standalone}
	state.PluginNavigation = h.pluginNavigation(r, pluginsdk.ScopePlatform, pluginsdk.RouteAccessPrincipal, h.platformPluginRoles(r), principalPluginBase)
	h.renderPageOrFragment(w, r, http.StatusOK, tenantsPage(state), tenantsMain(state))
}

func (h *handler) selectTenant(w http.ResponseWriter, r *http.Request) {
	auth := h.auth
	cookie, err := r.Cookie(h.sessionCookieName)
	if err != nil {
		http.Redirect(w, r, "/sign-in", http.StatusSeeOther)
		return
	}
	if _, err := auth.SelectTenant(r.Context(), tenantHostname(r), cookie.Value, r.PathValue("tenantID")); err != nil {
		if errors.Is(err, authservice.ErrAccountNotProvisioned) {
			h.renderPageOrFragment(w, r, http.StatusForbidden, invalidTenantPage(), invalidTenantMain())
			return
		}
		h.logger.ErrorContext(r.Context(), "select active tenant", "error", err)
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, h.landingPath(r), http.StatusSeeOther)
}

func (h *handler) renderSignIn(w http.ResponseWriter, r *http.Request, status int, errorKey string) {
	state := signInState{Providers: h.auth.Providers(), ErrorKey: errorKey}
	h.renderPageOrFragment(w, r, status, signInPage(state), signInMain(state))
}

func (h *handler) setCookie(w http.ResponseWriter, name, value string, ttl time.Duration) {
	http.SetCookie(w, &http.Cookie{Name: name, Value: value, Path: "/", HttpOnly: true, Secure: h.secureCookies, SameSite: http.SameSiteLaxMode, MaxAge: int(ttl.Seconds())})
}
func (h *handler) clearCookie(w http.ResponseWriter, name string) {
	http.SetCookie(w, &http.Cookie{Name: name, Path: "/", HttpOnly: true, Secure: h.secureCookies, SameSite: http.SameSiteLaxMode, MaxAge: -1})
}
