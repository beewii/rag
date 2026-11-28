// SPDX-License-Identifier: Apache-2.0

package pluginsdk

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"

	"github.com/beewii/rag/pkg/pluginsdk/pluginv1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
)

type memoryHost struct {
	pluginv1.UnimplementedHostServer
	config  map[string]string
	secrets map[string]string
	calls   int
}

func (h *memoryHost) GetConfig(_ context.Context, request *pluginv1.GetConfigRequest) (*pluginv1.GetConfigResponse, error) {
	h.calls++
	if request.GetTenantId() == "denied" {
		return nil, status.Error(codes.InvalidArgument, "invalid tenant")
	}
	return &pluginv1.GetConfigResponse{ConfigJson: h.config[request.GetTenantId()]}, nil
}

func (h *memoryHost) SaveConfig(_ context.Context, request *pluginv1.SaveConfigRequest) (*pluginv1.SaveConfigResponse, error) {
	h.calls++
	h.config[request.GetTenantId()] = request.GetConfigJson()
	return &pluginv1.SaveConfigResponse{}, nil
}

func (h *memoryHost) GetSecret(_ context.Context, request *pluginv1.GetSecretRequest) (*pluginv1.GetSecretResponse, error) {
	h.calls++
	value, found := h.secrets[request.GetTenantId()+"/"+request.GetKey()]
	return &pluginv1.GetSecretResponse{Value: value, Found: found}, nil
}

func (h *memoryHost) SetSecret(_ context.Context, request *pluginv1.SetSecretRequest) (*pluginv1.SetSecretResponse, error) {
	h.calls++
	h.secrets[request.GetTenantId()+"/"+request.GetKey()] = request.GetValue()
	return &pluginv1.SetSecretResponse{}, nil
}

func (h *memoryHost) DeleteSecret(_ context.Context, request *pluginv1.DeleteSecretRequest) (*pluginv1.DeleteSecretResponse, error) {
	h.calls++
	delete(h.secrets, request.GetTenantId()+"/"+request.GetKey())
	return &pluginv1.DeleteSecretResponse{}, nil
}

func newMemoryHostClient(t *testing.T) (HostClient, *memoryHost) {
	t.Helper()
	host := &memoryHost{config: map[string]string{}, secrets: map[string]string{}}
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
	return newHostClient(conn), host
}

func TestHostClientConfigRoundTrip(t *testing.T) {
	client, _ := newMemoryHostClient(t)
	ctx := t.Context()
	if config, err := client.GetConfig(ctx, "tenant-1"); err != nil || config != "{}" {
		t.Fatalf("empty config = %q, %v; want {}", config, err)
	}
	if err := client.SaveConfig(ctx, "tenant-1", `{"greeting":"hello"}`); err != nil {
		t.Fatal(err)
	}
	if config, err := client.GetConfig(ctx, "tenant-1"); err != nil || config != `{"greeting":"hello"}` {
		t.Fatalf("config = %q, %v", config, err)
	}
}

func TestHostClientSecretRoundTrip(t *testing.T) {
	client, _ := newMemoryHostClient(t)
	ctx := t.Context()
	if _, found, err := client.GetSecret(ctx, "tenant-1", "token"); err != nil || found {
		t.Fatalf("missing secret found=%v err=%v", found, err)
	}
	if err := client.SetSecret(ctx, "tenant-1", "token", "s3cret"); err != nil {
		t.Fatal(err)
	}
	if value, found, err := client.GetSecret(ctx, "tenant-1", "token"); err != nil || !found || value != "s3cret" {
		t.Fatalf("secret = %q found=%v err=%v", value, found, err)
	}
	if err := client.DeleteSecret(ctx, "tenant-1", "token"); err != nil {
		t.Fatal(err)
	}
	if _, found, err := client.GetSecret(ctx, "tenant-1", "token"); err != nil || found {
		t.Fatalf("deleted secret found=%v err=%v", found, err)
	}
}

func TestHostClientKeepsTheGRPCStatus(t *testing.T) {
	client, _ := newMemoryHostClient(t)
	_, err := client.GetConfig(t.Context(), "denied")
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("error = %v, want InvalidArgument", err)
	}
}

func TestHostClientHonorsCancellation(t *testing.T) {
	client, _ := newMemoryHostClient(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := client.GetConfig(ctx, "tenant-1"); status.Code(err) != codes.Canceled {
		t.Fatalf("error = %v, want Canceled", err)
	}
}

func TestHostClientPayloadLimit(t *testing.T) {
	client, host := newMemoryHostClient(t)
	ctx := t.Context()
	atLimit := strings.Repeat("a", MaxPayloadSize)
	if err := client.SaveConfig(ctx, "tenant-1", atLimit); err != nil {
		t.Fatalf("config at the limit: %v", err)
	}
	if err := client.SetSecret(ctx, "tenant-1", "token", atLimit); err != nil {
		t.Fatalf("secret at the limit: %v", err)
	}
	calls := host.calls
	if err := client.SaveConfig(ctx, "tenant-1", atLimit+"a"); !errors.Is(err, ErrPayloadTooLarge) {
		t.Fatalf("oversized config error = %v", err)
	}
	if err := client.SetSecret(ctx, "tenant-1", "token", atLimit+"a"); !errors.Is(err, ErrPayloadTooLarge) {
		t.Fatalf("oversized secret error = %v", err)
	}
	if host.calls != calls {
		t.Fatal("an oversized payload reached the host")
	}
}

func TestHostClientContext(t *testing.T) {
	if HostClientFromContext(t.Context()) != nil {
		t.Fatal("empty context carries a host client")
	}
	client, _ := newMemoryHostClient(t)
	if HostClientFromContext(ContextWithHostClient(t.Context(), client)) != client {
		t.Fatal("host client not carried by the context")
	}
}
