package pluginhost

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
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

type fakeGrants struct {
	mu     sync.Mutex
	err    error
	seeded map[string][]map[string][]string
}

func (f *fakeGrants) SeedDefaultGrants(_ context.Context, plugin string, defaults map[string][]string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	if f.seeded == nil {
		f.seeded = map[string][]map[string][]string{}
	}
	f.seeded[plugin] = append(f.seeded[plugin], defaults)
	return nil
}

func (f *fakeGrants) calls(plugin string) []map[string][]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.seeded[plugin])
}

func TestSeedGrantsRecordsTheDefaultsOfEveryPermission(t *testing.T) {
	grants := &fakeGrants{}
	manager := New(Options{StartTimeout: time.Second, Grants: grants})
	plugin := Plugin{Name: "billing", Manifest: pluginsdk.Manifest{Permissions: []pluginsdk.Permission{
		{Key: "invoices.read", DefaultRoles: []string{pluginsdk.RoleTenantOwner, pluginsdk.RoleOrganizationMember}},
		{Key: "export"},
	}}}
	if err := manager.seedGrants(t.Context(), plugin); err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{"invoices.read": {pluginsdk.RoleTenantOwner, pluginsdk.RoleOrganizationMember}, "export": nil}
	if calls := grants.calls("billing"); len(calls) != 1 || !maps.EqualFunc(calls[0], want, slices.Equal) {
		t.Fatalf("seeded = %v", calls)
	}
	// Nothing to seed without a permission or a store.
	if err := manager.seedGrants(t.Context(), Plugin{Name: "plain"}); err != nil || len(grants.calls("plain")) != 0 {
		t.Fatalf("plugin without permissions: %v %v", err, grants.calls("plain"))
	}
	if err := New(Options{}).seedGrants(t.Context(), plugin); err != nil {
		t.Fatal(err)
	}
	grants.err = errors.New("database down")
	if err := manager.seedGrants(t.Context(), plugin); err == nil || !strings.Contains(err.Error(), "seed default grants: database down") {
		t.Fatalf("failed seed = %v", err)
	}
}
