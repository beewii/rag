package cli

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/spf13/cobra"

	"github.com/beewii/rag/internal/adapter/driven/persistence"
	smtpadapter "github.com/beewii/rag/internal/adapter/driven/smtp"
	webhookadapter "github.com/beewii/rag/internal/adapter/driven/webhook"
	"github.com/beewii/rag/internal/config"
	mailservice "github.com/beewii/rag/internal/core/accessmail/service"
	webhookcore "github.com/beewii/rag/internal/core/webhook"
	"github.com/beewii/rag/internal/i18n"
)

func newWorkerCommand(options Options) *cobra.Command {
	return &cobra.Command{Use: "worker", Short: "Process access emails, externally owned webhooks, source synchronization and indexing", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		cfg, err := options.LoadConfig()
		if err != nil {
			return err
		}
		return options.Worker(cmd.Context(), cfg, newLogger(cfg, options.Err))
	}}
}

func worker(ctx context.Context, cfg config.Config, logger *slog.Logger) error {
	if cfg.Ownership()["webhook_subscription"] == "local" {
		pool, err := persistence.Open(ctx, cfg.WebhookDatabaseURL, cfg.DatabaseMaxConns)
		if err != nil {
			return err
		}
		err = persistence.RequireDetachedWebhooks(ctx, pool)
		pool.Close()
		if err != nil {
			return err
		}
	}
	// One set of plugin processes serves the tenant purge notice and the
	// connector calls of synchronization and indexing. Deferred first, so it
	// stops once every loop has returned.
	var plugins *pluginRuntime
	if cfg.PluginsDir != "" {
		started, closePlugins, err := startWorkerPlugins(ctx, cfg, logger)
		if err != nil {
			return err
		}
		defer closePlugins()
		plugins = started
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	withPlugins := func(loop func(context.Context, config.Config, *slog.Logger, *pluginRuntime) error) func(context.Context, config.Config, *slog.Logger) error {
		return func(ctx context.Context, cfg config.Config, logger *slog.Logger) error {
			return loop(ctx, cfg, logger, plugins)
		}
	}
	loops := []func(context.Context, config.Config, *slog.Logger) error{accessEmailWorker, withPlugins(purgeWorker), withPlugins(synchronizationWorker), withPlugins(indexingWorker)}
	if cfg.Ownership()["webhook_subscription"] == "control_plane" {
		loops = append(loops, managedWorker)
	}
	count := len(loops)
	results := make(chan error, count)
	for _, loop := range loops {
		go func() { results <- loop(ctx, cfg, logger) }()
	}
	var failure error
	for range count {
		err := <-results
		cancel()
		if err != nil && !errors.Is(err, context.Canceled) && failure == nil {
			failure = err
		}
	}
	return failure
}

// startWorkerPlugins starts the worker's own plugin processes over an
// application pool: activations are read through the application role,
// under the tenant's row security. No tenancy command is served.
func startWorkerPlugins(ctx context.Context, cfg config.Config, logger *slog.Logger) (*pluginRuntime, func(), error) {
	pool, err := persistence.Open(ctx, cfg.DatabaseURL, cfg.DatabaseMaxConns)
	if err != nil {
		return nil, nil, err
	}
	activation, manager, err := newPluginRuntime(ctx, cfg, logger, pool, nil)
	if err != nil {
		pool.Close()
		return nil, nil, err
	}
	return &pluginRuntime{activation: activation, manager: manager}, func() {
		manager.Shutdown()
		pool.Close()
	}, nil
}

func accessEmailWorker(ctx context.Context, cfg config.Config, logger *slog.Logger) error {
	pool, err := persistence.Open(ctx, cfg.DatabaseURL, cfg.DatabaseMaxConns)
	if err != nil {
		return err
	}
	defer pool.Close()
	locales, err := i18n.Load()
	if err != nil {
		return err
	}
	locale, ok := locales.Lookup(cfg.DefaultLocale)
	if !ok {
		return fmt.Errorf("default locale %q is not supported", cfg.DefaultLocale)
	}
	sender := smtpadapter.New(smtpadapter.Config{Address: cfg.SMTPAddress, From: cfg.SMTPFrom, Username: cfg.SMTPUsername, Password: cfg.SMTPPassword, StartTLS: cfg.SMTPStartTLS, BaseURL: cfg.BaseURL, Timeout: 15 * time.Second, Printer: locales.Printer(locale)})
	worker, err := mailservice.New(persistence.NewAccessEmailStore(pool), sender, logger, cfg.WorkerPollInterval, cfg.WorkerLease, cfg.WorkerMaxAttempts, cfg.AccessEmailRetention, cfg.OrphanPrincipalRetention)
	if err != nil {
		return err
	}
	return worker.Run(ctx)
}

func managedWorker(ctx context.Context, cfg config.Config, logger *slog.Logger) error {
	pool, err := persistence.Open(ctx, cfg.WebhookDatabaseURL, cfg.DatabaseMaxConns)
	if err != nil {
		return err
	}
	defer pool.Close()
	var roots *x509.CertPool
	if cfg.WebhookCAFile != "" {
		roots, err = x509.SystemCertPool()
		if err != nil {
			return errors.New("load webhook system trust roots")
		}
		certs, err := os.ReadFile(cfg.WebhookCAFile)
		if err != nil {
			return errors.New("read webhook CA file")
		}
		if !roots.AppendCertsFromPEM(certs) {
			return errors.New("invalid webhook CA file")
		}
	}
	sender := webhookadapter.New(cfg.WebhookTimeout, roots)
	defer sender.Close()
	worker := webhookcore.NewWorker(persistence.NewWebhookStore(pool), sender, logger, webhookcore.WorkerOptions{Poll: cfg.WebhookPollInterval, Lease: cfg.WebhookLease, MaxAttempts: cfg.WebhookMaxAttempts, DeliveryLifetime: cfg.WebhookDeliveryLifetime, DeliveryRetention: cfg.WebhookDeliveryRetention, AuditRetention: cfg.ChangeAuditRetention, PublicationRetention: cfg.ChangePublicationRetention, OrphanRetention: cfg.OrphanPrincipalRetention})
	return worker.Run(ctx)
}
