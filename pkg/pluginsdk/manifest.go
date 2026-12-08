// SPDX-License-Identifier: Apache-2.0

package pluginsdk

import (
	"maps"
	"slices"

	"github.com/beewii/rag/pkg/pluginsdk/pluginv1"
)

// Scope says who a plugin serves. An unspecified scope, the zero value, is
// read as ScopeTenant.
type Scope int32

const (
	// ScopeTenant serves the tenants that enable the plugin.
	ScopeTenant Scope = Scope(pluginv1.Scope_SCOPE_TENANT)
	// ScopePlatform serves the platform only and stays invisible to tenants.
	ScopePlatform Scope = Scope(pluginv1.Scope_SCOPE_PLATFORM)
)

// RouteHost is the host a route is served on.
type RouteHost int32

const (
	// RouteHostBase is the base host of the application, outside any tenant.
	RouteHostBase RouteHost = RouteHost(pluginv1.RouteHost_ROUTE_HOST_BASE)
	// RouteHostTenant is a tenant host.
	RouteHostTenant RouteHost = RouteHost(pluginv1.RouteHost_ROUTE_HOST_TENANT)
)

// RouteAccess is who may reach a route.
type RouteAccess int32

const (
	// RouteAccessAnonymous is anyone, signed in or not.
	RouteAccessAnonymous RouteAccess = RouteAccess(pluginv1.RouteAccess_ROUTE_ACCESS_ANONYMOUS)
	// RouteAccessPrincipal is a signed-in principal, with or without a tenant.
	RouteAccessPrincipal RouteAccess = RouteAccess(pluginv1.RouteAccess_ROUTE_ACCESS_PRINCIPAL)
	// RouteAccessMember is a member of the tenant.
	RouteAccessMember RouteAccess = RouteAccess(pluginv1.RouteAccess_ROUTE_ACCESS_MEMBER)
	// RouteAccessAdmin is the administration space of the tenant or of the
	// platform.
	RouteAccessAdmin RouteAccess = RouteAccess(pluginv1.RouteAccess_ROUTE_ACCESS_ADMIN)
)

// Manifest is everything a plugin declares it does. The host validates it
// when it loads the plugin and refuses the plugin when it is inconsistent.
type Manifest struct {
	Scope       Scope
	Routes      []Route
	Permissions []Permission
	Navigation  []NavigationEntry
	Slots       []Slot
	// EventTypes are the application events the plugin subscribes to, such
	// as member.updated.v1.
	EventTypes []string
	// RedirectOrigins are the external https origins the plugin may redirect
	// to, such as https://pay.example.com.
	RedirectOrigins []string
	// Commands are the Host commands the plugin calls beyond its own
	// settings, among the Command constants. Only a platform plugin declares
	// any, and the host serves a command it declares only.
	Commands []string
	// DataSchemaVersion is the version of the plugin's own database schema;
	// 0 means none.
	DataSchemaVersion uint32
	// ExtensionServices are the full names of the gRPC services of a
	// product's own protocol the plugin serves, exactly those it passes to
	// ServeWithServices, such as acme.connector.v1.Connector.
	ExtensionServices []string
}

// Route is a path prefix the plugin serves pages under: an absolute path of
// lower-case letters, digits, hyphens and slashes, such as /pricing.
// Permission is the declared key a visitor needs: a member or admin route
// names one, a principal route may, an anonymous route names none. The
// plugin answers the content of a page, which the host renders in its own
// layout and navigation, unless FullDocument is set, as for a showcase page
// that renders its whole document.
type Route struct {
	Prefix       string
	Host         RouteHost
	Access       RouteAccess
	Permission   string
	FullDocument bool
}

// The roles a permission is granted to. A tenant role counts on every
// tenant page, an organization role on the member pages of that
// organization, and admin:platform for the platform administrator.
const (
	RoleTenantOwner        = "tenant:owner"
	RoleTenantMember       = "tenant:member"
	RoleOrganizationOwner  = "organization:owner"
	RoleOrganizationAdmin  = "organization:admin"
	RoleOrganizationMember = "organization:member"
	RolePlatformAdmin      = "admin:platform"
)

// Permission is an action of the plugin, keyed by the plugin name, a dot and
// the action, such as billing.invoices.read, and the roles the host grants it
// to.
type Permission struct {
	Key          string
	DefaultRoles []string
}

// NavigationEntry is a link the host adds to its navigation. Label holds the
// link text by language tag and needs en; Path lies under a route of the
// plugin; Permission, when set, is one the plugin declares.
type NavigationEntry struct {
	Label      map[string]string
	Path       string
	Permission string
}

// Slot is a block the plugin renders into a host page: SlotTenantHome or
// SlotTenantConsoleOverview. Permission, a permission the plugin declares,
// limits it to the visitors granted it; empty for every visitor of the page.
type Slot struct {
	Name       string
	Permission string
}

const (
	// SlotTenantHome is the home page of an organization, for its members.
	SlotTenantHome = "tenant.home"
	// SlotTenantConsoleOverview is the overview of the tenant console, for
	// the tenant owner.
	SlotTenantConsoleOverview = "tenant.console.overview"
)

// toProto copies the manifest into descriptor. Enum values are cast, not
// mapped, so the host sees and refuses a value it does not define.
func (m Manifest) toProto(descriptor *pluginv1.Descriptor) {
	scope := m.Scope
	if scope == 0 {
		scope = ScopeTenant
	}
	descriptor.Scope = pluginv1.Scope(scope)
	for _, route := range m.Routes {
		descriptor.Routes = append(descriptor.Routes, &pluginv1.Route{Prefix: route.Prefix, Host: pluginv1.RouteHost(route.Host), Access: pluginv1.RouteAccess(route.Access), Permission: route.Permission, FullDocument: route.FullDocument})
	}
	for _, permission := range m.Permissions {
		descriptor.Permissions = append(descriptor.Permissions, &pluginv1.Permission{Key: permission.Key, DefaultRoles: slices.Clone(permission.DefaultRoles)})
	}
	for _, entry := range m.Navigation {
		descriptor.Navigation = append(descriptor.Navigation, &pluginv1.NavigationEntry{Label: maps.Clone(entry.Label), Path: entry.Path, Permission: entry.Permission})
	}
	for _, slot := range m.Slots {
		descriptor.Slots = append(descriptor.Slots, &pluginv1.Slot{Name: slot.Name, Permission: slot.Permission})
	}
	descriptor.EventTypes = slices.Clone(m.EventTypes)
	descriptor.RedirectOrigins = slices.Clone(m.RedirectOrigins)
	descriptor.Commands = slices.Clone(m.Commands)
	descriptor.DataSchemaVersion = m.DataSchemaVersion
	descriptor.ExtensionServices = slices.Clone(m.ExtensionServices)
}

// ManifestFromProto returns the manifest a descriptor carries, sharing no
// memory with it. An unspecified scope is ScopeTenant. The host calls it
// after validating the descriptor.
func ManifestFromProto(descriptor *pluginv1.Descriptor) Manifest {
	manifest := Manifest{
		Scope:             Scope(descriptor.GetScope()),
		EventTypes:        slices.Clone(descriptor.GetEventTypes()),
		RedirectOrigins:   slices.Clone(descriptor.GetRedirectOrigins()),
		Commands:          slices.Clone(descriptor.GetCommands()),
		DataSchemaVersion: descriptor.GetDataSchemaVersion(),
		ExtensionServices: slices.Clone(descriptor.GetExtensionServices()),
	}
	if manifest.Scope == 0 {
		manifest.Scope = ScopeTenant
	}
	for _, route := range descriptor.GetRoutes() {
		manifest.Routes = append(manifest.Routes, Route{Prefix: route.GetPrefix(), Host: RouteHost(route.GetHost()), Access: RouteAccess(route.GetAccess()), Permission: route.GetPermission(), FullDocument: route.GetFullDocument()})
	}
	for _, permission := range descriptor.GetPermissions() {
		manifest.Permissions = append(manifest.Permissions, Permission{Key: permission.GetKey(), DefaultRoles: slices.Clone(permission.GetDefaultRoles())})
	}
	for _, entry := range descriptor.GetNavigation() {
		manifest.Navigation = append(manifest.Navigation, NavigationEntry{Label: maps.Clone(entry.GetLabel()), Path: entry.GetPath(), Permission: entry.GetPermission()})
	}
	for _, slot := range descriptor.GetSlots() {
		manifest.Slots = append(manifest.Slots, Slot{Name: slot.GetName(), Permission: slot.GetPermission()})
	}
	return manifest
}

// Clone returns a copy of the manifest that shares no memory with it.
func (m Manifest) Clone() Manifest {
	clone := m
	clone.Routes = slices.Clone(m.Routes)
	clone.Permissions = slices.Clone(m.Permissions)
	for i := range clone.Permissions {
		clone.Permissions[i].DefaultRoles = slices.Clone(m.Permissions[i].DefaultRoles)
	}
	clone.Navigation = slices.Clone(m.Navigation)
	for i := range clone.Navigation {
		clone.Navigation[i].Label = maps.Clone(m.Navigation[i].Label)
	}
	clone.Slots = slices.Clone(m.Slots)
	clone.EventTypes = slices.Clone(m.EventTypes)
	clone.RedirectOrigins = slices.Clone(m.RedirectOrigins)
	clone.ExtensionServices = slices.Clone(m.ExtensionServices)
	clone.Commands = slices.Clone(m.Commands)
	return clone
}
