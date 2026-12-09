//go:build integration

package pluginhost

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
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
	if target, err := manager.UITarget(t.Context(), "example", pluginsdk.ScopeTenant); err != nil || target.Port == 0 {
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
	// Both declare a console at /; ui-plugin leaves its scope unspecified and
	// is read as a tenant plugin.
	for _, plugin := range plugins {
		if manifest := plugin.Manifest; manifest.Scope != pluginsdk.ScopeTenant || len(manifest.Routes) == 0 || manifest.Routes[0].Prefix != "/" || manifest.Routes[0].Access != pluginsdk.RouteAccessAdmin {
			t.Fatalf("%s manifest = %+v", plugin.Name, manifest)
		}
	}
	if _, err := manager.UITarget(t.Context(), "ui-plugin", pluginsdk.ScopeTenant); err != nil {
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
		if _, err := manager.UITarget(t.Context(), "example", pluginsdk.ScopeTenant); !errors.Is(err, ErrUnavailable) {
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

// A plugin replaced by one of another scope restarts from its new mount,
// and the old mount gets no target.
func TestManagerChecksTheScopeOfARestartedPlugin(t *testing.T) {
	dir := buildPlugins(t)
	manager, logs := startManager(t, dir, time.Millisecond)
	if _, err := manager.UITarget(t.Context(), "example", pluginsdk.ScopePlatform); !errors.Is(err, ErrNotFound) {
		t.Fatalf("UITarget(platform) of a tenant plugin = %v", err)
	}
	if before, err := manager.UITarget(t.Context(), "example", pluginsdk.ScopeTenant); err != nil || len(before.Manifest.Routes) != 1 {
		t.Fatalf("UITarget(tenant) = %+v, %v, want the example route", before, err)
	}
	killPlugin(t, manager, "example")
	buildFixture(t, dir, "example", "./testdata/platform-ui")

	// The first request comes from the new mount: it restarts the plugin.
	var target Target
	deadline := time.Now().Add(10 * time.Second)
	for {
		var err error
		if target, err = manager.UITarget(t.Context(), "example", pluginsdk.ScopePlatform); err == nil {
			break
		}
		if !errors.Is(err, ErrUnavailable) || time.Now().After(deadline) {
			t.Fatalf("UITarget(platform) after the replacement = %v\n%s", err, logs)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if target.Port == 0 || !strings.Contains(logs.String(), "plugin restarted") {
		t.Fatalf("no restart: %+v\n%s", target, logs)
	}
	// The target carries the manifest of the process that serves it.
	if routes := target.Manifest.Routes; len(routes) != 1 || routes[0].Host != pluginsdk.RouteHostBase || target.Manifest.Permissions[0].Key != "console" {
		t.Fatalf("manifest after the restart = %+v, want the replacement's", target.Manifest)
	}
	if _, err := manager.UITarget(t.Context(), "example", pluginsdk.ScopeTenant); !errors.Is(err, ErrNotFound) {
		t.Fatalf("UITarget(tenant) after the restart = %v", err)
	}
	if scope := manager.Plugins()[0].Manifest.Scope; scope != pluginsdk.ScopePlatform {
		t.Fatalf("published scope = %v", scope)
	}
}

// A request of the old scope may restart a replacement of another scope, but
// it gets no target.
func TestManagerRefusesTheRestartingRequestOfAnotherScope(t *testing.T) {
	dir := buildPlugins(t)
	manager, logs := startManager(t, dir, time.Millisecond)
	killPlugin(t, manager, "example")
	buildFixture(t, dir, "example", "./testdata/platform-ui")

	deadline := time.Now().Add(10 * time.Second)
	for {
		_, err := manager.UITarget(t.Context(), "example", pluginsdk.ScopeTenant)
		if errors.Is(err, ErrNotFound) {
			break
		}
		if !errors.Is(err, ErrUnavailable) || time.Now().After(deadline) {
			t.Fatalf("UITarget(tenant) = %v\n%s", err, logs)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !strings.Contains(logs.String(), "plugin restarted") {
		t.Fatalf("the tenant request was refused without restarting the plugin:\n%s", logs)
	}
	if target, err := manager.UITarget(t.Context(), "example", pluginsdk.ScopePlatform); err != nil || target.Port == 0 {
		t.Fatalf("UITarget(platform) = %+v, %v", target, err)
	}
}

// An exited platform plugin stays invisible to the tenant mount: during its
// cooldown it is not found there, and unavailable on its own mount.
func TestManagerHidesAnExitedPluginFromAnotherScope(t *testing.T) {
	dir := buildPlugins(t)
	buildFixture(t, dir, "platform-ui", "./testdata/platform-ui")
	manager, _ := startManager(t, dir, time.Hour)
	killPlugin(t, manager, "platform-ui")
	if _, err := manager.UITarget(t.Context(), "platform-ui", pluginsdk.ScopeTenant); !errors.Is(err, ErrNotFound) {
		t.Fatalf("UITarget(tenant) of an exited platform plugin = %v, want ErrNotFound", err)
	}
	if _, err := manager.UITarget(t.Context(), "platform-ui", pluginsdk.ScopePlatform); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("UITarget(platform) during the cooldown = %v, want ErrUnavailable", err)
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
	before, err := manager.UITarget(t.Context(), "ui-plugin", pluginsdk.ScopeTenant)
	if err != nil {
		t.Fatal(err)
	}
	oldPID := killPlugin(t, manager, "ui-plugin")

	if _, err := manager.UITarget(t.Context(), "ui-plugin", pluginsdk.ScopeTenant); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("UITarget during the cooldown error = %v, want ErrUnavailable", err)
	}
	var after Target
	deadline := time.Now().Add(10 * time.Second)
	for {
		if after, err = manager.UITarget(t.Context(), "ui-plugin", pluginsdk.ScopeTenant); err == nil {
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
	if _, err := manager.UITarget(t.Context(), "ui-plugin", pluginsdk.ScopeTenant); !errors.Is(err, ErrUnavailable) {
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
	if _, err := manager.UITarget(cancelled, "ui-plugin", pluginsdk.ScopeTenant); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("cancelled UITarget error = %v, want ErrUnavailable", err)
	}
	if _, err := manager.UITarget(t.Context(), "ui-plugin", pluginsdk.ScopeTenant); err != nil {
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
	started.Go(func() { _, _ = manager.UITarget(first, "ui-plugin", pluginsdk.ScopeTenant) })
	time.Sleep(20 * time.Millisecond)
	cancel()
	target, err := manager.UITarget(t.Context(), "ui-plugin", pluginsdk.ScopeTenant)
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
	target, err := manager.UITarget(t.Context(), "ui-plugin", pluginsdk.ScopeTenant)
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
		request.Header.Set(pluginsdk.HeaderPermissions, "manage, reports.read")
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if response.StatusCode != want {
			t.Fatalf("token %q: status %d, want %d", token, response.StatusCode, want)
		}
		if want == http.StatusOK && string(body) != "ui-plugin /settings tenant=tenant-1 base=/plugins/ui-plugin/ permissions=manage,reports.read" {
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
			if target, err := manager.UITarget(t.Context(), "ui-plugin", pluginsdk.ScopeTenant); err == nil {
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
	if _, err := manager.UITarget(t.Context(), "ui-plugin", pluginsdk.ScopeTenant); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("UITarget after Shutdown error = %v, want ErrUnavailable", err)
	}
}

// Every process seeds its default grants before it is served: at start, and
// again when a restart brings another manifest. A process whose grants cannot
// be seeded is not served.
func TestManagerSeedsDefaultGrantsBeforeServing(t *testing.T) {
	dir := buildPlugins(t)
	var logs bytes.Buffer
	grants := &fakeGrants{}
	manager := newTestManager(t, dir, &logs)
	manager.options.RestartCooldown = time.Millisecond
	manager.options.Grants = grants
	if err := manager.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(manager.Shutdown)
	if calls := grants.calls("ui-plugin"); len(calls) != 1 || !slices.Equal(calls[0]["reports.read"], []string{pluginsdk.RoleOrganizationMember}) {
		t.Fatalf("ui-plugin grants = %v\n%s", calls, &logs)
	}
	if calls := grants.calls("example"); len(calls) != 1 || !slices.Equal(calls[0]["settings.manage"], []string{pluginsdk.RoleTenantOwner}) {
		t.Fatalf("example grants = %v", calls)
	}

	killPlugin(t, manager, "example")
	buildFixture(t, dir, "example", "./testdata/platform-ui")
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := manager.UITarget(t.Context(), "example", pluginsdk.ScopePlatform); err == nil {
			break
		} else if !errors.Is(err, ErrUnavailable) || time.Now().After(deadline) {
			t.Fatalf("UITarget after the replacement = %v\n%s", err, &logs)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if calls := grants.calls("example"); len(calls) != 2 || !slices.Equal(calls[1]["console"], []string{pluginsdk.RolePlatformAdmin}) {
		t.Fatalf("grants after the restart = %v", calls)
	}

	// A seed that fails leaves the restarted process unserved.
	grants.mu.Lock()
	grants.err = errors.New("database down")
	grants.mu.Unlock()
	killPlugin(t, manager, "ui-plugin")
	deadline = time.Now().Add(10 * time.Second)
	for !strings.Contains(logs.String(), "seed default grants: database down") {
		if _, err := manager.UITarget(t.Context(), "ui-plugin", pluginsdk.ScopeTenant); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("UITarget with a failing seed = %v", err)
		}
		if time.Now().After(deadline) {
			t.Fatalf("no seed failure:\n%s", &logs)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// The lifecycle hooks reach the running plugin of their scope, bounded, and
// OnEnable runs while the Host service still refuses the tenant.
func TestManagerCallsTheLifecycleHooks(t *testing.T) {
	const off, on, bad = "00000000-0000-0000-0000-0000000000a1", "00000000-0000-0000-0000-0000000000a2", "00000000-0000-0000-0000-0000000000a3"
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	buildFixture(t, dir, "hooks", "./testdata/hooks")
	buildFixture(t, dir, "platform-ui", "./testdata/platform-ui")
	hookLog := filepath.Join(t.TempDir(), "hooks.log")
	var logs bytes.Buffer
	manager := New(Options{Dir: dir, StartTimeout: 5 * time.Second, RestartCooldown: time.Hour, Logger: slog.New(slog.NewTextHandler(&logs, nil)),
		Env:         map[string]map[string]string{"hooks": {"HOOK_LOG": hookLog, "FAIL_TENANT": bad}},
		Settings:    &fakeSettings{},
		Activations: &fakeActivations{tenants: map[string]bool{on: true}},
	})
	if err := manager.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(manager.Shutdown)
	ctx := t.Context()
	if err := manager.OnEnable(ctx, "hooks", off); err != nil {
		t.Fatal(err)
	}
	if err := manager.OnEnable(ctx, "hooks", on); err != nil {
		t.Fatal(err)
	}
	if err := manager.OnEnable(ctx, "hooks", bad); err == nil || !strings.Contains(err.Error(), "refused by the fixture") {
		t.Fatalf("failing OnEnable = %v", err)
	}
	if err := manager.OnDisable(ctx, "hooks", on); err != nil {
		t.Fatal(err)
	}
	manager.OnTenantPurge(ctx, off, nil)
	manager.OnTenantPurge(ctx, on, []string{"hooks"})
	for name, err := range map[string]error{
		"OnEnable of a platform plugin":  manager.OnEnable(ctx, "platform-ui", on),
		"OnDisable of an unknown plugin": manager.OnDisable(ctx, "missing", on),
	} {
		if !errors.Is(err, ErrNotFound) {
			t.Errorf("%s = %v, want ErrNotFound", name, err)
		}
	}
	want := "enable " + off + " settings=false\nenable " + on + " settings=true\nenable " + bad + " settings=false\ndisable " + on + "\npurge " + on + "\n"
	if got, _ := os.ReadFile(hookLog); string(got) != want {
		t.Fatalf("hooks called:\n%s\nwant:\n%s", got, want)
	}

	// A plugin that is down is unavailable, never restarted by a hook, and
	// a purge notice goes on without it.
	killPlugin(t, manager, "hooks")
	if err := manager.OnDisable(ctx, "hooks", on); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("OnDisable of an exited plugin = %v", err)
	}
	manager.OnTenantPurge(ctx, on, []string{"hooks"})
	if !strings.Contains(logs.String(), "plugin tenant purge hook failed") {
		t.Fatalf("logs = %s", logs.String())
	}
}

// A platform plugin reaches through a real handshake the tenancy commands it
// declares and no other, as itself; a manager without the tenancy service,
// as in the purge worker, serves none of them after the same refusals.
func TestManagerServesTheDeclaredTenancyCommands(t *testing.T) {
	const tenant = "00000000-0000-0000-0000-0000000000c1"
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	buildFixture(t, dir, "tenancy", "./testdata/tenancy")
	run := func(tenancy Tenancy) string {
		commandLog := filepath.Join(t.TempDir(), "commands.log")
		manager := New(Options{Dir: dir, StartTimeout: 5 * time.Second, RestartCooldown: time.Hour, Logger: slog.New(slog.DiscardHandler),
			Env:       map[string]map[string]string{"tenancy": {"COMMAND_LOG": commandLog, "COMMANDS": "SetTenantLimits,CancelTenantDeletion"}},
			Tenancy:   tenancy,
			Ownership: localOwnership(),
		})
		if err := manager.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		defer manager.Shutdown()
		manager.OnTenantPurge(t.Context(), tenant, nil)
		got, err := os.ReadFile(commandLog)
		if err != nil {
			t.Fatal(err)
		}
		return string(got)
	}
	tenancy := &fakeTenancy{}
	want := "CreateTenant PermissionDenied\nSetTenantStatus PermissionDenied\nScheduleTenantDeletion PermissionDenied\nCancelTenantDeletion OK\nSetTenantLimits OK\n"
	if got := run(tenancy); got != want {
		t.Fatalf("commands:\n%s\nwant:\n%s", got, want)
	}
	tenancy.mu.Lock()
	defer tenancy.mu.Unlock()
	if !slices.Equal(tenancy.calls, []string{"CancelTenantDeletion:" + tenant, "SetTenantLimits:" + tenant}) || tenancy.limit != 3 {
		t.Fatalf("calls = %v, limit = %d", tenancy.calls, tenancy.limit)
	}
	for _, actor := range tenancy.actors {
		if actor.URI != "urn:rag:actor:plugin:tenancy" {
			t.Fatalf("actor = %+v", actor)
		}
	}
	// Without the tenancy service, a call is refused as before, and one that
	// passes the checks is Unimplemented.
	want = "CreateTenant PermissionDenied\nSetTenantStatus PermissionDenied\nScheduleTenantDeletion PermissionDenied\nCancelTenantDeletion Unimplemented\nSetTenantLimits Unimplemented\n"
	if got := run(nil); got != want {
		t.Fatalf("commands without tenancy:\n%s\nwant:\n%s", got, want)
	}
}

// Uninstall starts the named plugin alone, marked, calls its hook and stops
// it.
func TestManagerUninstallsOnePlugin(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	buildFixture(t, dir, "hooks", "./testdata/hooks")
	buildFixture(t, dir, "platform-ui", "./testdata/platform-ui")
	hookLog := filepath.Join(t.TempDir(), "hooks.log")
	var logs bytes.Buffer
	manager := New(Options{Dir: dir, StartTimeout: 5 * time.Second, Logger: slog.New(slog.NewTextHandler(&logs, nil)),
		Env: map[string]map[string]string{"hooks": {"HOOK_LOG": hookLog}}})
	if err := manager.Uninstall(t.Context(), "hooks"); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(hookLog); string(got) != "uninstall lifecycle=uninstall\n" {
		t.Fatalf("hooks called: %q", got)
	}
	if len(manager.Plugins()) != 0 || strings.Contains(logs.String(), "platform-ui") {
		t.Fatalf("uninstall loaded other plugins: %v %s", manager.Plugins(), logs.String())
	}
	for _, name := range []string{"missing", "../hooks", "Hooks"} {
		if err := manager.Uninstall(t.Context(), name); err == nil {
			t.Errorf("Uninstall(%q) succeeded", name)
		}
	}

	// An uninstall records no grant, and a grant store that is down does not
	// hold it back; a plugin without the hook uninstalls.
	grants := &fakeGrants{err: errors.New("down")}
	withGrants := New(Options{Dir: dir, StartTimeout: 5 * time.Second, Logger: slog.New(slog.DiscardHandler), Grants: grants})
	if err := withGrants.Uninstall(t.Context(), "platform-ui"); err != nil {
		t.Fatalf("uninstall of a plugin declaring permissions: %v", err)
	}
	grants.err = nil
	if err := withGrants.Uninstall(t.Context(), "platform-ui"); err != nil || len(grants.seeded) != 0 {
		t.Fatalf("uninstall seeded %v: %v", grants.seeded, err)
	}
}
