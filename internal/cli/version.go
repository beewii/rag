package cli

import (
	"fmt"

	"github.com/spf13/cobra"
)

func newVersionCommand(options Options) *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print build information",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			_, err := fmt.Fprintf(
				options.Out,
				"go-saas %s (commit %s, built %s)\n",
				valueOrUnknown(options.Build.Version),
				valueOrUnknown(options.Build.Commit),
				valueOrUnknown(options.Build.Date),
			)
			return err
		},
	}
}

func valueOrUnknown(value string) string {
	if value == "" {
		return "unknown"
	}
	return value
}
