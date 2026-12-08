//go:build integration

package pluginhost

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/beewii/rag/pkg/pluginsdk"
)

// buildPlugins builds the example plugin and the UI fixture into one
// directory and returns it.
func buildPlugins(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for name, pkg := range map[string]string{"example": "../../../../plugins/example", "ui-plugin": "./testdata/ui-plugin"} {
		build := exec.Command("go", "build", "-trimpath", "-o", filepath.Join(dir, name), pkg)
		build.Env = append(os.Environ(), "CGO_ENABLED=0")
		if output, err := build.CombinedOutput(); err != nil {
			t.Fatalf("build %s: %v\n%s", name, err, output)
		}
	}
	return dir
}

func startManager(t *testing.T, dir string, cooldown time.Duration) (*Manager, *bytes.Buffer) {
	t.Helper()
	var logs bytes.Buffer
	manager := newTestManager(t, dir, &logs)
	manager.options.RestartCooldown = cooldown
	if err := manager.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(manager.Shutdown)
	return manager, &logs
}

func killPlugin(t *testing.T, manager *Manager, name string) int {
	t.Helper()
	manager.mu.Lock()
	loaded := manager.entries[name]
	manager.mu.Unlock()
	loaded.mu.Lock()
	client := loaded.client
	loaded.mu.Unlock()
	pid := client.ReattachConfig().Pid
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for !client.Exited() {
		if time.Now().After(deadline) {
			t.Fatalf("plugin %s did not exit", name)
		}
		time.Sleep(10 * time.Millisecond)
	}
	return pid
}

func currentPID(manager *Manager, name string) int {
	manager.mu.Lock()
	loaded := manager.entries[name]
	manager.mu.Unlock()
	loaded.mu.Lock()
	defer loaded.mu.Unlock()
	return loaded.client.ReattachConfig().Pid
}

func TestManagerLoadsPluginsAndRefusesARenamedCopy(t *testing.T) {
	dir := buildPlugins(t)
	data, err := os.ReadFile(filepath.Join(dir, "example"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "renamed"), data, 0o755); err != nil {
		t.Fatal(err)
	}
	manager, logs := startManager(t, dir, time.Second)

	plugins := manager.Plugins()
	if len(plugins) != 2 || plugins[0].Name != "example" || !plugins[0].HasUI || plugins[1].Name != "ui-plugin" || !plugins[1].HasUI {
		t.Fatalf("plugins = %+v\n%s", plugins, logs)
	}
	if plugins[0].Version != "0.1.0" || plugins[0].DisplayName != "Example plugin" {
		t.Fatalf("example = %+v", plugins[0])
	}
	if !bytes.Contains(logs.Bytes(), []byte(`plugin=renamed`)) || !bytes.Contains(logs.Bytes(), []byte("not as its file name")) {
		t.Fatalf("renamed copy not refused:\n%s", logs)
	}
	if target, err := manager.UITarget(t.Context(), "example"); err != nil || target.Port == 0 {
		t.Fatalf("UITarget(example) = %+v, %v", target, err)
	}
}

func TestManagerRefusesAnotherProtocolVersion(t *testing.T) {
	dir := buildPlugins(t)
	build := exec.Command("go", "build", "-trimpath", "-o", filepath.Join(dir, "old-protocol"), "./testdata/old-protocol")
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build old-protocol: %v\n%s", err, output)
	}
	manager, logs := startManager(t, dir, time.Second)

	plugins := manager.Plugins()
	if len(plugins) != 2 || plugins[0].Name != "example" || plugins[1].Name != "ui-plugin" {
		t.Fatalf("plugins = %+v\n%s", plugins, logs)
	}
	for _, want := range []string{"level=WARN", "plugin not loaded", "plugin=old-protocol", "incompatible API version with plugin. Plugin version: 1, Client versions: [2]"} {
		if !strings.Contains(logs.String(), want) {
			t.Fatalf("old protocol not refused with %q:\n%s", want, logs)
		}
	}
}

func buildFixture(t *testing.T, dir, name, pkg string) {
	t.Helper()
	build := exec.Command("go", "build", "-trimpath", "-o", filepath.Join(dir, name), pkg)
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build %s: %v\n%s", name, err, output)
	}
}

func TestManagerRefusesAnInvalidManifest(t *testing.T) {
	dir := buildPlugins(t)
	buildFixture(t, dir, "invalid-manifest", "./testdata/invalid-manifest")
	manager, logs := startManager(t, dir, time.Second)

	plugins := manager.Plugins()
	if len(plugins) != 2 || plugins[0].Name != "example" || plugins[1].Name != "ui-plugin" {
		t.Fatalf("plugins = %+v\n%s", plugins, logs)
	}
	for _, want := range []string{"level=WARN", "plugin not loaded", "plugin=invalid-manifest", "manifest: routes: the plugin declares routes but serves no UI"} {
		if !strings.Contains(logs.String(), want) {
			t.Fatalf("invalid manifest not refused with %q:\n%s", want, logs)
		}
	}
	// The example declares its manifest; the identity-only fixture is a
	// tenant plugin that declares nothing and keeps its UI.
	example := plugins[0].Manifest
	if example.Scope != pluginsdk.ScopeTenant || len(example.Routes) != 1 || example.Routes[0] != (pluginsdk.Route{Prefix: "/", Host: pluginsdk.RouteHostTenant, Access: pluginsdk.RouteAccessAdmin, FullDocument: true}) {
		t.Fatalf("example manifest = %+v", example)
	}
	if plugins[1].Manifest.Scope != pluginsdk.ScopeTenant || len(plugins[1].Manifest.Routes) != 0 {
		t.Fatalf("ui-plugin manifest = %+v", plugins[1].Manifest)
	}
	if _, err := manager.UITarget(t.Context(), "ui-plugin"); err != nil {
		t.Fatalf("ui-plugin target: %v", err)
	}
}

// A binary replaced by one with an invalid manifest is not restarted, and
// the manifest last accepted stays.
func TestManagerRefusesARestartIntoAnInvalidManifest(t *testing.T) {
	dir := buildPlugins(t)
	manager, logs := startManager(t, dir, time.Millisecond)
	before := manager.Plugins()[0]
	killPlugin(t, manager, "example")
	buildFixture(t, dir, "example", "./testdata/invalid-manifest")

	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(logs.String(), "plugin not restarted") {
		if _, err := manager.UITarget(t.Context(), "example"); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("UITarget error = %v, want ErrUnavailable", err)
		}
		if time.Now().After(deadline) {
			t.Fatalf("no restart refusal:\n%s", logs)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !strings.Contains(logs.String(), "manifest: routes: the plugin declares routes but serves no UI") {
		t.Fatalf("restart not refused for the manifest:\n%s", logs)
	}
	if after := manager.Plugins()[0]; after.Name != "example" || len(after.Manifest.Routes) != 1 || after.Manifest.Routes[0] != before.Manifest.Routes[0] {
		t.Fatalf("manifest after a refused restart = %+v, want %+v", after, before)
	}
}

func TestStartStopsLaunchedPluginsWhenTheDirectoryCheckFails(t *testing.T) {
	dir := buildPlugins(t)
	build := exec.Command("go", "build", "-trimpath", "-o", filepath.Join(dir, "chmod-dir"), "./testdata/chmod-dir")
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build chmod-dir: %v\n%s", err, output)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	var logs bytes.Buffer
	manager := newTestManager(t, dir, &logs)
	if err := manager.Start(t.Context()); err == nil || !strings.Contains(err.Error(), "writable by group or others") {
		t.Fatalf("Start error = %v, want the directory refusal\n%s", err, logs.String())
	}
	manager.mu.Lock()
	launched := manager.entries["chmod-dir"]
	manager.mu.Unlock()
	if launched == nil {
		t.Fatalf("chmod-dir was not launched before the failure\n%s", logs.String())
	}
	if _, client, _ := launched.state(); !client.Exited() {
		t.Fatal("a plugin launched before the failure still runs")
	}
}

func TestManagerRestartsADeadPluginAfterTheCooldown(t *testing.T) {
	manager, _ := startManager(t, buildPlugins(t), 3*time.Second)
	before, err := manager.UITarget(t.Context(), "ui-plugin")
	if err != nil {
		t.Fatal(err)
	}
	oldPID := killPlugin(t, manager, "ui-plugin")

	if _, err := manager.UITarget(t.Context(), "ui-plugin"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("UITarget during the cooldown error = %v, want ErrUnavailable", err)
	}
	var after Target
	deadline := time.Now().Add(10 * time.Second)
	for {
		if after, err = manager.UITarget(t.Context(), "ui-plugin"); err == nil {
			break
		}
		if !errors.Is(err, ErrUnavailable) || time.Now().After(deadline) {
			t.Fatalf("UITarget after the cooldown error = %v", err)
		}
		time.Sleep(100 * time.Millisecond)
	}
	if after.Token == before.Token || after.Token == "" {
		t.Fatal("the UI token was not regenerated on restart")
	}
	if currentPID(manager, "ui-plugin") == oldPID {
		t.Fatal("the plugin was not restarted")
	}
}

func TestManagerRefusesARestartFromADirectoryOthersCanWrite(t *testing.T) {
	dir := buildPlugins(t)
	manager, logs := startManager(t, dir, time.Second)
	killPlugin(t, manager, "ui-plugin")
	if err := os.Chmod(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	time.Sleep(time.Second)
	if _, err := manager.UITarget(t.Context(), "ui-plugin"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("UITarget error = %v, want ErrUnavailable", err)
	}
	if !bytes.Contains(logs.Bytes(), []byte("writable by group or others")) {
		t.Fatalf("no refusal logged:\n%s", logs)
	}
}

func TestManagerKeepsTheCooldownForACancelledRequest(t *testing.T) {
	manager, _ := startManager(t, buildPlugins(t), time.Second)
	killPlugin(t, manager, "ui-plugin")
	time.Sleep(time.Second)
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := manager.UITarget(cancelled, "ui-plugin"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("cancelled UITarget error = %v, want ErrUnavailable", err)
	}
	if _, err := manager.UITarget(t.Context(), "ui-plugin"); err != nil {
		t.Fatalf("a cancelled request used up the cooldown: %v", err)
	}
}

// The request that starts a restart may go away during the handshake: the
// restart still completes for the requests waiting on it.
func TestManagerFinishesARestartWhoseRequestIsCancelled(t *testing.T) {
	manager, logs := startManager(t, buildPlugins(t), time.Second)
	oldPID := killPlugin(t, manager, "ui-plugin")
	time.Sleep(time.Second)
	first, cancel := context.WithCancel(t.Context())
	var started sync.WaitGroup
	started.Go(func() { _, _ = manager.UITarget(first, "ui-plugin") })
	time.Sleep(20 * time.Millisecond)
	cancel()
	target, err := manager.UITarget(t.Context(), "ui-plugin")
	started.Wait()
	if err != nil || target.Port == 0 {
		t.Fatalf("waiting request = %+v, %v\n%s", target, err, logs)
	}
	if currentPID(manager, "ui-plugin") == oldPID {
		t.Fatal("plugin was not restarted")
	}
}

func TestManagerTargetReachesThePluginUIWithItsTokenOnly(t *testing.T) {
	manager, _ := startManager(t, buildPlugins(t), time.Second)
	target, err := manager.UITarget(t.Context(), "ui-plugin")
	if err != nil {
		t.Fatal(err)
	}
	url := fmt.Sprintf("http://127.0.0.1:%d/settings", target.Port)
	for token, want := range map[string]int{"": http.StatusForbidden, "wrong": http.StatusForbidden, target.Token: http.StatusOK} {
		request, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
		if token != "" {
			request.Header.Set(pluginsdk.HeaderToken, token)
		}
		request.Header.Set(pluginsdk.HeaderTenantID, "tenant-1")
		request.Header.Set(pluginsdk.HeaderBasePath, "/plugins/ui-plugin/")
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if response.StatusCode != want {
			t.Fatalf("token %q: status %d, want %d", token, response.StatusCode, want)
		}
		if want == http.StatusOK && string(body) != "ui-plugin /settings tenant=tenant-1 base=/plugins/ui-plugin/" {
			t.Fatalf("body = %q", body)
		}
	}
}

func TestManagerRestartsOnceForConcurrentRequests(t *testing.T) {
	manager, _ := startManager(t, buildPlugins(t), time.Second)
	killPlugin(t, manager, "ui-plugin")
	time.Sleep(time.Second)

	tokens := make([]string, 8)
	var requests sync.WaitGroup
	for index := range tokens {
		requests.Go(func() {
			if target, err := manager.UITarget(t.Context(), "ui-plugin"); err == nil {
				tokens[index] = target.Token
			}
		})
	}
	requests.Wait()
	for _, token := range tokens {
		if token == "" || token != tokens[0] {
			t.Fatalf("tokens = %v, want one restart shared by every request", tokens)
		}
	}
}

func TestShutdownRefusesLaterRestarts(t *testing.T) {
	manager, _ := startManager(t, buildPlugins(t), time.Second)
	manager.Shutdown()
	time.Sleep(time.Second)
	if _, err := manager.UITarget(t.Context(), "ui-plugin"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("UITarget after Shutdown error = %v, want ErrUnavailable", err)
	}
}
