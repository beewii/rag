// SPDX-License-Identifier: Apache-2.0

package pluginsdk

import (
	"reflect"
	"testing"

	"github.com/beewii/rag/pkg/pluginsdk/pluginv1"
	"google.golang.org/protobuf/proto"
)

func fullManifest() Manifest {
	return Manifest{
		Scope: ScopePlatform,
		Routes: []Route{
			{Prefix: "/", Host: RouteHostBase, Access: RouteAccessAnonymous, FullDocument: true},
			{Prefix: "/billing", Host: RouteHostBase, Access: RouteAccessAdmin, Permission: "billing.invoices.read"},
		},
		Permissions: []Permission{
			{Key: "billing.invoices.read", DefaultRoles: []string{RolePlatformAdmin}},
			{Key: "billing.invoices.write", DefaultRoles: []string{RolePlatformAdmin}},
		},
		Navigation:        []NavigationEntry{{Label: map[string]string{"en": "Billing", "fr": "Facturation"}, Path: "/billing", Permission: "billing.invoices.read"}},
		Slots:             []Slot{{Name: "tenant.home", Permission: "billing.manage"}},
		EventTypes:        []string{"member.updated.v1", "tenant.created.v1"},
		RedirectOrigins:   []string{"https://pay.example.com"},
		Commands:          []string{"CreateTenant"},
		DataSchemaVersion: 3,
		ExtensionServices: []string{"acme.connector.v1.Connector"},
	}
}

func fullWireDescriptor() *pluginv1.Descriptor {
	return &pluginv1.Descriptor{
		Name:  "billing",
		Scope: pluginv1.Scope_SCOPE_PLATFORM,
		Routes: []*pluginv1.Route{
			{Prefix: "/", Host: pluginv1.RouteHost_ROUTE_HOST_BASE, Access: pluginv1.RouteAccess_ROUTE_ACCESS_ANONYMOUS, FullDocument: true},
			{Prefix: "/billing", Host: pluginv1.RouteHost_ROUTE_HOST_BASE, Access: pluginv1.RouteAccess_ROUTE_ACCESS_ADMIN, Permission: "billing.invoices.read"},
		},
		Permissions: []*pluginv1.Permission{
			{Key: "billing.invoices.read", DefaultRoles: []string{"admin:platform"}},
			{Key: "billing.invoices.write", DefaultRoles: []string{"admin:platform"}},
		},
		Navigation:        []*pluginv1.NavigationEntry{{Label: map[string]string{"en": "Billing", "fr": "Facturation"}, Path: "/billing", Permission: "billing.invoices.read"}},
		Slots:             []*pluginv1.Slot{{Name: "tenant.home", Permission: "billing.manage"}},
		EventTypes:        []string{"member.updated.v1", "tenant.created.v1"},
		RedirectOrigins:   []string{"https://pay.example.com"},
		Commands:          []string{"CreateTenant"},
		DataSchemaVersion: 3,
		ExtensionServices: []string{"acme.connector.v1.Connector"},
	}
}

func TestDescribeCarriesTheWholeManifest(t *testing.T) {
	connector := *echoService
	connector.ServiceName = "acme.connector.v1.Connector"
	client := dispenseSet(t, &GRPCPlugin{Impl: &describingPlugin{descriptor: Descriptor{Name: "billing", Manifest: fullManifest()}}, Extensions: []ExtensionService{{Desc: &connector, Impl: struct{}{}}}})
	descriptor, err := client.Plugin.Describe(t.Context(), &pluginv1.DescribeRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if want := fullWireDescriptor(); !proto.Equal(descriptor, want) {
		t.Fatalf("descriptor = %v, want %v", descriptor, want)
	}
}

// A value the SDK does not define reaches the host unchanged, which refuses
// it, rather than being folded into a valid one.
func TestDescribeKeepsAnUndefinedEnumValue(t *testing.T) {
	client := dispense(t, &describingPlugin{descriptor: Descriptor{Name: "odd", Manifest: Manifest{Scope: 7, Routes: []Route{{Prefix: "/", Host: 9, Access: 11}}}}})
	descriptor, err := client.Plugin.Describe(t.Context(), &pluginv1.DescribeRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if descriptor.GetScope() != 7 || descriptor.GetRoutes()[0].GetHost() != 9 || descriptor.GetRoutes()[0].GetAccess() != 11 {
		t.Fatalf("descriptor = %v", descriptor)
	}
}

func TestManifestFromProtoSharesNoMemory(t *testing.T) {
	wire := fullWireDescriptor()
	manifest := ManifestFromProto(wire)
	if !reflect.DeepEqual(manifest, fullManifest()) {
		t.Fatalf("manifest = %+v, want %+v", manifest, fullManifest())
	}
	wire.Permissions[0].DefaultRoles[0] = "changed"
	wire.Navigation[0].Label["en"] = "changed"
	wire.EventTypes[0] = "changed"
	if !reflect.DeepEqual(manifest, fullManifest()) {
		t.Fatalf("the manifest shares memory with the descriptor: %+v", manifest)
	}
	if got := ManifestFromProto(&pluginv1.Descriptor{}); got.Scope != ScopeTenant {
		t.Fatalf("unspecified scope = %v, want ScopeTenant", got.Scope)
	}
}

func TestManifestCloneSharesNoMemory(t *testing.T) {
	manifest := fullManifest()
	clone := manifest.Clone()
	clone.Routes[0].Prefix = "/changed"
	clone.Permissions[0].DefaultRoles[0] = "changed"
	clone.Navigation[0].Label["en"] = "changed"
	clone.Slots[0].Name = "changed"
	clone.EventTypes[0], clone.RedirectOrigins[0], clone.Commands[0] = "changed", "changed", "changed"
	if !reflect.DeepEqual(manifest, fullManifest()) {
		t.Fatalf("the clone shares memory with the manifest: %+v", manifest)
	}
}
