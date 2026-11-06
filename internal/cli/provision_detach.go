package cli

import (
	"context"
	"errors"
	"fmt"

	"github.com/kvitrvn/go-saas/internal/adapter/driven/persistence"
	"github.com/kvitrvn/go-saas/internal/config"
	"github.com/spf13/cobra"
)

func newProvisionDetachCommand(options Options) *cobra.Command {
	var discard bool
	command := &cobra.Command{Use: "detach", Short: "Discard webhook secrets and delivery state after stopping all writers", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		if !discard {
			return errors.New("detach requires --discard-webhooks; stop all servers and workers first")
		}
		cfg, err := options.LoadConfig()
		if err != nil {
			return err
		}
		if err := options.Detach(cmd.Context(), cfg); err != nil {
			return err
		}
		_, err = fmt.Fprintln(options.Out, "Webhook subscriptions and deliveries removed; resource and identity data preserved.")
		return err
	}}
	command.Flags().BoolVar(&discard, "discard-webhooks", false, "remove all webhook subscriptions, signing secrets and deliveries")
	return command
}
func detachProvisioning(ctx context.Context, cfg config.Config) error {
	pool, err := persistence.Open(ctx, cfg.DatabaseMigrationURL, cfg.DatabaseMaxConns)
	if err != nil {
		return err
	}
	defer pool.Close()
	return persistence.DetachWebhooks(ctx, pool)
}
