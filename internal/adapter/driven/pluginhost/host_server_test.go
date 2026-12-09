package pluginhost

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"strings"
	"sync"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	tenantdomain "github.com/beewii/rag/internal/core/tenancy/domain"
	"github.com/beewii/rag/pkg/pluginsdk"
	"github.com/beewii/rag/pkg/pluginsdk/pluginv1"
)

const testTenant = "a1b2c3d4-0000-4000-8000-00000000000f"

// allActive serves every tenant.
type allActive struct{}

func (allActive) Active(context.Context, string, string) (bool, error) { return true, nil }

// fakeActivations serves the tenants it lists, or fails.
type fakeActivations struct {
	tenants map[string]bool
	err     error
	calls   []string
}

func (f *fakeActivations) Active(_ context.Context, tenantID, plugin string) (bool, error) {
	f.calls = append(f.calls, plugin+"@"+tenantID)
	return f.tenants[tenantID], f.err
}

type fakeSettings struct {
	mu      sync.Mutex
	plugins []string
	err     error
	values  map[string]string
}

func (f *fakeSettings) record(plugin string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.plugins = append(f.plugins, plugin)
	return f.err
}

func (f *fakeSettings) Config(_ context.Context, tenantID, plugin string) (string, error) {
	return `{"tenant":"` + tenantID + `"}`, f.record(plugin)
}

func (f *fakeSettings) SaveConfig(_ context.Context, _, plugin, _ string) error {
	return f.record(plugin)
}

func (f *fakeSettings) Secret(_ context.Context, _, plugin, key string) (string, bool, error) {
	value, found := f.values[key]
	return value, found, f.record(plugin)
}

func (f *fakeSettings) SetSecret(_ context.Context, _, plugin, _, _ string) error {
	return f.record(plugin)
}

func (f *fakeSettings) DeleteSecret(_ context.Context, _, plugin, _ string) error {
	return f.record(plugin)
}

func (f *fakeSettings) InstanceConfig(_ context.Context, plugin string) (string, error) {
	return `{"instance":true}`, f.record(plugin)
}

func (f *fakeSettings) SaveInstanceConfig(_ context.Context, plugin, _ string) error {
	return f.record(plugin)
}

func (f *fakeSettings) InstanceSecret(_ context.Context, plugin, key string) (string, bool, error) {
	value, found := f.values["instance/"+key]
	return value, found, f.record(plugin)
}

func (f *fakeSettings) SetInstanceSecret(_ context.Context, plugin, _, _ string) error {
	return f.record(plugin)
}

func (f *fakeSettings) DeleteInstanceSecret(_ context.Context, plugin, _ string) error {
	return f.record(plugin)
}

func dialHost(t *testing.T, host *hostServer) pluginv1.HostClient {
	t.Helper()
	listener := bufconn.Listen(1 << 20)
	server := grpc.NewServer()
	pluginv1.RegisterHostServer(server, host)
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	conn, err := grpc.NewClient("passthrough:///bufconn",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return listener.DialContext(ctx) }),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return pluginv1.NewHostClient(conn)
}

func TestHostServerBindsEveryCallToItsPlugin(t *testing.T) {
	settings := &fakeSettings{values: map[string]string{"token": "s3cret"}}
	client := dialHost(t, &hostServer{plugin: "example", settings: settings, secrets: true, activations: allActive{}, logger: slog.New(slog.DiscardHandler)})
	ctx := t.Context()
	if response, err := client.GetConfig(ctx, &pluginv1.GetConfigRequest{TenantId: testTenant}); err != nil || response.GetConfigJson() != `{"tenant":"`+testTenant+`"}` {
		t.Fatalf("GetConfig = %v, %v", response, err)
	}
	if _, err := client.SaveConfig(ctx, &pluginv1.SaveConfigRequest{TenantId: testTenant, ConfigJson: ` {"greeting":"hi"}`}); err != nil {
		t.Fatal(err)
	}
	if response, err := client.GetSecret(ctx, &pluginv1.GetSecretRequest{TenantId: testTenant, Key: "token"}); err != nil || !response.GetFound() || response.GetValue() != "s3cret" {
		t.Fatalf("GetSecret = %v, %v", response, err)
	}
	if _, err := client.SetSecret(ctx, &pluginv1.SetSecretRequest{TenantId: testTenant, Key: "api.key-2", Value: "v"}); err != nil {
		t.Fatal(err)
	}
	if _, err := client.DeleteSecret(ctx, &pluginv1.DeleteSecretRequest{TenantId: testTenant, Key: "token"}); err != nil {
		t.Fatal(err)
	}
	if len(settings.plugins) != 5 {
		t.Fatalf("store calls = %v", settings.plugins)
	}
	for _, plugin := range settings.plugins {
		if plugin != "example" {
			t.Fatalf("store called for plugin %q, want the connection's plugin", plugin)
		}
	}
}

func TestHostServerValidatesBeforeTheStore(t *testing.T) {
	settings := &fakeSettings{}
	client := dialHost(t, &hostServer{plugin: "example", settings: settings, secrets: true, activations: allActive{}, logger: slog.New(slog.DiscardHandler)})
	ctx := t.Context()
	oversized := strings.Repeat("a", pluginsdk.MaxPayloadSize+1)
	for name, call := range map[string]func() error{
		"uppercase tenant": func() error {
			_, err := client.GetConfig(ctx, &pluginv1.GetConfigRequest{TenantId: strings.ToUpper(testTenant)})
			return err
		},
		"invalid tenant": func() error {
			_, err := client.GetConfig(ctx, &pluginv1.GetConfigRequest{TenantId: "tenant-1"})
			return err
		},
		"config array": func() error {
			_, err := client.SaveConfig(ctx, &pluginv1.SaveConfigRequest{TenantId: testTenant, ConfigJson: `["a"]`})
			return err
		},
		"config not JSON": func() error {
			_, err := client.SaveConfig(ctx, &pluginv1.SaveConfigRequest{TenantId: testTenant, ConfigJson: `{"a":`})
			return err
		},
		"config oversized": func() error {
			_, err := client.SaveConfig(ctx, &pluginv1.SaveConfigRequest{TenantId: testTenant, ConfigJson: `{"a":"` + oversized + `"}`})
			return err
		},
		"secret key format": func() error {
			_, err := client.GetSecret(ctx, &pluginv1.GetSecretRequest{TenantId: testTenant, Key: "Token"})
			return err
		},
		"secret key empty": func() error {
			_, err := client.DeleteSecret(ctx, &pluginv1.DeleteSecretRequest{TenantId: testTenant})
			return err
		},
		"secret oversized": func() error {
			_, err := client.SetSecret(ctx, &pluginv1.SetSecretRequest{TenantId: testTenant, Key: "token", Value: oversized})
			return err
		},
	} {
		if err := call(); status.Code(err) != codes.InvalidArgument {
			t.Errorf("%s: error = %v, want InvalidArgument", name, err)
		}
	}
	if len(settings.plugins) != 0 {
		t.Fatalf("an invalid request reached the store: %v", settings.plugins)
	}
}

func TestHostServerRefusesSecretsWithoutAKey(t *testing.T) {
	settings := &fakeSettings{}
	client := dialHost(t, &hostServer{plugin: "example", settings: settings, activations: allActive{}, logger: slog.New(slog.DiscardHandler)})
	_, err := client.SetSecret(t.Context(), &pluginv1.SetSecretRequest{TenantId: testTenant, Key: "token", Value: "v"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("error = %v, want FailedPrecondition", err)
	}
	if _, err := client.GetConfig(t.Context(), &pluginv1.GetConfigRequest{TenantId: testTenant}); err != nil {
		t.Fatalf("config refused without a secret key: %v", err)
	}
}

func TestHostServerMapsStoreErrors(t *testing.T) {
	for _, tt := range []struct {
		err  error
		code codes.Code
	}{
		{err: tenantdomain.ErrNotFound, code: codes.NotFound},
		{err: tenantdomain.ErrDeleted, code: codes.FailedPrecondition},
		{err: &tenantdomain.ValidationError{Field: "config", Message: "exceeds 64 KiB once stored"}, code: codes.InvalidArgument},
		{err: errors.New("connection refused to postgres://user:password@db"), code: codes.Internal},
	} {
		client := dialHost(t, &hostServer{plugin: "example", settings: &fakeSettings{err: tt.err}, secrets: true, activations: allActive{}, logger: slog.New(slog.DiscardHandler)})
		_, err := client.SaveConfig(t.Context(), &pluginv1.SaveConfigRequest{TenantId: testTenant, ConfigJson: `{}`})
		if status.Code(err) != tt.code {
			t.Fatalf("store error %v: status = %v, want %s", tt.err, err, tt.code)
		}
		if strings.Contains(status.Convert(err).Message(), "password") {
			t.Fatalf("status leaks the store error: %v", err)
		}
	}
}

func TestHostServerBindsInstanceCallsToItsPlugin(t *testing.T) {
	settings := &fakeSettings{values: map[string]string{"instance/token": "s3cret"}}
	for _, plugin := range []string{"billing", "other"} {
		client := dialHost(t, &hostServer{plugin: plugin, settings: settings, secrets: true, activations: allActive{}, logger: slog.New(slog.DiscardHandler)})
		ctx := t.Context()
		if response, err := client.GetInstanceConfig(ctx, &pluginv1.GetInstanceConfigRequest{}); err != nil || response.GetConfigJson() != `{"instance":true}` {
			t.Fatalf("GetInstanceConfig = %v, %v", response, err)
		}
		if _, err := client.SaveInstanceConfig(ctx, &pluginv1.SaveInstanceConfigRequest{ConfigJson: `{"plan":"pro"}`}); err != nil {
			t.Fatal(err)
		}
		if response, err := client.GetInstanceSecret(ctx, &pluginv1.GetInstanceSecretRequest{Key: "token"}); err != nil || !response.GetFound() || response.GetValue() != "s3cret" {
			t.Fatalf("GetInstanceSecret = %v, %v", response, err)
		}
		if _, err := client.SetInstanceSecret(ctx, &pluginv1.SetInstanceSecretRequest{Key: "api.key-2", Value: "v"}); err != nil {
			t.Fatal(err)
		}
		if _, err := client.DeleteInstanceSecret(ctx, &pluginv1.DeleteInstanceSecretRequest{Key: "token"}); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{"billing", "billing", "billing", "billing", "billing", "other", "other", "other", "other", "other"}
	if strings.Join(settings.plugins, ",") != strings.Join(want, ",") {
		t.Fatalf("store calls = %v, want each connection's plugin", settings.plugins)
	}
}

func TestHostServerValidatesInstanceCallsBeforeTheStore(t *testing.T) {
	settings := &fakeSettings{}
	client := dialHost(t, &hostServer{plugin: "billing", settings: settings, secrets: true, activations: allActive{}, logger: slog.New(slog.DiscardHandler)})
	ctx := t.Context()
	oversized := strings.Repeat("a", pluginsdk.MaxPayloadSize+1)
	for name, call := range map[string]func() error{
		"config array": func() error {
			_, err := client.SaveInstanceConfig(ctx, &pluginv1.SaveInstanceConfigRequest{ConfigJson: `["a"]`})
			return err
		},
		"config oversized": func() error {
			_, err := client.SaveInstanceConfig(ctx, &pluginv1.SaveInstanceConfigRequest{ConfigJson: `{"a":"` + oversized + `"}`})
			return err
		},
		"secret key format": func() error {
			_, err := client.GetInstanceSecret(ctx, &pluginv1.GetInstanceSecretRequest{Key: "Token"})
			return err
		},
		"secret key empty": func() error {
			_, err := client.DeleteInstanceSecret(ctx, &pluginv1.DeleteInstanceSecretRequest{})
			return err
		},
		"secret oversized": func() error {
			_, err := client.SetInstanceSecret(ctx, &pluginv1.SetInstanceSecretRequest{Key: "token", Value: oversized})
			return err
		},
	} {
		if err := call(); status.Code(err) != codes.InvalidArgument {
			t.Errorf("%s: error = %v, want InvalidArgument", name, err)
		}
	}
	if len(settings.plugins) != 0 {
		t.Fatalf("an invalid request reached the store: %v", settings.plugins)
	}
	disabled := dialHost(t, &hostServer{plugin: "billing", settings: settings, activations: allActive{}, logger: slog.New(slog.DiscardHandler)})
	if _, err := disabled.SetInstanceSecret(ctx, &pluginv1.SetInstanceSecretRequest{Key: "token", Value: "v"}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("instance secret without a key: %v", err)
	}
	if _, err := disabled.GetInstanceConfig(ctx, &pluginv1.GetInstanceConfigRequest{}); err != nil {
		t.Fatalf("instance config refused without a secret key: %v", err)
	}
}

// A host without the tenancy service, as in the purge worker, answers the
// tenancy commands Unimplemented, even to a platform plugin that declares
// them.
func TestHostServerWithoutTenancyAnswersCommandsUnimplemented(t *testing.T) {
	client := dialHost(t, &hostServer{plugin: "example", scope: pluginsdk.ScopePlatform, commands: map[string]bool{"CreateTenant": true}, ownership: localOwnership(), logger: slog.New(slog.DiscardHandler)})
	if _, err := client.CreateTenant(t.Context(), &pluginv1.CreateTenantRequest{}); status.Code(err) != codes.Unimplemented {
		t.Fatalf("error = %v, want Unimplemented", err)
	}
	// A managed serve has no tenancy service either: its refusals still
	// come first, in the documented order.
	for name, server := range map[string]*hostServer{
		"tenant plugin":      {plugin: "example", scope: pluginsdk.ScopeTenant, commands: map[string]bool{"CreateTenant": true}, ownership: localOwnership()},
		"undeclared":         {plugin: "example", scope: pluginsdk.ScopePlatform, commands: map[string]bool{}, ownership: localOwnership()},
		"control-plane owns": {plugin: "example", scope: pluginsdk.ScopePlatform, commands: map[string]bool{"CreateTenant": true}, ownership: map[string]string{"tenant": "control_plane"}},
	} {
		server.logger = slog.New(slog.DiscardHandler)
		want := codes.PermissionDenied
		if name == "control-plane owns" {
			want = codes.FailedPrecondition
		}
		if _, err := dialHost(t, server).CreateTenant(t.Context(), &pluginv1.CreateTenantRequest{}); status.Code(err) != want {
			t.Errorf("%s error = %v, want %v", name, err, want)
		}
	}
}

// A tenant plugin reaches the settings of the tenants it serves only, read
// on every call; a platform plugin those of every tenant. Instance calls are
// never gated.
func TestHostServerServesATenantPluginItsActiveTenantsOnly(t *testing.T) {
	const active, inactive = "00000000-0000-0000-0000-0000000000a1", "00000000-0000-0000-0000-0000000000b2"
	calls := func(client pluginv1.HostClient, tenant string) map[string]func() error {
		ctx := t.Context()
		return map[string]func() error{
			"GetConfig": func() error {
				_, err := client.GetConfig(ctx, &pluginv1.GetConfigRequest{TenantId: tenant})
				return err
			},
			"SaveConfig": func() error {
				_, err := client.SaveConfig(ctx, &pluginv1.SaveConfigRequest{TenantId: tenant, ConfigJson: `{}`})
				return err
			},
			"GetSecret": func() error {
				_, err := client.GetSecret(ctx, &pluginv1.GetSecretRequest{TenantId: tenant, Key: "token"})
				return err
			},
			"SetSecret": func() error {
				_, err := client.SetSecret(ctx, &pluginv1.SetSecretRequest{TenantId: tenant, Key: "token", Value: "v"})
				return err
			},
			"DeleteSecret": func() error {
				_, err := client.DeleteSecret(ctx, &pluginv1.DeleteSecretRequest{TenantId: tenant, Key: "token"})
				return err
			},
		}
	}
	settings := &fakeSettings{}
	activations := &fakeActivations{tenants: map[string]bool{active: true}}
	tenantPlugin := dialHost(t, &hostServer{plugin: "billing", scope: pluginsdk.ScopeTenant, settings: settings, secrets: true, activations: activations, logger: slog.New(slog.DiscardHandler)})
	for name, call := range calls(tenantPlugin, inactive) {
		if err := call(); status.Code(err) != codes.FailedPrecondition {
			t.Errorf("%s for an inactive tenant: %v", name, err)
		}
	}
	if len(settings.plugins) != 0 {
		t.Fatalf("a call for an inactive tenant reached the store: %v", settings.plugins)
	}
	for name, call := range calls(tenantPlugin, active) {
		if err := call(); err != nil {
			t.Errorf("%s for an active tenant: %v", name, err)
		}
	}
	if len(activations.calls) != 10 || activations.calls[0] != "billing@"+inactive {
		t.Fatalf("activation reads = %v, want one per call for the plugin", activations.calls)
	}
	if _, err := tenantPlugin.GetInstanceConfig(t.Context(), &pluginv1.GetInstanceConfigRequest{}); err != nil {
		t.Fatalf("an instance call is gated: %v", err)
	}

	// A failed read refuses the call; so does a host without activations.
	failing := dialHost(t, &hostServer{plugin: "billing", settings: settings, secrets: true, activations: &fakeActivations{err: errors.New("down")}, logger: slog.New(slog.DiscardHandler)})
	if _, err := failing.GetConfig(t.Context(), &pluginv1.GetConfigRequest{TenantId: active}); status.Code(err) != codes.Unavailable {
		t.Fatalf("failed activation read: %v", err)
	}
	unwired := dialHost(t, &hostServer{plugin: "billing", settings: settings, secrets: true, logger: slog.New(slog.DiscardHandler)})
	if _, err := unwired.GetConfig(t.Context(), &pluginv1.GetConfigRequest{TenantId: active}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("host without activations: %v", err)
	}

	platformPlugin := dialHost(t, &hostServer{plugin: "portal", scope: pluginsdk.ScopePlatform, settings: settings, secrets: true, logger: slog.New(slog.DiscardHandler)})
	for name, call := range calls(platformPlugin, inactive) {
		if err := call(); err != nil {
			t.Errorf("%s of a platform plugin: %v", name, err)
		}
	}
}
