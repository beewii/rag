package pluginhost

import (
	"strings"
	"testing"

	"google.golang.org/protobuf/encoding/protowire"

	"github.com/beewii/rag/pkg/pluginsdk"
	"github.com/beewii/rag/pkg/pluginsdk/pluginv1"
)

const (
	tenantScope   = pluginv1.Scope_SCOPE_TENANT
	platformScope = pluginv1.Scope_SCOPE_PLATFORM
	baseHost      = pluginv1.RouteHost_ROUTE_HOST_BASE
	tenantHost    = pluginv1.RouteHost_ROUTE_HOST_TENANT
	adminAccess   = pluginv1.RouteAccess_ROUTE_ACCESS_ADMIN
)

// route names the manage permission on a member or administration route,
// which must name one; withManage declares it.
func route(prefix string, host pluginv1.RouteHost, access pluginv1.RouteAccess) *pluginv1.Route {
	declared := &pluginv1.Route{Prefix: prefix, Host: host, Access: access}
	if access == pluginv1.RouteAccess_ROUTE_ACCESS_MEMBER || access == adminAccess {
		declared.Permission = "manage"
	}
	return declared
}

// withManage declares the manage permission route gives member and
// administration routes.
func withManage(descriptor *pluginv1.Descriptor) *pluginv1.Descriptor {
	for _, permission := range descriptor.GetPermissions() {
		if permission.GetKey() == "manage" {
			return descriptor
		}
	}
	descriptor.Permissions = append(descriptor.Permissions, &pluginv1.Permission{Key: "manage"})
	return descriptor
}

func TestValidateManifest(t *testing.T) {
	for name, test := range map[string]struct {
		descriptor *pluginv1.Descriptor
		// want is empty for an accepted manifest, else part of the error.
		want string
	}{
		"identity only":         {&pluginv1.Descriptor{}, ""},
		"tenant scope":          {&pluginv1.Descriptor{Scope: tenantScope}, ""},
		"platform scope":        {&pluginv1.Descriptor{Scope: platformScope}, ""},
		"undefined scope":       {&pluginv1.Descriptor{Scope: 3}, "scope: undefined value 3"},
		"every host and access": {&pluginv1.Descriptor{Scope: platformScope, Routes: []*pluginv1.Route{route("/", baseHost, 1), route("/a", baseHost, 2), route("/b", tenantHost, 3), route("/c", tenantHost, 4)}}, ""},
		"unspecified host":      {&pluginv1.Descriptor{Routes: []*pluginv1.Route{route("/a", 0, adminAccess)}}, "routes[0].host: undefined value 0"},
		"undefined host":        {&pluginv1.Descriptor{Routes: []*pluginv1.Route{route("/a", 3, adminAccess)}}, "routes[0].host: undefined value 3"},
		"unspecified access":    {&pluginv1.Descriptor{Routes: []*pluginv1.Route{route("/a", tenantHost, 0)}}, "routes[0].access: undefined value 0"},
		"undefined access":      {&pluginv1.Descriptor{Routes: []*pluginv1.Route{route("/a", tenantHost, 5)}}, "routes[0].access: undefined value 5"},
		"tenant base route":     {&pluginv1.Descriptor{Routes: []*pluginv1.Route{route("/a", baseHost, adminAccess)}}, "a tenant plugin serves anonymous routes only on the base host"},
		"tenant base public":    {&pluginv1.Descriptor{Routes: []*pluginv1.Route{route("/a", baseHost, 1)}}, ""},
		"tenant command":        {&pluginv1.Descriptor{Commands: []string{"CreateTenant"}}, "a tenant plugin calls no Host command"},
		"platform command":      {&pluginv1.Descriptor{Scope: platformScope, Commands: []string{"CreateTenant", "SetTenantStatus"}}, ""},
		"malformed command":     {&pluginv1.Descriptor{Scope: platformScope, Commands: []string{"create_tenant"}}, "commands[0]"},
		"duplicate route":       {&pluginv1.Descriptor{Routes: []*pluginv1.Route{route("/a", tenantHost, adminAccess), route("/a", tenantHost, 3)}}, "declared twice"},
		"same prefix per host":  {&pluginv1.Descriptor{Scope: platformScope, Routes: []*pluginv1.Route{route("/a", tenantHost, adminAccess), route("/a", baseHost, 1)}}, ""},
		"permissions":           {&pluginv1.Descriptor{Permissions: []*pluginv1.Permission{{Key: "invoices.read", DefaultRoles: []string{"tenant:owner", "admin:platform"}}, {Key: "export"}}}, ""},
		"malformed permission":  {&pluginv1.Descriptor{Permissions: []*pluginv1.Permission{{Key: "Invoices.Read"}}}, "permissions[0].key"},
		"duplicate permission":  {&pluginv1.Descriptor{Permissions: []*pluginv1.Permission{{Key: "export"}, {Key: "export"}}}, "permissions[1].key"},
		"longest permission":    {&pluginv1.Descriptor{Permissions: []*pluginv1.Permission{{Key: strings.Repeat("a", 200)}}}, ""},
		"permission too long":   {&pluginv1.Descriptor{Permissions: []*pluginv1.Permission{{Key: strings.Repeat("a", 201)}}}, "permissions[0].key: longer than 200 characters"},
		"malformed role":        {&pluginv1.Descriptor{Permissions: []*pluginv1.Permission{{Key: "export", DefaultRoles: []string{"Owner"}}}}, "permissions[0].default_roles[0]"},
		"unknown role":          {&pluginv1.Descriptor{Permissions: []*pluginv1.Permission{{Key: "export", DefaultRoles: []string{"tenant:superuser"}}}}, "permissions[0].default_roles[0]: \"tenant:superuser\" is not a role the host grants"},
		"unqualified role":      {&pluginv1.Descriptor{Permissions: []*pluginv1.Permission{{Key: "export", DefaultRoles: []string{"owner"}}}}, "permissions[0].default_roles[0]"},
		"navigation":            {&pluginv1.Descriptor{Routes: []*pluginv1.Route{route("/billing", tenantHost, adminAccess)}, Permissions: []*pluginv1.Permission{{Key: "read"}}, Navigation: []*pluginv1.NavigationEntry{{Label: map[string]string{"en": "Billing", "pt-BR": "Cobrança"}, Path: "/billing/invoices", Permission: "read"}}}, ""},
		"navigation at route":   {&pluginv1.Descriptor{Routes: []*pluginv1.Route{route("/billing", tenantHost, adminAccess)}, Navigation: []*pluginv1.NavigationEntry{{Label: map[string]string{"en": "Billing"}, Path: "/billing"}}}, ""},
		"navigation sibling":    {&pluginv1.Descriptor{Routes: []*pluginv1.Route{route("/billing", tenantHost, adminAccess)}, Navigation: []*pluginv1.NavigationEntry{{Label: map[string]string{"en": "Billing"}, Path: "/billings"}}}, "navigation[0].path"},
		"navigation no route":   {&pluginv1.Descriptor{Navigation: []*pluginv1.NavigationEntry{{Label: map[string]string{"en": "Billing"}, Path: "/billing"}}}, "navigation[0].path"},
		"navigation no en":      {&pluginv1.Descriptor{Routes: []*pluginv1.Route{route("/b", tenantHost, adminAccess)}, Navigation: []*pluginv1.NavigationEntry{{Label: map[string]string{"fr": "Facturation"}, Path: "/b"}}}, "an en label is required"},
		"navigation bad tag":    {&pluginv1.Descriptor{Routes: []*pluginv1.Route{route("/b", tenantHost, adminAccess)}, Navigation: []*pluginv1.NavigationEntry{{Label: map[string]string{"en": "B", "fr_FR": "B"}, Path: "/b"}}}, "navigation[0].label"},
		"navigation empty text": {&pluginv1.Descriptor{Routes: []*pluginv1.Route{route("/b", tenantHost, adminAccess)}, Navigation: []*pluginv1.NavigationEntry{{Label: map[string]string{"en": "B", "fr": ""}, Path: "/b"}}}, "navigation[0].label"},
		"navigation permission": {&pluginv1.Descriptor{Routes: []*pluginv1.Route{route("/b", tenantHost, adminAccess)}, Navigation: []*pluginv1.NavigationEntry{{Label: map[string]string{"en": "B"}, Path: "/b", Permission: "missing"}}}, "navigation[0].permission"},
		"slots":                 {&pluginv1.Descriptor{Slots: []*pluginv1.Slot{{Name: "tenant.home"}, {Name: "admin.overview"}}}, ""},
		"malformed slot":        {&pluginv1.Descriptor{Slots: []*pluginv1.Slot{{Name: "Tenant Home"}}}, "slots[0].name"},
		"duplicate slot":        {&pluginv1.Descriptor{Slots: []*pluginv1.Slot{{Name: "tenant.home"}, {Name: "tenant.home"}}}, "slots[1].name"},
		"route permission":      {&pluginv1.Descriptor{Routes: []*pluginv1.Route{{Prefix: "/b", Host: tenantHost, Access: adminAccess, Permission: "read"}}, Permissions: []*pluginv1.Permission{{Key: "read"}}}, ""},
		"route undeclared":      {&pluginv1.Descriptor{Routes: []*pluginv1.Route{{Prefix: "/b", Host: tenantHost, Access: adminAccess, Permission: "missing"}}}, "routes[0].permission"},
		"slot permission":       {&pluginv1.Descriptor{Slots: []*pluginv1.Slot{{Name: "tenant.home", Permission: "read"}}, Permissions: []*pluginv1.Permission{{Key: "read"}}}, ""},
		"slot undeclared":       {&pluginv1.Descriptor{Slots: []*pluginv1.Slot{{Name: "tenant.home", Permission: "missing"}}}, "slots[0].permission"},
		"admin no permission":   {&pluginv1.Descriptor{Routes: []*pluginv1.Route{{Prefix: "/", Host: tenantHost, Access: adminAccess}}}, "routes[0].permission: administration routes name a declared permission"},
		"member no permission":  {&pluginv1.Descriptor{Routes: []*pluginv1.Route{{Prefix: "/", Host: tenantHost, Access: pluginv1.RouteAccess_ROUTE_ACCESS_MEMBER}}}, "routes[0].permission: member routes"},
		"principal optional":    {&pluginv1.Descriptor{Scope: platformScope, Routes: []*pluginv1.Route{{Prefix: "/", Host: baseHost, Access: pluginv1.RouteAccess_ROUTE_ACCESS_PRINCIPAL}, {Prefix: "/x", Host: baseHost, Access: pluginv1.RouteAccess_ROUTE_ACCESS_PRINCIPAL, Permission: "manage"}}}, ""},
		"anonymous permission":  {&pluginv1.Descriptor{Routes: []*pluginv1.Route{{Prefix: "/", Host: tenantHost, Access: pluginv1.RouteAccess_ROUTE_ACCESS_ANONYMOUS, Permission: "manage"}}}, "routes[0].permission: an anonymous route names no permission"},
	} {
		t.Run(name, func(t *testing.T) {
			assertValidation(t, validateManifest(withManage(test.descriptor)), test.want)
		})
	}
}

func TestValidateManifestRoutePrefixes(t *testing.T) {
	for _, prefix := range []string{"/", "/settings", "/a-1/b2", "/privacy-policy"} {
		assertValidation(t, validateManifest(withManage(&pluginv1.Descriptor{Routes: []*pluginv1.Route{route(prefix, tenantHost, adminAccess)}})), "")
	}
	for _, prefix := range []string{"", "relative", "/a/./b", "/a/../b", "/..", "/.", "/a.b", "/%2e", "/A", "/a_b", "/a?x", "/a#x", "/a//b", "/a/", "//", "/a b", "/é"} {
		assertValidation(t, validateManifest(&pluginv1.Descriptor{Routes: []*pluginv1.Route{route(prefix, tenantHost, adminAccess)}}), "routes[0].prefix")
	}
}

func TestValidateManifestRedirectOrigins(t *testing.T) {
	for _, origin := range []string{"https://example.com", "https://pay.example.com:8443", "https://xn--bcher-kva.example", "https://a1.example.com"} {
		assertValidation(t, validateManifest(&pluginv1.Descriptor{RedirectOrigins: []string{origin}}), "")
	}
	for _, origin := range []string{"", "http://example.com", "example.com", "https://", "https://u:p@example.com", "https://example.com:99999", "https://example.com:0", "https://example.com:0443", "https://example.com:+443", "https://example.com:", "https://example.com/", "https://example.com/path", "https://example.com?", "https://example.com?a=b", "https://example.com#", "HTTPS://example.com", "https://exa mple.com", "https://[::1]:8443", "https://127.0.0.1", "https://1.2.3.4:8443", "https://0x7f.1", "https://2130706433", "https://example.123", "https://Example.com", "https://*.example.com", "https://-a.example.com", "https://a..example.com"} {
		assertValidation(t, validateManifest(&pluginv1.Descriptor{RedirectOrigins: []string{origin}}), "redirect_origins[0]")
	}
}

func TestValidateManifestExtensionServices(t *testing.T) {
	for _, names := range [][]string{{"acme.billing.v1.Invoices"}, {"acme.v1.A", "acme.v1.B"}, {"a_b.C"}} {
		assertValidation(t, validateManifest(&pluginv1.Descriptor{ExtensionServices: names}), "")
	}
	for name, test := range map[string]struct {
		names []string
		want  string
	}{
		"no package":     {[]string{"Invoices"}, "extension_services[0]: \"Invoices\" is not the full name"},
		"empty":          {[]string{""}, "extension_services[0]"},
		"malformed":      {[]string{"acme..Invoices"}, "extension_services[0]"},
		"plugin sdk":     {[]string{"pluginsdk.v1.Plugin"}, "extension_services[0]: \"pluginsdk.v1.Plugin\" is in a package the plugin connection reserves"},
		"broker":         {[]string{"plugin.GRPCBroker"}, "reserves"},
		"grpc health":    {[]string{"grpc.health.v1.Health"}, "reserves"},
		"declared twice": {[]string{"acme.v1.A", "acme.v1.A"}, "extension_services[1]: \"acme.v1.A\" is declared twice"},
	} {
		t.Run(name, func(t *testing.T) {
			assertValidation(t, validateManifest(&pluginv1.Descriptor{ExtensionServices: test.names}), test.want)
		})
	}
}

func TestValidateManifestEventTypes(t *testing.T) {
	for _, value := range []string{"member.updated.v1", "tenant_domain.status_changed.v1", "member.updated.v12"} {
		assertValidation(t, validateManifest(&pluginv1.Descriptor{EventTypes: []string{value}}), "")
	}
	for _, value := range []string{"", "member", "member.updated", ".updated.v1", "member..v1", "a.b.c.v1", "member.updated.v0", "member.updated.V1", "Member.updated.v1", "member.updated.v01",
		"collection_grant.given.v1", "collection_grant.revoked.v1", "collection_grant.given.v2"} {
		assertValidation(t, validateManifest(&pluginv1.Descriptor{EventTypes: []string{value}}), "event_types[0]")
	}
}

func TestValidateRoutesPort(t *testing.T) {
	routes := &pluginv1.Descriptor{Routes: []*pluginv1.Route{route("/a", tenantHost, adminAccess)}}
	assertValidation(t, validateRoutesPort(&pluginv1.Descriptor{}, 0), "")
	assertValidation(t, validateRoutesPort(routes, 1), "")
	assertValidation(t, validateRoutesPort(routes, 65535), "")
	assertValidation(t, validateRoutesPort(routes, 0), "declares routes but serves no UI")
	assertValidation(t, validateRoutesPort(&pluginv1.Descriptor{}, 8080), "serves a UI but declares no route")
}

// A field this host does not define, at the top or nested, refuses the
// plugin instead of being dropped.
func TestManifestRefusesUnknownFields(t *testing.T) {
	// Field 1000, varint 1: a tag no message of the contract defines.
	unknown := protowire.AppendVarint(protowire.AppendTag(nil, 1000, protowire.VarintType), 1)
	top := &pluginv1.Descriptor{Name: "billing"}
	top.ProtoReflect().SetUnknown(unknown)
	assertValidation(t, validateManifest(top), "descriptor: a field this host does not define")

	nested := &pluginv1.Descriptor{Routes: []*pluginv1.Route{route("/", tenantHost, adminAccess), route("/b", tenantHost, adminAccess)}}
	nested.GetRoutes()[1].ProtoReflect().SetUnknown(unknown)
	assertValidation(t, validateManifest(nested), "routes[1]: a field this host does not define")

	known := &pluginv1.Descriptor{Routes: []*pluginv1.Route{route("/", tenantHost, adminAccess)}, Navigation: []*pluginv1.NavigationEntry{{Path: "/", Label: map[string]string{"en": "Home"}}}}
	if field := unknownField(known.ProtoReflect(), ""); field != "" {
		t.Fatalf("a known manifest reports %q", field)
	}
}

func TestRefuseUnserved(t *testing.T) {
	principal := pluginv1.RouteAccess_ROUTE_ACCESS_PRINCIPAL
	member := pluginv1.RouteAccess_ROUTE_ACCESS_MEMBER
	anonymous := pluginv1.RouteAccess_ROUTE_ACCESS_ANONYMOUS
	page := func(prefix string, host pluginv1.RouteHost, access pluginv1.RouteAccess) *pluginv1.Route {
		return &pluginv1.Route{Prefix: prefix, Host: host, Access: access, FullDocument: true}
	}
	framed := func(prefix string, host pluginv1.RouteHost, access pluginv1.RouteAccess) *pluginv1.Route {
		declared := page(prefix, host, access)
		declared.FullDocument = false
		return declared
	}
	entry := func(path string) []*pluginv1.NavigationEntry {
		return []*pluginv1.NavigationEntry{{Path: path, Label: map[string]string{"en": "Entry"}}}
	}
	for name, test := range map[string]struct {
		descriptor *pluginv1.Descriptor
		want       string
	}{
		"nothing declared":         {&pluginv1.Descriptor{}, ""},
		"platform scope":           {&pluginv1.Descriptor{Scope: platformScope}, ""},
		"tenant console":           {&pluginv1.Descriptor{Scope: tenantScope, Routes: []*pluginv1.Route{page("/", tenantHost, adminAccess)}}, ""},
		"tenant public":            {&pluginv1.Descriptor{Routes: []*pluginv1.Route{page("/", tenantHost, adminAccess), page("/pricing", tenantHost, anonymous)}}, ""},
		"tenant base public":       {&pluginv1.Descriptor{Routes: []*pluginv1.Route{page("/", tenantHost, adminAccess), page("/callback", baseHost, anonymous)}}, ""},
		"tenant base member":       {&pluginv1.Descriptor{Routes: []*pluginv1.Route{framed("/m", baseHost, member)}}, "anonymous routes only on its base host"},
		"tenant base framed":       {&pluginv1.Descriptor{Routes: []*pluginv1.Route{framed("/callback", baseHost, anonymous)}}, "routes[0].full_document: an anonymous route answers a whole document"},
		"tenant base navigation":   {&pluginv1.Descriptor{Routes: []*pluginv1.Route{page("/callback", baseHost, anonymous)}, Navigation: []*pluginv1.NavigationEntry{{Label: map[string]string{"en": "x"}, Path: "/callback"}}}, "leads to no signed-in route"},
		"platform console":         {&pluginv1.Descriptor{Scope: platformScope, Routes: []*pluginv1.Route{page("/", baseHost, adminAccess)}}, ""},
		"platform public":          {&pluginv1.Descriptor{Scope: platformScope, Routes: []*pluginv1.Route{page("/", baseHost, anonymous), page("/legal/privacy", baseHost, anonymous)}}, ""},
		"platform tenant route":    {&pluginv1.Descriptor{Scope: platformScope, Routes: []*pluginv1.Route{page("/pricing", tenantHost, anonymous)}}, "routes[0].host: this host serves a platform plugin on its base host only"},
		"admin below root":         {&pluginv1.Descriptor{Routes: []*pluginv1.Route{framed("/reports", tenantHost, adminAccess)}}, ""},
		"tenant member":            {&pluginv1.Descriptor{Routes: []*pluginv1.Route{page("/", tenantHost, adminAccess), framed("/m", tenantHost, member)}}, ""},
		"platform principal":       {&pluginv1.Descriptor{Scope: platformScope, Routes: []*pluginv1.Route{framed("/account", baseHost, principal)}}, ""},
		"tenant principal":         {&pluginv1.Descriptor{Routes: []*pluginv1.Route{page("/me", tenantHost, principal)}}, "routes[0].access: this host serves no principal route for a tenant plugin"},
		"platform member":          {&pluginv1.Descriptor{Scope: platformScope, Routes: []*pluginv1.Route{page("/m", baseHost, member)}}, "routes[0].access: this host serves no member route for a platform plugin"},
		"framed anonymous":         {&pluginv1.Descriptor{Routes: []*pluginv1.Route{route("/p", tenantHost, anonymous)}}, "routes[0].full_document: an anonymous route answers a whole document"},
		"permissions":              {&pluginv1.Descriptor{Permissions: []*pluginv1.Permission{{Key: "read", DefaultRoles: []string{"tenant:owner"}}}}, ""},
		"navigation":               {&pluginv1.Descriptor{Routes: []*pluginv1.Route{framed("/", tenantHost, adminAccess)}, Navigation: entry("/invoices")}, ""},
		"navigation to public":     {&pluginv1.Descriptor{Routes: []*pluginv1.Route{framed("/", tenantHost, adminAccess), page("/pricing", tenantHost, anonymous)}, Navigation: entry("/pricing/annual")}, "navigation[0].path"},
		"redirect origins":         {&pluginv1.Descriptor{RedirectOrigins: []string{"https://pay.example.com"}}, ""},
		"slots":                    {&pluginv1.Descriptor{Slots: []*pluginv1.Slot{{Name: "tenant.home"}, {Name: "tenant.console.overview"}}}, ""},
		"unknown slot":             {&pluginv1.Descriptor{Slots: []*pluginv1.Slot{{Name: "tenant.home"}, {Name: "admin.overview"}}}, `slots[1].name: this host renders no slot "admin.overview"`},
		"platform slot":            {&pluginv1.Descriptor{Scope: platformScope, Slots: []*pluginv1.Slot{{Name: "tenant.home"}}}, "slots[0]: a platform plugin renders no slot"},
		"event types":              {&pluginv1.Descriptor{EventTypes: []string{"member.updated.v1"}}, ""},
		"platform event types":     {&pluginv1.Descriptor{Scope: platformScope, EventTypes: []string{"tenant.created.v1"}}, ""},
		"tenancy commands":         {&pluginv1.Descriptor{Scope: platformScope, Commands: []string{"CreateTenant", "SetTenantStatus", "ScheduleTenantDeletion", "CancelTenantDeletion", "SetTenantLimits"}}, ""},
		"unknown command":          {&pluginv1.Descriptor{Scope: platformScope, Commands: []string{"CreateTenant", "DeleteEverything"}}, `commands[1]: this host serves no command "DeleteEverything"`},
		"data schema":              {&pluginv1.Descriptor{DataSchemaVersion: 1}, ""},
		"platform data schema":     {&pluginv1.Descriptor{Scope: platformScope, DataSchemaVersion: 3}, ""},
		"extension services":       {&pluginv1.Descriptor{ExtensionServices: []string{"acme.v1.Billing"}}, ""},
		"platform navigation host": {&pluginv1.Descriptor{Scope: platformScope, Routes: []*pluginv1.Route{framed("/", baseHost, adminAccess)}, Navigation: entry("/x")}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			assertValidation(t, refuseUnserved(test.descriptor), test.want)
		})
	}
}

func assertValidation(t *testing.T, err error, want string) {
	t.Helper()
	switch {
	case want == "" && err != nil:
		t.Errorf("refused: %v", err)
	case want != "" && (err == nil || !strings.Contains(err.Error(), want)):
		t.Errorf("error = %v, want it to contain %q", err, want)
	}
}

func TestPluginsReturnsACopyOfTheManifest(t *testing.T) {
	manager := New(Options{})
	manager.entries["billing"] = &entry{plugin: Plugin{Name: "billing", Manifest: pluginsdk.ManifestFromProto(&pluginv1.Descriptor{
		Routes:      []*pluginv1.Route{route("/billing", tenantHost, adminAccess)},
		Permissions: []*pluginv1.Permission{{Key: "read", DefaultRoles: []string{"tenant:owner"}}},
	})}}
	first := manager.Plugins()[0].Manifest
	first.Routes[0].Prefix = "/changed"
	first.Permissions[0].DefaultRoles[0] = "changed"
	second := manager.Plugins()[0].Manifest
	if second.Routes[0].Prefix != "/billing" || second.Permissions[0].DefaultRoles[0] != "tenant:owner" {
		t.Fatalf("Plugins shares the stored manifest: %+v", second)
	}
}
