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
	client := dialHost(t, &hostServer{plugin: "example", settings: settings, secrets: true, logger: slog.New(slog.DiscardHandler)})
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
	client := dialHost(t, &hostServer{plugin: "example", settings: settings, secrets: true, logger: slog.New(slog.DiscardHandler)})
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
	client := dialHost(t, &hostServer{plugin: "example", settings: settings, logger: slog.New(slog.DiscardHandler)})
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
		client := dialHost(t, &hostServer{plugin: "example", settings: &fakeSettings{err: tt.err}, secrets: true, logger: slog.New(slog.DiscardHandler)})
		_, err := client.SaveConfig(t.Context(), &pluginv1.SaveConfigRequest{TenantId: testTenant, ConfigJson: `{}`})
		if status.Code(err) != tt.code {
			t.Fatalf("store error %v: status = %v, want %s", tt.err, err, tt.code)
		}
		if strings.Contains(status.Convert(err).Message(), "password") {
			t.Fatalf("status leaks the store error: %v", err)
		}
	}
}

// The Host RPCs of the contract this host does not serve yet answer
// Unimplemented and never reach the settings store.
func TestHostServerAnswersUnservedCallsUnimplemented(t *testing.T) {
	settings := &fakeSettings{}
	client := dialHost(t, &hostServer{plugin: "example", settings: settings, secrets: true, logger: slog.New(slog.DiscardHandler)})
	ctx := t.Context()
	calls := map[string]func() error{
		"GetInstanceConfig": func() error {
			_, err := client.GetInstanceConfig(ctx, &pluginv1.GetInstanceConfigRequest{})
			return err
		},
		"SaveInstanceConfig": func() error {
			_, err := client.SaveInstanceConfig(ctx, &pluginv1.SaveInstanceConfigRequest{ConfigJson: "{}"})
			return err
		},
		"CreateTenant": func() error { _, err := client.CreateTenant(ctx, &pluginv1.CreateTenantRequest{}); return err },
		"SetTenantLimits": func() error {
			_, err := client.SetTenantLimits(ctx, &pluginv1.SetTenantLimitsRequest{})
			return err
		},
	}
	for name, call := range calls {
		if err := call(); status.Code(err) != codes.Unimplemented {
			t.Errorf("%s error = %v, want Unimplemented", name, err)
		}
	}
	if len(settings.plugins) != 0 {
		t.Fatalf("the store was reached: %v", settings.plugins)
	}
}
