package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kvitrvn/go-saas/internal/config"
)

func TestPrivateExportCompletionAndFailure(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.ndjson")
	content := "{\"type\":\"resource\",\"email\":\"private@example.test\"}\n"
	if err := writePrivateExport(path, func(out io.Writer) (int64, error) { _, err := io.WriteString(out, content); return 1, err }); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("permissions %v %v", info, err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var footer struct {
		Type      string
		Resources int64
		SHA256    string
	}
	if err := json.Unmarshal(data[len(content):], &footer); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte(content))
	if footer.Type != "complete" || footer.Resources != 1 || footer.SHA256 != hex.EncodeToString(digest[:]) {
		t.Fatal("invalid completion marker")
	}
	if err := writePrivateExport(path, func(io.Writer) (int64, error) { t.Fatal("overwrote export"); return 0, nil }); err == nil {
		t.Fatal("existing file accepted")
	}
	failed := filepath.Join(t.TempDir(), "failed")
	sentinel := errors.New("write failed")
	if err := writePrivateExport(failed, func(out io.Writer) (int64, error) { _, _ = io.WriteString(out, "partial"); return 0, sentinel }); !errors.Is(err, sentinel) {
		t.Fatal(err)
	}
	if _, err := os.Stat(failed); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("partial file retained")
	}
}

func TestExportAndDetachCommandsUseInjectedDependencies(t *testing.T) {
	var output bytes.Buffer
	calls := 0
	options := Options{Out: &output, Err: io.Discard, LoadConfig: func() (config.Config, error) { return config.Config{}, nil }, Export: func(context.Context, config.Config, string) error { calls++; return nil }, Detach: func(context.Context, config.Config) error { calls++; return nil }}
	for _, args := range [][]string{{"provision", "export", "--output", "-"}, {"provision", "detach"}} {
		cmd := New(options)
		cmd.SetArgs(args)
		if err := cmd.Execute(); err == nil {
			t.Fatal("unsafe invocation accepted")
		}
	}
	if calls != 0 {
		t.Fatal("validation did not precede dependency")
	}
	for _, args := range [][]string{{"provision", "export", "--output", "private.ndjson"}, {"provision", "detach", "--discard-webhooks"}} {
		cmd := New(options)
		cmd.SetArgs(args)
		if err := cmd.Execute(); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 2 || strings.Contains(output.String(), "@") {
		t.Fatal("command output or injection")
	}
}
