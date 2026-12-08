// SPDX-License-Identifier: Apache-2.0

package pluginsdk

import (
	"context"
	"errors"
	"fmt"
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

const instanceKey = "\x00instance"

func (h *memoryHost) GetInstanceConfig(context.Context, *pluginv1.GetInstanceConfigRequest) (*pluginv1.GetConfigResponse, error) {
	h.calls++
	return &pluginv1.GetConfigResponse{ConfigJson: h.config[instanceKey]}, nil
}

func (h *memoryHost) SaveInstanceConfig(_ context.Context, request *pluginv1.SaveInstanceConfigRequest) (*pluginv1.SaveConfigResponse, error) {
	h.calls++
	h.config[instanceKey] = request.GetConfigJson()
	return &pluginv1.SaveConfigResponse{}, nil
}

func (h *memoryHost) GetInstanceSecret(_ context.Context, request *pluginv1.GetInstanceSecretRequest) (*pluginv1.GetSecretResponse, error) {
	h.calls++
	value, found := h.secrets[instanceKey+"/"+request.GetKey()]
	return &pluginv1.GetSecretResponse{Value: value, Found: found}, nil
}

func (h *memoryHost) SetInstanceSecret(_ context.Context, request *pluginv1.SetInstanceSecretRequest) (*pluginv1.SetSecretResponse, error) {
	h.calls++
	h.secrets[instanceKey+"/"+request.GetKey()] = request.GetValue()
	return &pluginv1.SetSecretResponse{}, nil
}

func (h *memoryHost) DeleteInstanceSecret(_ context.Context, request *pluginv1.DeleteInstanceSecretRequest) (*pluginv1.DeleteSecretResponse, error) {
	h.calls++
	delete(h.secrets, instanceKey+"/"+request.GetKey())
	return &pluginv1.DeleteSecretResponse{}, nil
}

func (h *memoryHost) CreateTenant(_ context.Context, request *pluginv1.CreateTenantRequest) (*pluginv1.CreateTenantResponse, error) {
	h.calls++
	h.config["created"] = request.GetSlug() + "|" + request.GetName() + "|" + request.GetDomain() + "|" + request.GetOwnerEmail()
	return &pluginv1.CreateTenantResponse{TenantId: "tenant-new"}, nil
}

func (h *memoryHost) SetTenantStatus(_ context.Context, request *pluginv1.SetTenantStatusRequest) (*pluginv1.SetTenantStatusResponse, error) {
	h.calls++
	h.config["status"] = request.GetTenantId() + "|" + request.GetStatus()
	return &pluginv1.SetTenantStatusResponse{}, nil
}

func (h *memoryHost) ScheduleTenantDeletion(_ context.Context, request *pluginv1.ScheduleTenantDeletionRequest) (*pluginv1.ScheduleTenantDeletionResponse, error) {
	h.calls++
	if request.GetTenantId() == "denied" {
		return nil, status.Error(codes.PermissionDenied, "command not declared")
	}
	h.config["deleted"] = request.GetTenantId()
	return &pluginv1.ScheduleTenantDeletionResponse{}, nil
}

func (h *memoryHost) CancelTenantDeletion(_ context.Context, request *pluginv1.CancelTenantDeletionRequest) (*pluginv1.CancelTenantDeletionResponse, error) {
	h.calls++
	h.config["restored"] = request.GetTenantId()
	return &pluginv1.CancelTenantDeletionResponse{}, nil
}

func (h *memoryHost) SetTenantLimits(_ context.Context, request *pluginv1.SetTenantLimitsRequest) (*pluginv1.SetTenantLimitsResponse, error) {
	h.calls++
	h.config["limits"] = fmt.Sprintf("%s|%d", request.GetTenantId(), request.GetMaxActiveMembers())
	return &pluginv1.SetTenantLimitsResponse{}, nil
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

func TestHostClientInstanceSettingsRoundTrip(t *testing.T) {
	client, host := newMemoryHostClient(t)
	ctx := t.Context()
	if config, err := client.GetInstanceConfig(ctx); err != nil || config != "{}" {
		t.Fatalf("default instance config = %q, %v", config, err)
	}
	if err := client.SaveInstanceConfig(ctx, `{"plan":"pro"}`); err != nil {
		t.Fatal(err)
	}
	if config, err := client.GetInstanceConfig(ctx); err != nil || config != `{"plan":"pro"}` {
		t.Fatalf("instance config = %q, %v", config, err)
	}
	if _, found, err := client.GetInstanceSecret(ctx, "token"); err != nil || found {
		t.Fatalf("missing instance secret: found=%v err=%v", found, err)
	}
	if err := client.SetInstanceSecret(ctx, "token", "s3cret"); err != nil {
		t.Fatal(err)
	}
	if value, found, err := client.GetInstanceSecret(ctx, "token"); err != nil || !found || value != "s3cret" {
		t.Fatalf("instance secret = %q %v %v", value, found, err)
	}
	if err := client.DeleteInstanceSecret(ctx, "token"); err != nil {
		t.Fatal(err)
	}
	if _, found, _ := client.GetInstanceSecret(ctx, "token"); found {
		t.Fatal("deleted instance secret is still found")
	}
	calls := host.calls
	big := strings.Repeat("x", MaxPayloadSize+1)
	if err := client.SaveInstanceConfig(ctx, big); !errors.Is(err, ErrPayloadTooLarge) {
		t.Fatalf("oversized instance config: %v", err)
	}
	if err := client.SetInstanceSecret(ctx, "token", big); !errors.Is(err, ErrPayloadTooLarge) {
		t.Fatalf("oversized instance secret: %v", err)
	}
	if host.calls != calls {
		t.Fatal("an oversized payload reached the host")
	}
}

func TestHostClientTenancyCommands(t *testing.T) {
	host, memory := newMemoryHostClient(t)
	client, ok := host.(TenancyCommands)
	if !ok {
		t.Fatal("the host client has no tenancy commands")
	}
	ctx := t.Context()
	id, err := client.CreateTenant(ctx, NewTenant{Slug: "acme", Name: "Acme", Domain: "acme.example.test", OwnerEmail: "owner@acme.example.test"})
	if err != nil || id != "tenant-new" || memory.config["created"] != "acme|Acme|acme.example.test|owner@acme.example.test" {
		t.Fatalf("CreateTenant = %q, %v, %q", id, err, memory.config["created"])
	}
	if err := client.SetTenantStatus(ctx, id, TenantSuspended); err != nil || memory.config["status"] != "tenant-new|suspended" {
		t.Fatalf("SetTenantStatus = %v, %q", err, memory.config["status"])
	}
	if err := client.ScheduleTenantDeletion(ctx, id); err != nil || memory.config["deleted"] != id {
		t.Fatalf("ScheduleTenantDeletion = %v", err)
	}
	if err := client.CancelTenantDeletion(ctx, id); err != nil || memory.config["restored"] != id {
		t.Fatalf("CancelTenantDeletion = %v", err)
	}
	if err := client.SetTenantLimits(ctx, id, 10); err != nil || memory.config["limits"] != "tenant-new|10" {
		t.Fatalf("SetTenantLimits = %v, %q", err, memory.config["limits"])
	}
	if err := client.ScheduleTenantDeletion(ctx, "denied"); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("refused command = %v, want the host's status", err)
	}
}
