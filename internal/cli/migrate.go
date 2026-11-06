package cli

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/kvitrvn/go-saas/internal/adapter/driven/persistence"
)

func newMigrateCommand(options Options) *cobra.Command {
	command := &cobra.Command{
		Use:   "migrate",
		Short: "Manage embedded PostgreSQL migrations",
		Args:  cobra.NoArgs,
	}
	command.AddCommand(&cobra.Command{
		Use:   "up",
		Short: "Apply all pending migrations",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runMigration(cmd, options, persistence.MigrationUp)
		},
	})
	command.AddCommand(newMigrateDownCommand(options))
	command.AddCommand(&cobra.Command{
		Use:   "version",
		Short: "Print the current migration version",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runMigration(cmd, options, persistence.MigrationVersion)
		},
	})
	return command
}

func newMigrateDownCommand(options Options) *cobra.Command {
	var all bool
	command := &cobra.Command{
		Use:   "down",
		Short: "Roll back the most recent migration",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			action := persistence.MigrationDown
			if all {
				action = persistence.MigrationDownAll
			}
			return runMigration(cmd, options, action)
		},
	}
	command.Flags().BoolVar(&all, "all", false, "roll back all applied migrations")
	return command
}

func runMigration(cmd *cobra.Command, options Options, action persistence.MigrationAction) error {
	cfg, err := options.LoadConfig()
	if err != nil {
		return err
	}
	result, err := options.Migrate(cmd.Context(), cfg.DatabaseMigrationURL, action)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(options.Out, result)
	return err
}
