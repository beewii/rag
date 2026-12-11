package cli

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"time"

	"github.com/spf13/cobra"

	githubadapter "github.com/beewii/rag/internal/adapter/driven/github"
	"github.com/beewii/rag/internal/adapter/driven/oidc"
	"github.com/beewii/rag/internal/adapter/driven/persistence"
	"github.com/beewii/rag/internal/adapter/driven/pluginhost"
	httpadapter "github.com/beewii/rag/internal/adapter/driving/http"
	provisioningadapter "github.com/beewii/rag/internal/adapter/driving/provisioning"
	"github.com/beewii/rag/internal/config"
	"github.com/beewii/rag/internal/core/auth/port/driven"
	authservice "github.com/beewii/rag/internal/core/auth/service"
	collectionservice "github.com/beewii/rag/internal/core/collections/service"
	indexingdomain "github.com/beewii/rag/internal/core/indexing/domain"
	"github.com/beewii/rag/internal/core/indexing/reindex"
	platformservice "github.com/beewii/rag/internal/core/platform/service"
	pluginsvc "github.com/beewii/rag/internal/core/plugins/service"
	"github.com/beewii/rag/internal/core/sources/synchronization"
	tenantservice "github.com/beewii/rag/internal/core/tenancy/service"
	webhookcore "github.com/beewii/rag/internal/core/webhook"
	"github.com/beewii/rag/internal/i18n"
)

func newServeCommand(options Options) *cobra.Command {
	return &cobra.Command{Use: "serve", Short: "Start the HTTP server", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		cfg, err := options.LoadConfig()
		if err != nil {
			return err
		}
		return options.Serve(cmd.Context(), cfg, newLogger(cfg, options.Err))
	}}
}

func newLogger(cfg config.Config, output io.Writer) *slog.Logger {
	options := &slog.HandlerOptions{Level: cfg.LogLevel}
	if cfg.Environment == config.Production {
		return slog.New(slog.NewJSONHandler(output, options))
	}
	return slog.New(slog.NewTextHandler(output, options))
}

func wrapWithAutoMigrate(migrate func(context.Context, string, persistence.MigrationAction) (string, error), next func(context.Context, config.Config, *slog.Logger) error) func(context.Context, config.Config, *slog.Logger) error {
	return func(ctx context.Context, cfg config.Config, logger *slog.Logger) error {
		if cfg.Automigrate {
			result, err := migrate(ctx, cfg.DatabaseMigrationURL, persistence.MigrationUp)
			if err != nil {
				return fmt.Errorf("auto-migrate: %w", err)
			}
			logger.Info("database migrations applied", "result", result)
		}
		return next(ctx, cfg, logger)
	}
}

type runningServer struct {
	name     string
	server   *http.Server
	listener net.Listener
}

func serve(ctx context.Context, cfg config.Config, logger *slog.Logger, build BuildInfo) error {
	publicPool, err := persistence.Open(ctx, cfg.DatabaseURL, cfg.DatabaseMaxConns)
	if err != nil {
		return err
	}
	defer publicPool.Close()
	baseURL, _ := url.Parse(cfg.BaseURL)
	providers, err := configureProviders(ctx, cfg)
	if err != nil {
		return err
	}
	auth, err := authservice.New(authservice.Dependencies{Users: persistence.NewUserStore(publicPool), Sessions: persistence.NewSessionStore(publicPool), AuthRequests: persistence.NewAuthRequestStore(publicPool), Handoffs: persistence.NewHandoffStore(publicPool), Providers: providers, Logger: logger, Standalone: cfg.LocalAdministration(), Development: cfg.Environment == config.Development, DevPlatformAdminEmail: cfg.DevPlatformAdminEmail}, cfg.SessionTTL, cfg.AuthRequestTTL, cfg.AuthHandoffTTL)
	if err != nil {
		return fmt.Errorf("configure authentication service: %w", err)
	}
	tenancy := tenantservice.New(persistence.NewTenancyStore(publicPool))
	var platform *platformservice.Service
	if cfg.LocalAdministration() {
		platform = platformservice.New(persistence.NewPlatformStore(publicPool), baseURL.Hostname(), cfg.DeletionRetention)
	}
	trustedProxies, err := cfg.TrustedProxyPrefixes()
	if err != nil {
		return err
	}
	logger.InfoContext(ctx, "deployment mode configured", "mode", cfg.DeploymentMode, "ownership", cfg.Ownership())
	locales, err := i18n.Load()
	if err != nil {
		return err
	}
	collections, err := collectionservice.New(persistence.NewCollectionStore(publicPool))
	if err != nil {
		return err
	}
	runs := persistence.NewSynchronizationStore(publicPool)
	syncConsole, err := synchronization.NewConsole(persistence.NewCatalogStore(publicPool), runs, runs)
	if err != nil {
		return err
	}
	// The Indexing screen reads and queues tasks only.
	indexingConsole, err := reindex.NewConsole(persistence.NewReindexStore(publicPool), indexingdomain.Profiles())
	if err != nil {
		return err
	}
	catalogSearch, retriever, closeIndex, err := newSearch(cfg, publicPool)
	if err != nil {
		return err
	}
	defer closeIndex()
	api, err := newRetrievalAPI(cfg, logger, providers, persistence.NewUserStore(publicPool), catalogSearch, retriever)
	if err != nil {
		return err
	}
	var pluginPages pluginUI
	var connectorPlugins *pluginRuntime
	if cfg.PluginsDir != "" {
		// Platform plugins administer tenants only where the deployment
		// administers them locally.
		var tenancy pluginhost.Tenancy
		if platform != nil {
			tenancy = platform
		}
		activation, plugins, err := newPluginRuntime(ctx, cfg, logger, publicPool, tenancy)
		if err != nil {
			return err
		}
		// Registered after every pool and index defer: plugins stop once
		// runServers has drained the requests, before the pools and the index
		// close.
		defer plugins.Shutdown()
		// The control plane cannot offer a plugin yet: in managed mode every
		// tenant plugin is offered to every tenant, which enables it alone.
		if !cfg.Standalone() {
			if err := activation.OfferToAllTenants(ctx, tenantPluginNames(plugins.Plugins())); err != nil {
				return err
			}
		}
		pluginPages.manager, pluginPages.grants, pluginPages.activation = plugins, persistence.NewPluginGrantStore(publicPool), activation
		connectorPlugins = &pluginRuntime{activation: activation, manager: plugins}
		// Only serve delivers events: it runs the processes that receive
		// them. Deferred after plugins.Shutdown, the loops stop first.
		dispatcher, err := pluginsvc.NewDispatcher(persistence.NewPluginEventStore(publicPool), pluginEvents{plugins}, activation, logger, pluginsvc.DispatcherOptions{Timeout: cfg.PluginsEventTimeout, MaxAttempts: cfg.PluginsEventMaxAttempts})
		if err != nil {
			return err
		}
		stopEvents := startEventDispatchers(ctx, dispatcher, plugins.Plugins(), logger)
		defer stopEvents()
		pluginPages.events = dispatcher
	}
	sources, err := newSources(cfg, persistence.NewSourceStore(publicPool), logger, connectorPlugins)
	if err != nil {
		return err
	}
	standalone, platformPlugins := consoleModes(cfg)
	publicServer := &http.Server{Addr: cfg.HTTPAddress, Handler: httpadapter.NewHandler(httpadapter.Options{Locales: locales, DefaultLocale: cfg.DefaultLocale, Ownership: cfg.Ownership(), Logger: logger, Readiness: publicPool, Auth: auth, Tenancy: tenancy, Teams: tenantservice.NewTeams(persistence.NewTeamStore(publicPool)), Sources: sources, Sync: syncConsole, Indexing: indexingConsole, Collections: collections, Search: catalogSearch, API: api, Platform: platform, Plugins: pluginPages.host(), PluginActivation: pluginPages.activations(), PluginSlots: pluginPages.slots(), PluginSlotTimeout: cfg.PluginsSlotTimeout, PluginEvents: pluginPages.eventStatuses(), BaseURL: cfg.BaseURL, FormActionOrigins: auth.FormActionOrigins(), SessionTTL: cfg.SessionTTL, AuthRequestTTL: cfg.AuthRequestTTL, AuthHandoffTTL: cfg.AuthHandoffTTL, AuthRateLimitPerClient: cfg.AuthRateLimitPerClient, AuthRateLimitGlobal: cfg.AuthRateLimitGlobal, TrustedProxies: trustedProxies, TenantCacheTTL: cfg.TenantCacheTTL, Standalone: standalone, PlatformPlugins: platformPlugins, Development: cfg.Environment == config.Development, ConsoleURL: cfg.ConsoleURL, ChatURL: cfg.ChatURL, SourceCodeURL: cfg.SourceURL}), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second}
	publicListener, err := net.Listen("tcp", publicServer.Addr)
	if err != nil {
		return fmt.Errorf("listen on public address %s: %w", publicServer.Addr, err)
	}
	servers := []runningServer{{name: "public", server: publicServer, listener: publicListener}}

	var provisioningPool interface{ Close() }
	if cfg.ProvisioningHTTPAddress != "" {
		pool, err := persistence.Open(ctx, cfg.ProvisioningDatabaseURL, cfg.DatabaseMaxConns)
		if err != nil {
			_ = publicListener.Close()
			return err
		}
		provisioningPool = pool
		defer provisioningPool.Close()
		provisioningTenancy := tenantservice.New(persistence.NewTenancyStore(pool))
		changes := persistence.NewChangeStore(pool)
		eventSource, err := changes.Source(ctx)
		if err != nil {
			_ = publicListener.Close()
			return err
		}
		reads := persistence.NewProvisioningReadStore(pool)
		cursorKey, err := reads.CursorKey(ctx)
		if err != nil {
			_ = publicListener.Close()
			return err
		}
		provisioningMembers, err := authservice.New(authservice.Dependencies{Users: persistence.NewUserStore(pool), Sessions: persistence.NewSessionStore(pool), AuthRequests: persistence.NewAuthRequestStore(pool), Handoffs: persistence.NewHandoffStore(pool)}, cfg.SessionTTL, cfg.AuthRequestTTL, cfg.AuthHandoffTTL)
		if err != nil {
			_ = publicListener.Close()
			return err
		}
		tlsConfig, err := provisioningadapter.LoadTLSConfig(cfg.ProvisioningTLSCertFile, cfg.ProvisioningTLSKeyFile, cfg.ProvisioningClientCAFile, cfg.ProvisioningAllowedClientURIs)
		if err != nil {
			_ = publicListener.Close()
			return err
		}
		provisioningServer := &http.Server{Addr: cfg.ProvisioningHTTPAddress, Handler: provisioningadapter.NewHandler(provisioningadapter.Options{Lifecycle: tenantservice.NewLifecycle(persistence.NewLifecycleStore(pool), cfg.DeletionRetention), Deletions: tenantservice.NewResourceDeleter(persistence.NewTenancyStore(pool)), Ownership: cfg.Ownership(), Webhooks: webhookcore.NewService(persistence.NewWebhookStore(pool)), Changes: tenantservice.NewChangeReader(changes), EventSource: eventSource, Reads: tenantservice.NewProvisioningReader(reads), CursorKey: cursorKey, Logger: logger, Readiness: pool, Tenancy: provisioningTenancy, Teams: tenantservice.NewTeams(persistence.NewTeamStore(pool)), Members: provisioningMembers, BaseHostname: baseURL.Hostname(), AllowedClientURIs: cfg.ProvisioningAllowedClientURIs, ApplicationVersion: valueOrUnknown(build.Version), ApplicationCommit: valueOrUnknown(build.Commit), RateLimitPerURI: cfg.ProvisioningRateLimitPerURI, RateLimitWindow: cfg.ProvisioningRateLimitWindow}), TLSConfig: tlsConfig, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second}
		listener, err := net.Listen("tcp", provisioningServer.Addr)
		if err != nil {
			_ = publicListener.Close()
			return fmt.Errorf("listen on provisioning address %s: %w", provisioningServer.Addr, err)
		}
		servers = append(servers, runningServer{name: "provisioning", server: provisioningServer, listener: tls.NewListener(listener, tlsConfig)})
	}
	return runServers(ctx, logger, cfg.ShutdownTimeout, servers)
}

func runServers(ctx context.Context, logger *slog.Logger, shutdownTimeout time.Duration, servers []runningServer) error {
	type result struct {
		name string
		err  error
	}
	results := make(chan result, len(servers))
	for _, item := range servers {
		item := item
		go func() {
			logger.Info("HTTP server started", "listener", item.name, "address", item.listener.Addr().String())
			results <- result{name: item.name, err: item.server.Serve(item.listener)}
		}()
	}
	var runtimeErr error
	select {
	case <-ctx.Done():
	case result := <-results:
		if !errors.Is(result.err, http.ErrServerClosed) {
			runtimeErr = fmt.Errorf("serve %s HTTP: %w", result.name, result.err)
		}
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	for _, item := range servers {
		if err := item.server.Shutdown(shutdownCtx); err != nil {
			_ = item.server.Close()
			if runtimeErr == nil {
				runtimeErr = fmt.Errorf("graceful %s HTTP shutdown: %w", item.name, err)
			}
		}
		_ = item.listener.Close()
	}
	return runtimeErr
}

func configureProviders(ctx context.Context, cfg config.Config) ([]driven.IdentityProvider, error) {
	providers := make([]driven.IdentityProvider, 0, 3)
	client := newProviderHTTPClient(cfg.AuthProviderTimeout)
	if cfg.GitHubEnabled() {
		providers = append(providers, githubadapter.NewWithHTTPClient(cfg.AuthGitHubClientID, cfg.AuthGitHubClientSecret, cfg.AuthRedirectURL("github"), client))
	}
	newOIDC := func(id, issuer, clientID, secret, name string, scopes []string, platformClaim, apiAudience string) error {
		discoveryCtx, cancel := context.WithTimeout(ctx, cfg.AuthDiscoveryTimeout)
		defer cancel()
		provider, err := oidc.New(discoveryCtx, oidc.Config{ID: id, IssuerURL: issuer, ClientID: clientID, ClientSecret: secret, RedirectURL: cfg.AuthRedirectURL(id), Scopes: scopes, DisplayName: name, HTTPClient: client, PlatformPermissionsClaim: platformClaim, APIAudience: apiAudience})
		if err != nil {
			return fmt.Errorf("configure %s identity provider: %w", id, err)
		}
		providers = append(providers, provider)
		return nil
	}
	if cfg.GoogleEnabled() {
		if err := newOIDC("google", "https://accounts.google.com", cfg.AuthGoogleClientID, cfg.AuthGoogleClientSecret, "Google", []string{"openid", "profile", "email"}, "", ""); err != nil {
			return nil, err
		}
	}
	if cfg.OIDCEnabled() {
		if err := newOIDC("oidc", cfg.AuthOIDCIssuerURL, cfg.AuthOIDCClientID, cfg.AuthOIDCClientSecret, cfg.AuthOIDCProviderName, cfg.AuthOIDCScopes, cfg.AuthOIDCPlatformPermissionsClaim, cfg.APIAudience); err != nil {
			return nil, err
		}
	}
	return providers, nil
}

// consoleModes says which administration consoles the public server mounts:
// the local administration pages when RAG owns some of their
// resources, and the platform plugin console in standalone mode only, since
// in managed mode the control plane runs the platform.
func consoleModes(cfg config.Config) (standalone, platformPlugins bool) {
	return cfg.LocalAdministration(), cfg.Standalone()
}
