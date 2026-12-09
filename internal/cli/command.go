package cli

import (
	"context"
	"io"
	"log/slog"
	"os"

	"github.com/spf13/cobra"

	"github.com/beewii/rag/internal/adapter/driven/persistence"
	"github.com/beewii/rag/internal/config"
)

type BuildInfo struct {
	Version string
	Commit  string
	Date    string
}

type Options struct {
	Export     func(context.Context, config.Config, string) error
	Detach     func(context.Context, config.Config) error
	Build      BuildInfo
	Out        io.Writer
	Err        io.Writer
	LoadConfig func() (config.Config, error)
	Serve      func(context.Context, config.Config, *slog.Logger) error
	Migrate    func(context.Context, string, persistence.MigrationAction) (string, error)
	Provision  func(context.Context, config.Config, ProvisionRequest) (ProvisionSummary, error)
	Worker     func(context.Context, config.Config, *slog.Logger) error
	// RotateCredentials re-encrypts source credentials under the current key.
	RotateCredentials func(context.Context, config.Config) (persistence.RotationSummary, error)
	// RetireProfile drops the index schemas of an indexing profile and
	// returns how many.
	RetireProfile func(context.Context, config.Config, string) (int, error)
	// UninstallPlugin runs the uninstall hook of one plugin.
	UninstallPlugin func(context.Context, config.Config, *slog.Logger, string) error
}

func New(options Options) *cobra.Command {
	if options.Out == nil {
		options.Out = os.Stdout
	}
	if options.Err == nil {
		options.Err = os.Stderr
	}
	if options.LoadConfig == nil {
		options.LoadConfig = config.Load
	}
	if options.Migrate == nil {
		options.Migrate = persistence.Migrate
	}
	if options.Serve == nil {
		options.Serve = func(ctx context.Context, cfg config.Config, logger *slog.Logger) error {
			return serve(ctx, cfg, logger, options.Build)
		}
	}
	if options.Provision == nil {
		options.Provision = provision
	}
	if options.Export == nil {
		options.Export = exportProvisioning
	}
	if options.Detach == nil {
		options.Detach = detachProvisioning
	}
	if options.Worker == nil {
		options.Worker = worker
	}
	if options.RotateCredentials == nil {
		options.RotateCredentials = rotateSourceCredentials
	}
	if options.RetireProfile == nil {
		options.RetireProfile = retireIndexProfile
	}
	if options.UninstallPlugin == nil {
		options.UninstallPlugin = uninstallPlugin
	}
	options.Serve = wrapWithAutoMigrate(options.Migrate, options.Serve)
	options.Worker = wrapWithAutoMigrate(options.Migrate, options.Worker)

	root := &cobra.Command{
		Use:           "rag",
		Short:         "Document knowledge service of the BeeWii ecosystem",
		SilenceErrors: true,
		SilenceUsage:  true,
	}
	root.SetOut(options.Out)
	root.SetErr(options.Err)
	root.AddCommand(newServeCommand(options))
	root.AddCommand(newMigrateCommand(options))
	root.AddCommand(newProvisionCommand(options))
	root.AddCommand(newWorkerCommand(options))
	root.AddCommand(newSourceCredentialsCommand(options))
	root.AddCommand(newIndexCommand(options))
	root.AddCommand(newPluginsCommand(options))
	root.AddCommand(newVersionCommand(options))
	return root
}
