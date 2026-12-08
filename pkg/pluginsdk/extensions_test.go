// SPDX-License-Identifier: Apache-2.0

package pluginsdk

import (
	"context"
	"testing"

	"github.com/beewii/rag/pkg/pluginsdk/pluginv1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

// echoService is an extension service as a product would generate it: one
// unary method over a well-known message.
var echoService = &grpc.ServiceDesc{
	ServiceName: "acme.echo.v1.Echo",
	HandlerType: (*any)(nil),
	Methods: []grpc.MethodDesc{{MethodName: "Echo", Handler: func(_ any, ctx context.Context, decode func(any) error, _ grpc.UnaryServerInterceptor) (any, error) {
		in := &wrapperspb.StringValue{}
		if err := decode(in); err != nil {
			return nil, err
		}
		return wrapperspb.String("echo " + in.GetValue()), nil
	}}},
}

func TestExtensionServicesShareThePluginConnection(t *testing.T) {
	impl := &describingPlugin{descriptor: Descriptor{Name: "connector", Manifest: Manifest{ExtensionServices: []string{"acme.echo.v1.Echo"}}}}
	client := dispenseSet(t, &GRPCPlugin{Impl: impl, Extensions: []ExtensionService{{Desc: echoService, Impl: struct{}{}}}})
	descriptor, err := client.Plugin.Describe(t.Context(), &pluginv1.DescribeRequest{})
	if err != nil || len(descriptor.GetExtensionServices()) != 1 || descriptor.GetExtensionServices()[0] != "acme.echo.v1.Echo" {
		t.Fatalf("descriptor %v, %v", descriptor.GetExtensionServices(), err)
	}
	out := &wrapperspb.StringValue{}
	if err := client.Conn.Invoke(t.Context(), "/acme.echo.v1.Echo/Echo", wrapperspb.String("hello"), out); err != nil || out.GetValue() != "echo hello" {
		t.Fatalf("Echo = %q, %v", out.GetValue(), err)
	}
}

func TestExtensionServicesMatchTheManifest(t *testing.T) {
	// Served but not listed, then listed but not served.
	for _, test := range []struct {
		listed     []string
		extensions []ExtensionService
	}{
		{nil, []ExtensionService{{Desc: echoService, Impl: struct{}{}}}},
		{[]string{"acme.echo.v1.Echo"}, nil},
	} {
		impl := &describingPlugin{descriptor: Descriptor{Name: "connector", Manifest: Manifest{ExtensionServices: test.listed}}}
		client := dispenseSet(t, &GRPCPlugin{Impl: impl, Extensions: test.extensions})
		if _, err := client.Plugin.Describe(t.Context(), &pluginv1.DescribeRequest{}); status.Code(err) != codes.FailedPrecondition {
			t.Fatalf("listed %v: Describe = %v", test.listed, err)
		}
	}
}

func TestExtensionServicesKeepOffTheReservedNames(t *testing.T) {
	for _, name := range []string{"pluginsdk.v1.Plugin", "plugin.GRPCBroker", "grpc.health.v1.Health"} {
		reserved := *echoService
		reserved.ServiceName = name
		if err := (&GRPCPlugin{Extensions: []ExtensionService{{Desc: &reserved, Impl: struct{}{}}}}).GRPCServer(nil, grpc.NewServer()); err == nil {
			t.Fatalf("%s was registered", name)
		}
	}
	if err := (&GRPCPlugin{Extensions: []ExtensionService{{Impl: struct{}{}}}}).GRPCServer(nil, grpc.NewServer()); err == nil {
		t.Fatal("a service without a description was accepted")
	}
	twice := []ExtensionService{{Desc: echoService, Impl: struct{}{}}, {Desc: echoService, Impl: struct{}{}}}
	if err := (&GRPCPlugin{Extensions: twice}).GRPCServer(nil, grpc.NewServer()); err == nil {
		t.Fatal("a service registered twice was accepted")
	}
}
