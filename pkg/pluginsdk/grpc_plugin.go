// SPDX-License-Identifier: Apache-2.0

package pluginsdk

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/beewii/rag/pkg/pluginsdk/pluginv1"
	"github.com/hashicorp/go-plugin"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Plugin is implemented by a plugin binary and passed to Serve.
type Plugin interface {
	Describe(ctx context.Context) (Descriptor, error)
}

// Descriptor identifies a plugin and declares what it does. Name must equal
// the executable file name.
type Descriptor struct {
	Name        string
	Version     string
	DisplayName string
	Description string
	Manifest    Manifest
}

// HostClientSetter is implemented by a plugin that calls the Host service.
// Initialize hands it the client before the host sends any other request.
type HostClientSetter interface {
	SetHostClient(HostClient)
}

// GRPCPlugin implements plugin.GRPCPlugin. Impl, UI for a plugin that serves
// pages, and Extensions are set in the plugin process only; the host uses
// the zero value.
type GRPCPlugin struct {
	plugin.NetRPCUnsupportedPlugin
	Impl       Plugin
	UI         http.Handler
	Extensions []ExtensionService
}

// ExtensionService is a gRPC service of a product's own protocol the plugin
// serves beside Plugin: Desc is the service description protoc-gen-go-grpc
// generates, such as connectorv1.Connector_ServiceDesc, and Impl its
// implementation. The manifest lists Desc.ServiceName in ExtensionServices.
type ExtensionService struct {
	Desc *grpc.ServiceDesc
	Impl any
}

// reservedServicePrefixes are the packages of the services the plugin
// connection already carries: the SDK's own, go-plugin's and gRPC's.
var reservedServicePrefixes = []string{"pluginsdk.", "plugin.", "grpc."}

// ReservedServiceName reports whether name belongs to a package an
// extension service may not use.
func ReservedServiceName(name string) bool {
	return slices.ContainsFunc(reservedServicePrefixes, func(prefix string) bool { return strings.HasPrefix(name, prefix) })
}

// Client is what the host dispenses: the Plugin service client, the broker
// on which the host serves its Host service to this plugin, and the
// connection a product's host code builds the client of an extension
// service on.
type Client struct {
	Plugin pluginv1.PluginClient
	Broker *plugin.GRPCBroker
	Conn   grpc.ClientConnInterface
}

// Plugins returns the plugin set the host passes to go-plugin.
func Plugins() plugin.PluginSet {
	return plugin.PluginSet{PluginKey: &GRPCPlugin{}}
}

// GRPCServer registers Plugin and the extension services, refusing a
// reserved or repeated name before gRPC would fail on it.
func (p *GRPCPlugin) GRPCServer(broker *plugin.GRPCBroker, server *grpc.Server) error {
	names := make([]string, 0, len(p.Extensions))
	for _, service := range p.Extensions {
		if service.Desc == nil {
			return fmt.Errorf("extension service without a description")
		}
		name := service.Desc.ServiceName
		if ReservedServiceName(name) || slices.Contains(names, name) {
			return fmt.Errorf("extension service %q is reserved or registered twice", name)
		}
		names = append(names, name)
	}
	pluginv1.RegisterPluginServer(server, &pluginServer{impl: p.Impl, ui: p.UI, broker: broker, extensions: names})
	for _, service := range p.Extensions {
		server.RegisterService(service.Desc, service.Impl)
	}
	return nil
}

func (p *GRPCPlugin) GRPCClient(_ context.Context, broker *plugin.GRPCBroker, conn *grpc.ClientConn) (any, error) {
	return &Client{Plugin: pluginv1.NewPluginClient(conn), Broker: broker, Conn: conn}, nil
}

type pluginServer struct {
	pluginv1.UnimplementedPluginServer
	impl   Plugin
	ui     http.Handler
	broker *plugin.GRPCBroker
	// extensions are the names of the extension services registered.
	extensions []string

	mu          sync.Mutex
	initialized bool
}

func (s *pluginServer) Describe(ctx context.Context, _ *pluginv1.DescribeRequest) (*pluginv1.Descriptor, error) {
	descriptor, err := s.impl.Describe(ctx)
	if err != nil {
		return nil, err
	}
	// The host hands a product the extension services the manifest names:
	// a name it lists without serving it, or the reverse, is a mistake of
	// the plugin.
	if !slices.Equal(slices.Sorted(slices.Values(descriptor.Manifest.ExtensionServices)), slices.Sorted(slices.Values(s.extensions))) {
		return nil, status.Errorf(codes.FailedPrecondition, "the manifest lists the extension services %v, the plugin serves %v", descriptor.Manifest.ExtensionServices, s.extensions)
	}
	wire := &pluginv1.Descriptor{
		Name:        descriptor.Name,
		Version:     descriptor.Version,
		DisplayName: descriptor.DisplayName,
		Description: descriptor.Description,
	}
	descriptor.Manifest.toProto(wire)
	return wire, nil
}

// Initialize dials the Host service for a plugin that uses it, then starts
// the UI of a plugin that serves one and reports its port. The connection and
// the UI live as long as the plugin process; the host initializes each process
// once.
func (s *pluginServer) Initialize(_ context.Context, request *pluginv1.InitializeRequest) (*pluginv1.InitializeResponse, error) {
	setter, needsHost := s.impl.(HostClientSetter)
	if !needsHost && s.ui == nil {
		return &pluginv1.InitializeResponse{UiPort: 0}, nil
	}
	if request.GetHostBrokerId() == 0 {
		return nil, status.Error(codes.InvalidArgument, "host broker ID is required")
	}
	if s.ui != nil && request.GetUiToken() == "" {
		return nil, status.Error(codes.InvalidArgument, "UI token is required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.initialized {
		return nil, status.Error(codes.FailedPrecondition, "plugin already initialized")
	}
	conn, err := s.broker.Dial(request.GetHostBrokerId())
	if err != nil {
		return nil, fmt.Errorf("dial host service: %w", err)
	}
	host := newHostClient(conn)
	if needsHost {
		setter.SetHostClient(host)
	}
	var port uint32
	if s.ui != nil {
		if port, err = listenUI(s.ui, request.GetUiToken(), host); err != nil {
			return nil, fmt.Errorf("listen for the UI: %w", err)
		}
	}
	s.initialized = true
	return &pluginv1.InitializeResponse{UiPort: port}, nil
}
