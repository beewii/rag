package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/kvitrvn/go-saas/internal/adapter/driven/persistence"
	provisioning "github.com/kvitrvn/go-saas/internal/adapter/driving/provisioning"
	"github.com/kvitrvn/go-saas/internal/config"
	"github.com/spf13/cobra"
)

func newProvisionExportCommand(options Options) *cobra.Command {
	var path string
	command := &cobra.Command{Use: "export", Short: "Export provisioning state to a new private NDJSON file", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		if path == "" || path == "-" {
			return errors.New("export requires a file path; stdout is not supported")
		}
		cfg, err := options.LoadConfig()
		if err != nil {
			return err
		}
		if err := options.Export(cmd.Context(), cfg, path); err != nil {
			return err
		}
		_, err = fmt.Fprintln(options.Out, "Provisioning export completed.")
		return err
	}}
	command.Flags().StringVar(&path, "output", "", "new export file (contains account personal data)")
	_ = command.MarkFlagRequired("output")
	return command
}

func exportProvisioning(ctx context.Context, cfg config.Config, path string) error {
	return writePrivateExport(path, func(out io.Writer) (int64, error) {
		pool, err := persistence.Open(ctx, cfg.ProvisioningDatabaseURL, cfg.DatabaseMaxConns)
		if err != nil {
			return 0, err
		}
		defer pool.Close()
		changes, reads := persistence.NewChangeStore(pool), persistence.NewProvisioningReadStore(pool)
		source, err := changes.Source(ctx)
		if err != nil {
			return 0, err
		}
		key, err := reads.CursorKey(ctx)
		if err != nil {
			return 0, err
		}
		position, err := changes.CaptureChangePosition(ctx)
		if err != nil {
			return 0, err
		}
		header := struct {
			Type      string            `json:"type"`
			Format    string            `json:"format"`
			Source    string            `json:"source"`
			Cursor    string            `json:"cursor"`
			Ownership map[string]string `json:"ownership"`
		}{"header", "go-saas-provisioning-export-v1", source, provisioning.EncodeEventCursor(key, source, position), cfg.Ownership()}
		if err := json.NewEncoder(out).Encode(header); err != nil {
			return 0, err
		}
		return reads.Export(ctx, out)
	})
}

func writePrivateExport(path string, write func(io.Writer) (int64, error)) (err error) {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return fmt.Errorf("create export file: %w", err)
	}
	complete := false
	defer func() {
		_ = file.Close()
		if !complete {
			_ = os.Remove(path)
		}
	}()
	digest := sha256.New()
	count, err := write(io.MultiWriter(file, digest))
	if err != nil {
		return fmt.Errorf("write export: %w", err)
	}
	footer := struct {
		Type      string `json:"type"`
		Resources int64  `json:"resources"`
		SHA256    string `json:"sha256"`
	}{"complete", count, hex.EncodeToString(digest.Sum(nil))}
	if err := json.NewEncoder(file).Encode(footer); err != nil {
		return fmt.Errorf("complete export: %w", err)
	}
	if err := file.Sync(); err != nil {
		return fmt.Errorf("sync export: %w", err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("close export: %w", err)
	}
	complete = true
	return nil
}
