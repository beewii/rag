// SPDX-License-Identifier: Apache-2.0

package pluginsdk

import (
	"context"
	"errors"
	"testing"

	"github.com/beewii/rag/pkg/pluginsdk/pluginv1"
	"github.com/hashicorp/go-plugin"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type describingPlugin struct {
	descriptor Descriptor
	err        error
}

func (p *describingPlugin) Describe(context.Context) (Descriptor, error) {
	return p.descriptor, p.err
}

type hostUsingPlugin struct {
	describingPlugin
	host chan HostClient
}

func (p *hostUsingPlugin) SetHostClient(client HostClient) { p.host <- client }

type configHost struct {
	pluginv1.UnimplementedHostServer
}

func (configHost) GetConfig(_ context.Context, request *pluginv1.GetConfigRequest) (*pluginv1.GetConfigResponse, error) {
	return &pluginv1.GetConfigResponse{ConfigJson: `{"tenant":"` + request.GetTenantId() + `"}`}, nil
}

func dispense(t *testing.T, impl Plugin) *Client {
	t.Helper()
	return dispenseSet(t, &GRPCPlugin{Impl: impl})
}

func dispenseSet(t *testing.T, grpcPlugin *GRPCPlugin) *Client {
	t.Helper()
	client, _ := plugin.TestPluginGRPCConn(t, false, plugin.PluginSet{PluginKey: grpcPlugin})
	t.Cleanup(func() { _ = client.Close() })
	raw, err := client.Dispense(PluginKey)
	if err != nil {
		t.Fatal(err)
	}
	return raw.(*Client)
}

func TestDescribeAndInitializeWithoutUI(t *testing.T) {
	want := Descriptor{Name: "example", Version: "1.2.3", DisplayName: "Example", Description: "An example plugin."}
	client := dispense(t, &describingPlugin{descriptor: want})

	descriptor, err := client.Plugin.Describe(t.Context(), &pluginv1.DescribeRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if got := (Descriptor{Name: descriptor.GetName(), Version: descriptor.GetVersion(), DisplayName: descriptor.GetDisplayName(), Description: descriptor.GetDescription()}); got != want {
		t.Fatalf("descriptor = %+v, want %+v", got, want)
	}
	response, err := client.Plugin.Initialize(t.Context(), &pluginv1.InitializeRequest{UiToken: "token"})
	if err != nil {
		t.Fatal(err)
	}
	if response.GetUiPort() != 0 {
		t.Fatalf("ui port = %d, want 0", response.GetUiPort())
	}
}

func TestDescribeReturnsThePluginError(t *testing.T) {
	client := dispense(t, &describingPlugin{err: errors.New("broken")})
	if _, err := client.Plugin.Describe(t.Context(), &pluginv1.DescribeRequest{}); err == nil {
		t.Fatal("Describe error = nil")
	}
}

func TestInitializeHandsTheHostClientToThePlugin(t *testing.T) {
	impl := &hostUsingPlugin{host: make(chan HostClient, 1)}
	client := dispense(t, impl)

	brokerID := client.Broker.NextId()
	go client.Broker.AcceptAndServe(brokerID, func(options []grpc.ServerOption) *grpc.Server {
		server := grpc.NewServer(options...)
		pluginv1.RegisterHostServer(server, configHost{})
		return server
	})
	if _, err := client.Plugin.Initialize(t.Context(), &pluginv1.InitializeRequest{HostBrokerId: brokerID}); err != nil {
		t.Fatal(err)
	}
	host := <-impl.host
	config, err := host.GetConfig(t.Context(), "tenant-1")
	if err != nil {
		t.Fatal(err)
	}
	if config != `{"tenant":"tenant-1"}` {
		t.Fatalf("config = %q", config)
	}
}

func TestInitializeRequiresTheHostBrokerForAHostUsingPlugin(t *testing.T) {
	client := dispense(t, &hostUsingPlugin{host: make(chan HostClient, 1)})
	_, err := client.Plugin.Initialize(t.Context(), &pluginv1.InitializeRequest{})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("Initialize error = %v, want InvalidArgument", err)
	}
}
