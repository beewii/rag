//go:build integration

package pluginhost

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/wrapperspb"

	"github.com/beewii/rag/pkg/pluginsdk"
)

const (
	enabledTenant  = "00000000-0000-0000-0000-0000000000e1"
	disabledTenant = "00000000-0000-0000-0000-0000000000e2"
)

// greetings is the port a core context would define for the sample
// extension point: it names the tenant, never the plugin connection.
type greetings interface {
	Greet(ctx context.Context, plugin, tenantID string) (string, error)
}

var errPluginInactive = errors.New("plugin not active for the tenant")

// greeterAdapter implements greetings over the manager, as the adapter of a
// product extension point does: the activation first, on every call, then
// the connection of the process serving the call.
type greeterAdapter struct {
	manager     *Manager
	activations Activations
}

func (a greeterAdapter) Greet(ctx context.Context, plugin, tenantID string) (string, error) {
	active, err := a.activations.Active(ctx, tenantID, plugin)
	if err != nil {
		return "", err
	}
	if !active {
		return "", errPluginInactive
	}
	_, conn, err := a.manager.Extension(ctx, plugin, "sample.greeter.v1.Greeter")
	if err != nil {
		return "", err
	}
	out := &wrapperspb.StringValue{}
	if err := conn.Invoke(ctx, "/sample.greeter.v1.Greeter/Greet", wrapperspb.String(tenantID), out); err != nil {
		return "", err
	}
	return out.GetValue(), nil
}

func startExtensionFixture(t *testing.T, cooldown time.Duration) (*Manager, *fakeActivations, string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	buildFixture(t, dir, "extension", "./testdata/extension")
	eventLog := filepath.Join(t.TempDir(), "events.log")
	activations := &fakeActivations{tenants: map[string]bool{enabledTenant: true}}
	var logs bytes.Buffer
	manager := New(Options{Dir: dir, StartTimeout: 5 * time.Second, RestartCooldown: cooldown, Logger: slog.New(slog.NewTextHandler(&logs, nil)),
		Env:         map[string]map[string]string{"extension": {"EVENT_LOG": eventLog}},
		Activations: activations,
	})
	if err := manager.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(manager.Shutdown)
	if plugins := manager.Plugins(); len(plugins) != 1 {
		t.Fatalf("plugins = %+v\n%s", plugins, logs.String())
	}
	return manager, activations, eventLog
}

// The sample extension service answers per tenant through the port, only
// while the plugin is enabled there, and survives a restart of the process.
func TestManagerServesADeclaredExtensionService(t *testing.T) {
	manager, activations, _ := startExtensionFixture(t, time.Millisecond)
	ctx := t.Context()
	var port greetings = greeterAdapter{manager: manager, activations: activations}

	if got, err := port.Greet(ctx, "extension", enabledTenant); err != nil || got != "hello "+enabledTenant {
		t.Fatalf("Greet(enabled) = %q, %v", got, err)
	}
	if _, err := port.Greet(ctx, "extension", disabledTenant); !errors.Is(err, errPluginInactive) {
		t.Fatalf("Greet(another tenant) = %v", err)
	}
	activations.tenants[enabledTenant] = false
	if _, err := port.Greet(ctx, "extension", enabledTenant); !errors.Is(err, errPluginInactive) {
		t.Fatalf("Greet after disabling = %v", err)
	}
	activations.tenants[enabledTenant] = true

	for name, err := range map[string]error{
		"undeclared service": func() error { _, _, err := manager.Extension(ctx, "extension", "sample.greeter.v1.Other"); return err }(),
		"unknown plugin":     func() error { _, _, err := manager.Extension(ctx, "missing", "sample.greeter.v1.Greeter"); return err }(),
	} {
		if name == "undeclared service" && !errors.Is(err, ErrUndeclared) || name == "unknown plugin" && !errors.Is(err, ErrNotFound) {
			t.Errorf("%s = %v", name, err)
		}
	}

	// An exited process is restarted, and the call reaches its replacement.
	before := killPlugin(t, manager, "extension")
	time.Sleep(5 * time.Millisecond)
	if got, err := port.Greet(ctx, "extension", enabledTenant); err != nil || got != "hello "+enabledTenant {
		t.Fatalf("Greet after a restart = %q, %v", got, err)
	}
	if after := currentPID(manager, "extension"); after == before {
		t.Fatal("the process was not replaced")
	}
}

func TestManagerExtensionOfAnExitedPluginInItsCooldownIsUnavailable(t *testing.T) {
	manager, _, _ := startExtensionFixture(t, time.Hour)
	killPlugin(t, manager, "extension")
	if _, _, err := manager.Extension(t.Context(), "extension", "sample.greeter.v1.Greeter"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("Extension = %v, want ErrUnavailable", err)
	}
}

func TestManagerRunningExtensionRestartsAnExitedPluginBehindTheCall(t *testing.T) {
	manager, _, _ := startExtensionFixture(t, 0)
	live, conn, err := manager.RunningExtension("extension", "sample.greeter.v1.Greeter")
	if err != nil || conn == nil || live.Name != "extension" {
		t.Fatalf("RunningExtension = %+v, %v", live, err)
	}
	if _, _, err := manager.RunningExtension("extension", "sample.greeter.v1.Other"); !errors.Is(err, ErrUndeclared) {
		t.Fatalf("an undeclared service = %v", err)
	}
	if _, _, err := manager.RunningExtension("missing", "sample.greeter.v1.Greeter"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("an unknown plugin = %v", err)
	}
	before := killPlugin(t, manager, "extension")
	if _, _, err := manager.RunningExtension("extension", "sample.greeter.v1.Greeter"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("an exited plugin = %v, want ErrUnavailable", err)
	}
	// The call did not wait for the restart it started.
	deadline := time.Now().Add(30 * time.Second)
	for {
		if _, _, err := manager.RunningExtension("extension", "sample.greeter.v1.Greeter"); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the plugin was not restarted behind the call")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if after := currentPID(manager, "extension"); after == before {
		t.Fatal("the process was not replaced")
	}
}

func TestManagerRunningExtensionKeepsTheRestartCooldown(t *testing.T) {
	manager, _, _ := startExtensionFixture(t, time.Hour)
	before := killPlugin(t, manager, "extension")
	for range 3 {
		if _, _, err := manager.RunningExtension("extension", "sample.greeter.v1.Greeter"); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("an exited plugin = %v, want ErrUnavailable", err)
		}
	}
	// A restart behind the calls would have taken the lock and ended.
	if _, _, err := manager.Extension(t.Context(), "extension", "sample.greeter.v1.Greeter"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("Extension = %v, want ErrUnavailable", err)
	}
	if after := currentPID(manager, "extension"); after != before {
		t.Fatal("the process was restarted within its cooldown")
	}
}

func TestManagerHandsEventsToThePlugin(t *testing.T) {
	manager, _, eventLog := startExtensionFixture(t, time.Millisecond)
	ctx := t.Context()
	subscription, ok := manager.Subscription("extension")
	if !ok || subscription.Platform || len(subscription.EventTypes) != 1 || subscription.EventTypes[0] != "member.updated.v1" {
		t.Fatalf("Subscription = %+v %t", subscription, ok)
	}
	occurred := time.Date(2026, 12, 1, 10, 0, 0, 123456000, time.UTC)
	event := Event{ID: "00000000-0000-0000-0000-0000000000f1", Sequence: 42, Type: "member.updated.v1", TenantID: enabledTenant, ResourceType: "member",
		ResourceKey: []byte(`{"tenant_id":"` + enabledTenant + `","member_id":"m1"}`), ETag: `W/"u-1"`, OccurredAt: occurred}
	if err := manager.HandleEvent(ctx, "extension", pluginsdk.ScopeTenant, event); err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("%s 42 member.updated.v1 %s member %s W/\"u-1\" %d\n", event.ID, enabledTenant, event.ResourceKey, occurred.UnixMicro())
	if got, _ := os.ReadFile(eventLog); string(got) != want {
		t.Fatalf("event received:\n%s\nwant:\n%s", got, want)
	}
	refused := event
	refused.ResourceType = "refused"
	if err := manager.HandleEvent(ctx, "extension", pluginsdk.ScopeTenant, refused); err == nil || !strings.Contains(err.Error(), "refused by the fixture") {
		t.Fatalf("a failing handler = %v", err)
	}
	other := event
	other.Type = "tenant.created.v1"
	if err := manager.HandleEvent(ctx, "extension", pluginsdk.ScopeTenant, other); !errors.Is(err, ErrUndeclared) {
		t.Fatalf("an undeclared type = %v", err)
	}
	// Checked as a platform plugin, the tenant plugin gets nothing.
	if err := manager.HandleEvent(ctx, "extension", pluginsdk.ScopePlatform, event); !errors.Is(err, ErrNotFound) {
		t.Fatalf("another scope = %v", err)
	}
	// Delivery restarts an exited process.
	killPlugin(t, manager, "extension")
	time.Sleep(5 * time.Millisecond)
	if err := manager.HandleEvent(ctx, "extension", pluginsdk.ScopeTenant, event); err != nil {
		t.Fatalf("after a restart = %v", err)
	}
}

func TestManagerRendersDeclaredSlots(t *testing.T) {
	manager, _, _ := startExtensionFixture(t, time.Millisecond)
	ctx := t.Context()
	html, err := manager.RenderSlot(ctx, "extension", SlotRequest{Slot: "tenant.home", TenantID: enabledTenant, UserID: "u1", OrganizationSlug: "main", Locale: "fr", Permissions: []string{"a", "b"}})
	if err != nil || html != `<p class="sample">tenant.home `+enabledTenant+` u1 main fr a,b</p>` {
		t.Fatalf("RenderSlot = %q, %v", html, err)
	}
	if _, err := manager.RenderSlot(ctx, "extension", SlotRequest{Slot: "tenant.other"}); !errors.Is(err, ErrUndeclared) {
		t.Fatalf("an undeclared slot = %v", err)
	}
	// The live process requires widgets.view on the console overview.
	if _, err := manager.RenderSlot(ctx, "extension", SlotRequest{Slot: "tenant.console.overview", Permissions: []string{"a"}}); err == nil || !strings.Contains(err.Error(), "needs permission widgets.view") {
		t.Fatalf("a slot without its permission = %v", err)
	}
	if html, err := manager.RenderSlot(ctx, "extension", SlotRequest{Slot: "tenant.console.overview", Permissions: []string{"widgets.view"}}); err != nil || !strings.Contains(html, "tenant.console.overview") {
		t.Fatalf("a slot with its permission = %q, %v", html, err)
	}
	// A page never waits for a restart.
	killPlugin(t, manager, "extension")
	if _, err := manager.RenderSlot(ctx, "extension", SlotRequest{Slot: "tenant.home"}); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("an exited plugin = %v", err)
	}
}
