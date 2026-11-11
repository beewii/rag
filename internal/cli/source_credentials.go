package cli

import (
	"context"
	"errors"
	"fmt"

	"github.com/spf13/cobra"

	"github.com/beewii/rag/internal/adapter/driven/persistence"
	"github.com/beewii/rag/internal/config"
	"github.com/beewii/rag/internal/core/sources/credential"
)

func newSourceCredentialsCommand(options Options) *cobra.Command {
	root := &cobra.Command{Use: "source-credentials", Short: "Maintain the encrypted credentials of sources", Args: cobra.NoArgs}
	root.AddCommand(&cobra.Command{
		Use:   "rotate",
		Short: "Re-encrypt every source credential under the current key",
		Long: "Re-encrypts every source credential sealed under a retired key with the key of RAG_SOURCE_CREDENTIAL_KEY, " +
			"one credential per transaction, through the migration owner connection. An interrupted run resumes where it stopped. " +
			"Remove a retired key only once a run reports that none remains.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := options.LoadConfig()
			if err != nil {
				return err
			}
			summary, err := options.RotateCredentials(cmd.Context(), cfg)
			if err != nil {
				return err
			}
			if _, err := fmt.Fprintf(options.Out, "Rotated %d source credentials; %d remain under other keys.\n", summary.Rotated, summary.Remaining); err != nil {
				return err
			}
			if summary.Remaining > 0 {
				return errors.New("concurrent writes held some credentials; run the rotation again")
			}
			return nil
		},
	})
	return root
}

// sourceCredentialKeyring builds the keyring of the configured keys, or nil
// when the deployment has none.
func sourceCredentialKeyring(cfg config.Config) (*credential.Keyring, error) {
	current, retired, err := cfg.SourceCredentialKeys()
	if err != nil || current.ID == "" {
		return nil, err
	}
	keys := map[string][]byte{current.ID: current.Secret}
	for _, key := range retired {
		keys[key.ID] = key.Secret
	}
	return credential.NewKeyring(current.ID, keys)
}

func rotateSourceCredentials(ctx context.Context, cfg config.Config) (persistence.RotationSummary, error) {
	keyring, err := sourceCredentialKeyring(cfg)
	if err != nil {
		return persistence.RotationSummary{}, err
	}
	if keyring == nil {
		return persistence.RotationSummary{}, errors.New("rotation needs RAG_SOURCE_CREDENTIAL_KEY")
	}
	pool, err := persistence.Open(ctx, cfg.DatabaseMigrationURL, cfg.DatabaseMaxConns)
	if err != nil {
		return persistence.RotationSummary{}, err
	}
	defer pool.Close()
	return persistence.NewSourceCredentialRotation(pool).Rotate(ctx, keyring.CurrentKeyID(), keyring.Reseal)
}
