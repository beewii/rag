package cli

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/beewii/rag/internal/adapter/driven/persistence"
	"github.com/beewii/rag/internal/config"
)

func runRotation(t *testing.T, rotate func(context.Context, config.Config) (persistence.RotationSummary, error)) (string, error) {
	t.Helper()
	var output bytes.Buffer
	want := config.Config{Environment: config.Development, SourceCredentialKey: "loaded"}
	command := New(Options{
		Out:        &output,
		Err:        io.Discard,
		LoadConfig: func() (config.Config, error) { return want, nil },
		RotateCredentials: func(ctx context.Context, cfg config.Config) (persistence.RotationSummary, error) {
			if cfg.SourceCredentialKey != "loaded" {
				t.Errorf("rotation got config %+v", cfg)
			}
			return rotate(ctx, cfg)
		},
	})
	command.SetArgs([]string{"source-credentials", "rotate"})
	err := command.Execute()
	return output.String(), err
}

func TestRotateCommandReportsCountsOnly(t *testing.T) {
	out, err := runRotation(t, func(context.Context, config.Config) (persistence.RotationSummary, error) {
		return persistence.RotationSummary{Rotated: 3}, nil
	})
	if err != nil || out != "Rotated 3 source credentials; 0 remain under other keys.\n" {
		t.Fatalf("output = %q, %v", out, err)
	}
	out, err = runRotation(t, func(context.Context, config.Config) (persistence.RotationSummary, error) {
		return persistence.RotationSummary{Rotated: 1, Remaining: 2}, nil
	})
	if err == nil || !strings.Contains(out, "2 remain") {
		t.Fatalf("an incomplete rotation succeeded: %q, %v", out, err)
	}
	failure := errors.New("database unavailable")
	if _, err := runRotation(t, func(context.Context, config.Config) (persistence.RotationSummary, error) {
		return persistence.RotationSummary{}, failure
	}); !errors.Is(err, failure) {
		t.Fatalf("error = %v, want the rotation failure", err)
	}
}

func TestSourceCredentialKeyring(t *testing.T) {
	keyring, err := sourceCredentialKeyring(config.Config{})
	if err != nil || keyring != nil {
		t.Fatalf("no key = %v, %v, want no keyring", keyring, err)
	}
	if _, err := rotateSourceCredentials(context.Background(), config.Config{}); err == nil || !strings.Contains(err.Error(), "RAG_SOURCE_CREDENTIAL_KEY") {
		t.Fatalf("rotation without a key = %v", err)
	}
	key := func(fill byte) string { return base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{fill}, 32)) }
	keyring, err = sourceCredentialKeyring(config.Config{SourceCredentialKey: "new:" + key(1), SourceCredentialRetiredKeys: "old:" + key(2)})
	if err != nil || keyring.CurrentKeyID() != "new" {
		t.Fatalf("keyring = %v, %v", keyring, err)
	}
}
