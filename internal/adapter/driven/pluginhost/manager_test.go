package pluginhost

import (
	"bytes"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/beewii/rag/pkg/pluginsdk"
)

func newTestManager(t *testing.T, dir string, logs *bytes.Buffer) *Manager {
	t.Helper()
	return New(Options{Dir: dir, StartTimeout: 5 * time.Second, RestartCooldown: time.Second, Logger: slog.New(slog.NewTextHandler(logs, nil))})
}

func TestStartWithAMissingOrEmptyDirectoryOnlyWarns(t *testing.T) {
	for name, dir := range map[string]string{"missing": filepath.Join(t.TempDir(), "missing"), "empty": t.TempDir()} {
		t.Run(name, func(t *testing.T) {
			var logs bytes.Buffer
			manager := newTestManager(t, dir, &logs)
			if err := manager.Start(t.Context()); err != nil {
				t.Fatal(err)
			}
			if len(manager.Plugins()) != 0 || !bytes.Contains(logs.Bytes(), []byte("level=WARN")) {
				t.Fatalf("plugins=%v logs=%s", manager.Plugins(), logs.String())
			}
			manager.Shutdown()
			manager.Shutdown()
		})
	}
}

func TestStartFailsOnAnUnusableDirectory(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	unreadable := t.TempDir()
	if err := os.Chmod(unreadable, 0o300); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(unreadable, 0o700) })
	writable := t.TempDir()
	if err := os.Chmod(writable, 0o777); err != nil {
		t.Fatal(err)
	}
	for name, dir := range map[string]string{"file": file, "unreadable": unreadable, "writable by others": writable} {
		t.Run(name, func(t *testing.T) {
			if name == "unreadable" && os.Geteuid() == 0 {
				t.Skip("root reads any directory")
			}
			var logs bytes.Buffer
			if err := newTestManager(t, dir, &logs).Start(t.Context()); err == nil {
				t.Fatal("Start error = nil")
			}
		})
	}
}

func TestStartRunsOnceAndNotAfterShutdown(t *testing.T) {
	var logs bytes.Buffer
	manager := newTestManager(t, t.TempDir(), &logs)
	if err := manager.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := manager.Start(t.Context()); err == nil {
		t.Fatal("second Start error = nil")
	}
	closed := newTestManager(t, t.TempDir(), &logs)
	closed.Shutdown()
	if err := closed.Start(t.Context()); err == nil {
		t.Fatal("Start after Shutdown error = nil")
	}
}

func TestStartSkipsAPluginThatFailsTheHandshake(t *testing.T) {
	dir := t.TempDir()
	writeExecutable(t, filepath.Join(dir, "broken"), 0o755)
	var logs bytes.Buffer
	manager := newTestManager(t, dir, &logs)
	if err := manager.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer manager.Shutdown()
	if len(manager.Plugins()) != 0 || !bytes.Contains(logs.Bytes(), []byte("plugin not loaded")) {
		t.Fatalf("plugins=%v logs=%s", manager.Plugins(), logs.String())
	}
}

func TestUITargetOfAnUnknownPlugin(t *testing.T) {
	var logs bytes.Buffer
	manager := newTestManager(t, t.TempDir(), &logs)
	if _, err := manager.UITarget(t.Context(), "missing", pluginsdk.ScopeTenant); !errors.Is(err, ErrNotFound) {
		t.Fatalf("error = %v, want ErrNotFound", err)
	}
}

func TestStartLogsAPluginVariableNoPluginClaims(t *testing.T) {
	dir := t.TempDir()
	var logs bytes.Buffer
	manager := newTestManager(t, dir, &logs)
	manager.options.Env = map[string]map[string]string{"missing": {"TOKEN": "sentinel-credential"}}
	if err := manager.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer manager.Shutdown()
	if !strings.Contains(logs.String(), `msg="plugin variables ignored, no plugin has their name" plugin=missing`) || strings.Contains(logs.String(), "sentinel-credential") {
		t.Fatalf("logs = %s", logs.String())
	}
}

func TestInspectChecksThePluginName(t *testing.T) {
	dir := t.TempDir()
	long := "a" + strings.Repeat("b", maxNameLength-1)
	for _, name := range []string{"a", "my-plugin", "a1-b2-c3", long} {
		writeExecutable(t, filepath.Join(dir, name), 0o755)
		if _, err := inspect(dir, name); err != nil {
			t.Errorf("inspect(%q) = %v", name, err)
		}
	}
	for _, name := range []string{long + "c", "a--b", "a-", "-a", "1a", "A", "a_b", "a.b"} {
		writeExecutable(t, filepath.Join(dir, name), 0o755)
		if _, err := inspect(dir, name); err == nil || !strings.Contains(err.Error(), "not a plugin name") {
			t.Errorf("inspect(%q) = %v, want a name refusal", name, err)
		}
	}
}

func TestStartLogsPluginVariablesWithoutADirectory(t *testing.T) {
	var logs bytes.Buffer
	manager := newTestManager(t, filepath.Join(t.TempDir(), "missing"), &logs)
	manager.options.Env = map[string]map[string]string{"example": {"TOKEN": "sentinel-credential"}}
	if err := manager.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer manager.Shutdown()
	if !strings.Contains(logs.String(), `msg="plugin variables ignored, no plugin has their name" plugin=example`) || strings.Contains(logs.String(), "sentinel-credential") {
		t.Fatalf("logs = %s", logs.String())
	}
}
