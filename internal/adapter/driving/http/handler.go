package httpadapter

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/a-h/templ"
	"golang.org/x/text/language"

	"github.com/beewii/rag/assets"
	tenantdomain "github.com/beewii/rag/internal/core/tenancy/domain"
	"github.com/beewii/rag/internal/i18n"
)

const maxRequestBody = 1 << 20

type readinessChecker interface{ Ping(context.Context) error }

type Options struct {
	Ownership map[string]string
	Logger    *slog.Logger
	Readiness readinessChecker
	Auth      authenticator
	Tenancy   tenancyResolver
	Teams     teamManager
	// Plugins serves the plugin mounts, /plugins/{plugin}/,
	// /o/{organizationSlug}/plugins/{plugin}/, /me/plugins/{plugin}/ and,
	// with PlatformPlugins, /platform/plugins/{plugin}/, when set.
	Plugins PluginHost
	// PluginActivation offers tenant plugins and turns them on per tenant.
	// Without it, no tenant plugin serves a tenant.
	PluginActivation PluginActivation
	// PluginSlots renders the slots tenant plugins declare on the
	// organization home and the tenant console overview, each page's slots
	// under PluginSlotTimeout (500 milliseconds when zero); nil renders none.
	PluginSlots       PluginSlots
	PluginSlotTimeout time.Duration
	// PluginEvents reports the event delivery of each plugin on
	// /platform/plugins; nil shows none.
	PluginEvents PluginEventStatuses
	Platform     platformManager
	// Sources serves the Sources screens; nil leaves them unregistered.
	Sources sourceManager
	// Sync serves the Source catalog and Sync runs screens, beside the
	// Sources screens; nil leaves them unregistered.
	Sync syncConsole
	// Indexing serves the Indexing screen, beside the Sources screens; nil
	// leaves it unregistered.
	Indexing indexingConsole
	// Collections serves the Collections screens; nil leaves them
	// unregistered.
	Collections collectionManager
	// Search serves the Search screen, open to every member; nil leaves it
	// unregistered.
	Search searchManager
	// API serves the retrieval API under /api/ on tenant hosts, a separate
	// driving adapter; nil leaves /api/ to the web routes, which serve none.
	API retrievalAPI

	BaseURL                string
	FormActionOrigins      []string
	SessionTTL             time.Duration
	AuthRequestTTL         time.Duration
	AuthHandoffTTL         time.Duration
	AuthRateLimitPerClient int
	AuthRateLimitGlobal    int
	// TrustedProxies lists the peers whose X-Forwarded-For entries identify
	// the client for authentication rate limits. Empty means direct exposure.
	TrustedProxies []netip.Prefix
	TenantCacheTTL time.Duration
	// TenantConsoleWrites supplies the fallback for resources absent from Ownership.
	// The production composition root always supplies every built-in owner.
	TenantConsoleWrites bool
	Standalone          bool
	// PlatformPlugins mounts the platform plugin console, /platform/plugins,
	// for a standalone deployment only: in managed mode the control plane
	// runs the platform, even when some administration resources are local.
	PlatformPlugins bool
	Development     bool
	// Locales defaults to the embedded catalogs. DefaultLocale is the
	// canonical tag used when the request selects no supported language;
	// empty means the source language.
	Locales       *i18n.Bundle
	DefaultLocale string
	// ConsoleURL and ChatURL, when set, add Console and Chat to the
	// application switcher of the shell, opened in a new tab.
	ConsoleURL string
	ChatURL    string
	// SourceCodeURL is the AGPLv3 section 13 source offer linked from every
	// page; empty renders no link.
	SourceCodeURL string
}

type handler struct {
	ownership              map[string]string
	logger                 *slog.Logger
	readiness              readinessChecker
	auth                   authenticator
	tenancy                tenancyResolver
	teamConsole            teamManager
	plugins                PluginHost
	activation             PluginActivation
	slots                  PluginSlots
	slotTimeout            time.Duration
	pluginEvents           PluginEventStatuses
	pluginTransport        http.RoundTripper
	sourceConsole          sourceManager
	syncConsole            syncConsole
	indexConsole           indexingConsole
	collectionConsole      collectionManager
	searchConsole          searchManager
	api                    retrievalAPI
	platform               platformManager
	authOrigin             *url.URL
	baseHostname           string
	sessionTTL             time.Duration
	authRequestTTL         time.Duration
	authHandoffTTL         time.Duration
	secureCookies          bool
	consoleWrites          bool
	standalone             bool
	platformPluginsConsole bool
	// formActionOrigins extend form-action in the shared policy; a framed
	// page of a plugin with redirect origins adds its own.
	formActionOrigins []string
	// basePluginRoot is set when a platform plugin owns the base root, so the
	// signed-in landing moves to /home there.
	basePluginRoot         bool
	development            bool
	sessionCookieName      string
	authRequestCookieName  string
	authHandoffCookieName  string
	localeCookieName       string
	themeCookieName        string
	organizationCookieName string
	consoleURL             string
	chatURL                string
	sourceCodeURL          string
	locales                *i18n.Bundle
	defaultLocale          language.Tag
	globalMux              *http.ServeMux
	baseMux                *routeMux
	tenantMux              *routeMux
}

func NewHandler(options Options) http.Handler {
	logger := options.Logger
	if logger == nil {
		logger = slog.Default()
	}
	logger = slog.New(requestIDHandler{Handler: logger.Handler()})
	authOrigin, err := url.Parse(options.BaseURL)
	if err != nil {
		panic(fmt.Sprintf("parse configured base URL: %v", err))
	}
	baseHostname, err := normalizeRequestHostname(authOrigin.Host)
	if err != nil {
		panic(fmt.Sprintf("normalize configured base URL hostname: %v", err))
	}
	locales := options.Locales
	if locales == nil {
		if locales, err = i18n.Load(); err != nil {
			panic(fmt.Sprintf("load embedded locales: %v", err))
		}
	}
	defaultLocale := i18n.Source
	if options.DefaultLocale != "" {
		var ok bool
		if defaultLocale, ok = locales.Lookup(options.DefaultLocale); !ok {
			panic(fmt.Sprintf("default locale %q is not supported", options.DefaultLocale))
		}
	}
	tenancy := options.Tenancy
	if tenancy != nil && options.TenantCacheTTL > 0 {
		tenancy = newCachedTenancyResolver(tenancy, options.TenantCacheTTL)
	}
	h := &handler{
		ownership: maps.Clone(options.Ownership), logger: logger, readiness: options.Readiness, auth: options.Auth, tenancy: tenancy, teamConsole: options.Teams, sourceConsole: options.Sources, syncConsole: options.Sync, indexConsole: options.Indexing, collectionConsole: options.Collections, searchConsole: options.Search, api: options.API, platform: options.Platform, plugins: options.Plugins, activation: options.PluginActivation, slots: options.PluginSlots, slotTimeout: cmp.Or(options.PluginSlotTimeout, defaultSlotTimeout), pluginEvents: options.PluginEvents, pluginTransport: newPluginTransport(),
		authOrigin: authOrigin, baseHostname: baseHostname,
		sessionTTL: options.SessionTTL, authRequestTTL: options.AuthRequestTTL, authHandoffTTL: options.AuthHandoffTTL,
		secureCookies:          !options.Development,
		consoleWrites:          options.TenantConsoleWrites,
		standalone:             options.Standalone,
		platformPluginsConsole: options.Standalone && options.PlatformPlugins,
		development:            options.Development,
		sessionCookieName:      sessionCookieName(options.Development),
		authRequestCookieName:  authRequestCookieName(options.Development),
		authHandoffCookieName:  authHandoffCookieName(options.Development),
		localeCookieName:       localeCookieName(options.Development),
		themeCookieName:        themeCookieName(options.Development),
		organizationCookieName: organizationCookieName(options.Development),
		consoleURL:             options.ConsoleURL,
		chatURL:                options.ChatURL,
		sourceCodeURL:          options.SourceCodeURL,
		locales:                locales,
		defaultLocale:          defaultLocale,
	}
	h.formActionOrigins = append([]string{authOrigin.Scheme + "://" + authOrigin.Host}, options.FormActionOrigins...)
	perClientLimit, globalLimit := options.AuthRateLimitPerClient, options.AuthRateLimitGlobal
	if perClientLimit <= 0 {
		perClientLimit = 30
	}
	if globalLimit < perClientLimit {
		globalLimit = 6000
	}
	authLimiter := newAuthRateLimiter(perClientLimit, globalLimit, options.TrustedProxies)

	h.globalMux = http.NewServeMux()
	h.globalMux.HandleFunc("GET /health/live", h.live)
	h.globalMux.HandleFunc("GET /health/ready", h.ready)
	h.globalMux.Handle("GET /assets/", assetHandler(options.Development))

	h.baseMux = newRouteMux()
	h.registerApplicationRoutes(h.baseMux, authLimiter)
	h.baseMux.HandleFunc("GET /tenants", h.requireAuth(h.tenants))
	h.baseMux.HandleFunc("POST /tenants/{tenantID}/select", h.requireAuth(h.selectTenant))
	if options.Standalone && options.Platform != nil {
		h.baseMux.HandleFunc("GET /platform", h.requirePlatform(h.platformOverview))
		h.baseMux.HandleFunc("POST /platform/tenants", h.requirePlatform(h.requireLocalBootstrap(h.platformCreateTenant)))
		h.baseMux.HandleFunc("POST /platform/tenants/{tenantID}/status", h.requirePlatform(h.requireConsoleWrites("tenant", h.platformSetTenantStatus)))
		h.baseMux.HandleFunc("POST /platform/tenants/{tenantID}/domains/{hostname}/status", h.requirePlatform(h.requireConsoleWrites("tenant_domain", h.platformSetDomainStatus)))
	}
	if h.platformPluginsConsole {
		// Registered without plugins too, so the console link never leads to a
		// 404; only a platform plugin opens under it.
		h.baseMux.HandleFunc("GET /platform/plugins", h.requirePlatform(h.platformPlugins))
		h.baseMux.HandleFunc("POST /platform/plugins", h.requirePlatform(h.offerPlugin))
		if h.plugins != nil {
			h.baseMux.HandleFunc("/platform/plugins/{plugin}/{path...}", h.requirePlatform(h.platformPluginProxy))
		}
	}
	// Principal pages of platform plugins, for any signed-in principal of
	// the base host, in either deployment mode.
	if h.plugins != nil {
		h.baseMux.HandleFunc("/me/plugins/{plugin}/{path...}", h.requireAuth(h.principalPluginProxy))
	}
	continueSignIn := authLimiter.middleware(h.continueSignIn)
	h.baseMux.HandleFunc("GET /oidc/continue", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		continueSignIn(w, r)
	})
	h.baseMux.HandleFunc("/oidc/continue", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Allow", http.MethodGet)
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
	})
	h.baseMux.HandleFunc("GET /oidc/callback", h.providerCallback("oidc"))
	h.baseMux.HandleFunc("POST /oidc/backchannel-logout", authLimiter.middleware(h.backChannelLogout("oidc")))
	if options.Development {
		h.baseMux.HandleFunc("POST /oidc/google/backchannel-logout", authLimiter.middleware(h.backChannelLogout("google")))
		h.baseMux.HandleFunc("GET /oidc/google/callback", h.providerCallback("google"))
		h.baseMux.HandleFunc("GET /oauth/github/callback", h.providerCallback("github"))
	}
	h.tenantMux = newRouteMux()
	h.registerApplicationRoutes(h.tenantMux, authLimiter)
	h.tenantMux.HandleFunc("GET /{$}", h.requireAuth(h.home))
	// Public plugin routes come after every host route, which they never
	// shadow; a plugin that owns the base root replaces the home page there.
	// Public plugin pages get limiters of their own, so browsing them never
	// spends the sign-in budget.
	h.basePluginRoot = h.registerPublicPluginRoutes(newAuthRateLimiter(perClientLimit, globalLimit, options.TrustedProxies))
	if h.basePluginRoot {
		h.baseMux.HandleFunc("GET /home", h.requireAuth(h.home))
	} else {
		h.baseMux.HandleFunc("GET /{$}", h.requireAuth(h.home))
	}
	h.baseMux.HandleFunc("/", h.notFound)
	h.tenantMux.HandleFunc("/", h.notFound)

	var result http.Handler = http.HandlerFunc(h.dispatch)
	result = http.NewCrossOriginProtection().Handler(result)
	result = apiNoStore(result)
	result = maxBody(result, maxRequestBody)
	result = requestLogging(logger, result)
	result = localize(locales, defaultLocale, h.localeCookieName, result)
	result = withTheme(h.themeCookieName, result)
	result = recoverPanic(logger, result)
	result = requestID(result)
	result = securityHeaders(h.formActionOrigins, result)
	return result
}

func (h *handler) registerApplicationRoutes(mux *routeMux, authLimiter *authRateLimiter) {
	mux.HandleFunc("GET /sign-in", h.signInForm)
	mux.HandleFunc("POST /sign-in/{provider}", authLimiter.middleware(h.signIn))
	mux.HandleFunc("GET /auth/complete", h.sessionHandoff)
	mux.HandleFunc("POST /locale", h.setLocale)
	mux.HandleFunc("POST /theme", h.setTheme)
	mux.HandleFunc("POST /sign-out", h.requireAuth(h.signOut))
	mux.HandleFunc("GET /organizations", h.requireAuth(h.organizations))
	mux.HandleFunc("GET /o/{organizationSlug}/{$}", h.requireAuth(h.organization))
	mux.HandleFunc("GET /o/{organizationSlug}/members", h.requireOrganizationPermission(tenantdomain.PermissionManageOrganizationMembers, h.organizationMembers))
	mux.HandleFunc("POST /o/{organizationSlug}/members", h.requireConsoleWrites("organization_membership", h.requireOrganizationPermission(tenantdomain.PermissionManageOrganizationMembers, h.setOrganizationMembership)))
	if h.teamConsole != nil {
		h.registerTeamRoutes(mux)
	}
	if h.sourceConsole != nil {
		h.registerSourceRoutes(mux)
		if h.syncConsole != nil {
			h.registerSyncRoutes(mux)
		}
		if h.indexConsole != nil {
			h.registerIndexingRoutes(mux)
		}
	}
	if h.collectionConsole != nil {
		h.registerCollectionRoutes(mux)
	}
	if h.searchConsole != nil {
		h.registerSearchRoutes(mux)
	}

	// The tenant console. Reads stay available in every console mode because
	// they are the tenant role's reason to exist; only the writes follow
	// RAG_DEPLOYMENT_MODE.
	mux.HandleFunc("GET /admin", h.requirePermission(tenantdomain.PermissionManageOrganizations, h.adminOverview))
	mux.HandleFunc("GET /admin/organizations/{organizationSlug}/members", h.requirePermission(tenantdomain.PermissionManageOrganizations, h.adminOrganizationMembers))
	mux.HandleFunc("GET /admin/accounts", h.requirePermission(tenantdomain.PermissionManageAccounts, h.adminAccounts))
	mux.HandleFunc("POST /admin/accounts", h.requireConsoleWrites("member", h.requirePermission(tenantdomain.PermissionManageAccounts, h.adminCreateAccount)))
	mux.HandleFunc("GET /admin/audit", h.requirePermission(tenantdomain.PermissionViewAuditLog, h.adminAudit))
	mux.HandleFunc("POST /admin/organizations", h.requireConsoleWrites("organization", h.requirePermission(tenantdomain.PermissionManageOrganizations, h.adminCreateOrganization)))
	mux.HandleFunc("POST /admin/organizations/{organizationSlug}/status", h.requireConsoleWrites("organization", h.requirePermission(tenantdomain.PermissionManageOrganizations, h.adminSetOrganizationStatus)))
	mux.HandleFunc("POST /admin/organizations/{organizationSlug}/members", h.requireConsoleWrites("organization_membership", h.requirePermission(tenantdomain.PermissionManageOrganizations, h.adminSetOrganizationMembership)))
	mux.HandleFunc("POST /admin/accounts/{userID}/status", h.requireConsoleWrites("member", h.requirePermission(tenantdomain.PermissionManageAccounts, h.adminSetAccountStatus)))
	mux.HandleFunc("POST /admin/accounts/{userID}/role", h.requireConsoleWrites("member", h.requirePermission(tenantdomain.PermissionManageAccounts, h.adminSetAccountRole)))
	// Registered without plugins too, so the console link never leads to a 404.
	mux.HandleFunc("GET /admin/plugins", h.requirePermission(tenantdomain.PermissionManagePlugins, h.adminPlugins))
	mux.HandleFunc("POST /admin/plugins", h.requirePermission(tenantdomain.PermissionManagePlugins, h.changePluginActivation))
	if h.plugins != nil {
		mux.HandleFunc("/plugins/{plugin}/{path...}", h.requirePermission(tenantdomain.PermissionManagePlugins, h.pluginProxy))
		mux.HandleFunc("/o/{organizationSlug}/plugins/{plugin}/{path...}", h.requireOrganizationMember(h.organizationPluginProxy))
	}
}

func (h *handler) dispatch(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/assets/") || strings.HasPrefix(r.URL.Path, "/health/") {
		h.globalMux.ServeHTTP(w, r)
		return
	}
	if h.api != nil && isAPIPath(r.URL.Path) {
		h.serveAPI(w, r)
		return
	}
	hostname, err := normalizeRequestHostname(r.Host)
	if err != nil {
		h.notFound(w, r)
		return
	}
	if hostname == h.baseHostname {
		h.baseMux.ServeHTTP(w, r)
		return
	}
	if h.tenancy == nil {
		h.notFound(w, r)
		return
	}
	tenant, err := h.tenancy.ResolveActiveTenantByHostname(r.Context(), hostname)
	if err != nil {
		if errors.Is(err, tenantdomain.ErrNotFound) {
			h.notFound(w, r)
		} else {
			h.logger.ErrorContext(r.Context(), "resolve tenant hostname", "error", err)
			http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		}
		return
	}
	ctx := context.WithValue(r.Context(), tenantKey, tenant)
	h.tenantMux.ServeHTTP(w, r.WithContext(ctx))
}

// retrievalAPI is the retrieval API adapter, served with the tenant of the
// request host.
type retrievalAPI interface {
	// ServeTenant serves an /api/ request; an empty tenant answers not_found.
	ServeTenant(w http.ResponseWriter, r *http.Request, tenantID string)
	// Fail answers a request whose host could not be resolved.
	Fail(w http.ResponseWriter, r *http.Request)
}

func isAPIPath(path string) bool {
	return path == "/api" || strings.HasPrefix(path, "/api/")
}

// serveAPI routes an /api/ request to the retrieval API, on tenant hosts
// only: the base origin and a host that names no active tenant reach it
// with no tenant, which it answers not_found.
func (h *handler) serveAPI(w http.ResponseWriter, r *http.Request) {
	hostname, err := normalizeRequestHostname(r.Host)
	if err != nil || hostname == h.baseHostname || h.tenancy == nil {
		h.api.ServeTenant(w, r, "")
		return
	}
	tenant, err := h.tenancy.ResolveActiveTenantByHostname(r.Context(), hostname)
	if errors.Is(err, tenantdomain.ErrNotFound) {
		h.api.ServeTenant(w, r, "")
		return
	}
	if err != nil {
		h.logger.ErrorContext(r.Context(), "resolve tenant hostname", "error", err)
		h.api.Fail(w, r)
		return
	}
	h.api.ServeTenant(w, r, tenant.ID)
}

// apiNoStore marks every /api/ response as not to be stored, the refusals
// of the outer middleware included.
func apiNoStore(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isAPIPath(r.URL.Path) {
			w.Header().Set("Cache-Control", "no-store")
		}
		next.ServeHTTP(w, r)
	})
}

func normalizeRequestHostname(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", fmt.Errorf("empty hostname")
	}
	if host, _, err := net.SplitHostPort(raw); err == nil {
		raw = host
	} else if strings.Contains(raw, ":") {
		return "", fmt.Errorf("invalid host and port")
	}
	raw = strings.TrimSuffix(raw, ".")
	return tenantdomain.NormalizeHostname(raw)
}

func (h *handler) trustedTenantURL(hostname, path string) string {
	host := hostname
	if port := h.authOrigin.Port(); port != "" {
		host = net.JoinHostPort(hostname, port)
	}
	return (&url.URL{Scheme: h.authOrigin.Scheme, Host: host, Path: path}).String()
}

func (h *handler) sharedURL(path string, query url.Values) string {
	result := *h.authOrigin
	result.Path, result.RawQuery, result.Fragment = path, query.Encode(), ""
	return result.String()
}

func assetHandler(development bool) http.Handler {
	var fileSystem http.Handler
	if development {
		fileSystem = http.FileServer(http.Dir("assets"))
	} else {
		sub, err := fs.Sub(assets.Files, ".")
		if err != nil {
			panic(fmt.Sprintf("create embedded asset filesystem: %v", err))
		}
		fileSystem = http.FileServerFS(sub)
	}
	return http.StripPrefix("/assets/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if development {
			w.Header().Set("Cache-Control", "no-store")
		} else {
			w.Header().Set("Cache-Control", "public, max-age=3600")
		}
		fileSystem.ServeHTTP(w, r)
	}))
}

// landingPath is where a signed-in member lands: the root, or /home on the
// base host when a platform plugin owns its root, so sign-in and tenant
// selection still reach the workspace.
func (h *handler) landingPath(r *http.Request) string {
	if h.basePluginRoot {
		if hostname, err := normalizeRequestHostname(r.Host); err == nil && hostname == h.baseHostname {
			return "/home"
		}
	}
	return "/"
}

func (h *handler) notFound(w http.ResponseWriter, r *http.Request) {
	h.renderPageOrFragment(w, r, http.StatusNotFound, notFoundPage(), notFoundMain())
}
func (h *handler) live(w http.ResponseWriter, _ *http.Request) { writeHealth(w, http.StatusOK, "live") }
func (h *handler) ready(w http.ResponseWriter, r *http.Request) {
	if h.readiness == nil {
		writeHealth(w, http.StatusServiceUnavailable, "not ready")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if err := h.readiness.Ping(ctx); err != nil {
		h.logger.WarnContext(r.Context(), "readiness check failed", "error", err)
		writeHealth(w, http.StatusServiceUnavailable, "not ready")
		return
	}
	writeHealth(w, http.StatusOK, "ready")
}
func writeHealth(w http.ResponseWriter, status int, state string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w, `{"status":%q}`+"\n", state)
}
func (h *handler) render(w http.ResponseWriter, r *http.Request, status int, component templ.Component) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := component.Render(withSourceCodeURL(r.Context(), h.sourceCodeURL), w); err != nil {
		h.logger.ErrorContext(r.Context(), "render response", "error", err)
	}
}
func (h *handler) renderPageOrFragment(w http.ResponseWriter, r *http.Request, status int, page, fragment templ.Component) {
	if isHTMX(r) {
		h.render(w, r, status, fragment)
		return
	}
	h.render(w, r, status, page)
}
func isHTMX(r *http.Request) bool { return strings.EqualFold(r.Header.Get("HX-Request"), "true") }
