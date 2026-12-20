package pluginhost

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/beewii/rag/pkg/pluginsdk"
	"github.com/beewii/rag/pkg/pluginsdk/pluginv1"
)

// maxPermissionKey is the longest permission key a grant stores.
const maxPermissionKey = 200

// collectionGrantEvents prefixes the change events of collection grants,
// which never reach a plugin; next_plugin_event filters them out too.
const collectionGrantEvents = "collection_grant."

var (
	// A route prefix is an absolute path of lower-case letters, digits and
	// hyphens: no dot segment, escape, query or empty segment can appear.
	routePrefix = regexp.MustCompile(`^/(?:[a-z0-9-]+(?:/[a-z0-9-]+)*)?$`)
	// A dotted lower-case name, such as invoices.read or tenant.home.
	dottedName = regexp.MustCompile(`^[a-z][a-z0-9_]*(?:\.[a-z][a-z0-9_]*)*$`)
	// An event type follows the application facts: <resource>.<action>.v<n>.
	eventType = regexp.MustCompile(`^[a-z][a-z0-9_]*\.[a-z][a-z0-9_]*\.v[1-9][0-9]*$`)
	// The full name of a gRPC service: a package and the service, such as
	// acme.billing.v1.Invoices.
	serviceName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*(?:\.[A-Za-z_][A-Za-z0-9_]*)+$`)
	// A Host command is the name of a Host RPC, such as CreateTenant.
	commandName = regexp.MustCompile(`^[A-Z][A-Za-z0-9]*$`)
	// A lower-case DNS name of labels joined by dots.
	dnsName = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?(?:\.[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?)*$`)
	// A name whose last label is a decimal or hexadecimal number reads as an
	// IPv4 address in a browser, in any of its short forms.
	ipv4Like = regexp.MustCompile(`(?:^|\.)(?:0x[0-9a-f]*|[0-9]+)$`)
	// A language tag, such as en, pt-BR or x-demo.
	languageTag = regexp.MustCompile(`^(?:[A-Za-z]{2,8}(?:-[A-Za-z0-9]{1,8})*|[Xx](?:-[A-Za-z0-9]{1,8})+)$`)
)

// grantableRoles is the closed set of roles a permission can be granted to.
var grantableRoles = []string{
	pluginsdk.RoleTenantOwner,
	pluginsdk.RoleTenantMember,
	pluginsdk.RoleOrganizationOwner,
	pluginsdk.RoleOrganizationAdmin,
	pluginsdk.RoleOrganizationMember,
	pluginsdk.RolePlatformAdmin,
}

// validateManifest checks what a descriptor declares before the host starts
// its Host service. An unspecified scope is TENANT; every other enum must
// hold a value the host defines, so a newer plugin is refused rather than
// partly understood.
func validateManifest(descriptor *pluginv1.Descriptor) error {
	if field := unknownField(descriptor.ProtoReflect(), ""); field != "" {
		return fmt.Errorf("%s: a field this host does not define", field)
	}
	scope := descriptor.GetScope()
	if scope == pluginv1.Scope_SCOPE_UNSPECIFIED {
		scope = pluginv1.Scope_SCOPE_TENANT
	}
	if _, ok := pluginv1.Scope_name[int32(scope)]; !ok {
		return fmt.Errorf("scope: undefined value %d", scope)
	}
	tenant := scope == pluginv1.Scope_SCOPE_TENANT

	routes := map[string]bool{}
	for i, route := range descriptor.GetRoutes() {
		field := fmt.Sprintf("routes[%d]", i)
		if !definedNonZero(pluginv1.RouteHost_name, int32(route.GetHost())) {
			return fmt.Errorf("%s.host: undefined value %d", field, route.GetHost())
		}
		if !definedNonZero(pluginv1.RouteAccess_name, int32(route.GetAccess())) {
			return fmt.Errorf("%s.access: undefined value %d", field, route.GetAccess())
		}
		if tenant && route.GetHost() == pluginv1.RouteHost_ROUTE_HOST_BASE && route.GetAccess() != pluginv1.RouteAccess_ROUTE_ACCESS_ANONYMOUS {
			return fmt.Errorf("%s.host: a tenant plugin serves anonymous routes only on the base host", field)
		}
		if !routePrefix.MatchString(route.GetPrefix()) {
			return fmt.Errorf("%s.prefix: %q is not an absolute path of lower-case letters, digits and hyphens", field, route.GetPrefix())
		}
		key := route.GetHost().String() + route.GetPrefix()
		if routes[key] {
			return fmt.Errorf("%s.prefix: %q is declared twice on that host", field, route.GetPrefix())
		}
		routes[key] = true
	}

	permissions := map[string]bool{}
	for i, permission := range descriptor.GetPermissions() {
		field := fmt.Sprintf("permissions[%d]", i)
		if !dottedName.MatchString(permission.GetKey()) {
			return fmt.Errorf("%s.key: %q is not a dotted lower-case name", field, permission.GetKey())
		}
		// plugin_role_grants stores a key of at most this length.
		if len(permission.GetKey()) > maxPermissionKey {
			return fmt.Errorf("%s.key: longer than %d characters", field, maxPermissionKey)
		}
		if permissions[permission.GetKey()] {
			return fmt.Errorf("%s.key: %q is declared twice", field, permission.GetKey())
		}
		permissions[permission.GetKey()] = true
		for j, role := range permission.GetDefaultRoles() {
			if !slices.Contains(grantableRoles, role) {
				return fmt.Errorf("%s.default_roles[%d]: %q is not a role the host grants", field, j, role)
			}
		}
	}

	for i, entry := range descriptor.GetNavigation() {
		field := fmt.Sprintf("navigation[%d]", i)
		if entry.GetLabel()["en"] == "" {
			return fmt.Errorf("%s.label: an en label is required", field)
		}
		for tag, text := range entry.GetLabel() {
			if !languageTag.MatchString(tag) || text == "" {
				return fmt.Errorf("%s.label: %q needs a language tag and a text", field, tag)
			}
		}
		if !routePrefix.MatchString(entry.GetPath()) || !underRoute(entry.GetPath(), descriptor.GetRoutes()) {
			return fmt.Errorf("%s.path: %q is not under a route of the plugin", field, entry.GetPath())
		}
		if entry.GetPermission() != "" && !permissions[entry.GetPermission()] {
			return fmt.Errorf("%s.permission: %q is not declared", field, entry.GetPermission())
		}
	}

	for i, route := range descriptor.GetRoutes() {
		access := route.GetAccess()
		switch {
		case route.GetPermission() != "" && !permissions[route.GetPermission()]:
			return fmt.Errorf("routes[%d].permission: %q is not declared", i, route.GetPermission())
		case route.GetPermission() == "" && (access == pluginv1.RouteAccess_ROUTE_ACCESS_MEMBER || access == pluginv1.RouteAccess_ROUTE_ACCESS_ADMIN):
			return fmt.Errorf("routes[%d].permission: %s routes name a declared permission", i, accessWord(access))
		case route.GetPermission() != "" && access == pluginv1.RouteAccess_ROUTE_ACCESS_ANONYMOUS:
			return fmt.Errorf("routes[%d].permission: an anonymous route names no permission", i)
		}
	}

	slots := map[string]bool{}
	for i, slot := range descriptor.GetSlots() {
		if slot.GetPermission() != "" && !permissions[slot.GetPermission()] {
			return fmt.Errorf("slots[%d].permission: %q is not declared", i, slot.GetPermission())
		}
		field := fmt.Sprintf("slots[%d].name", i)
		if !dottedName.MatchString(slot.GetName()) {
			return fmt.Errorf("%s: %q is not a dotted lower-case name", field, slot.GetName())
		}
		if slots[slot.GetName()] {
			return fmt.Errorf("%s: %q is declared twice", field, slot.GetName())
		}
		slots[slot.GetName()] = true
	}

	for i, value := range descriptor.GetEventTypes() {
		switch {
		case !eventType.MatchString(value):
			return fmt.Errorf("event_types[%d]: %q is not <resource>.<action>.v<n>", i, value)
		case strings.HasPrefix(value, collectionGrantEvents):
			return fmt.Errorf("event_types[%d]: a plugin receives no collection grant", i)
		}
	}
	for i, origin := range descriptor.GetRedirectOrigins() {
		if err := validateOrigin(origin); err != nil {
			return fmt.Errorf("redirect_origins[%d]: %w", i, err)
		}
	}
	services := map[string]bool{}
	for i, name := range descriptor.GetExtensionServices() {
		switch {
		case !serviceName.MatchString(name):
			return fmt.Errorf("extension_services[%d]: %q is not the full name of a gRPC service", i, name)
		case pluginsdk.ReservedServiceName(name):
			return fmt.Errorf("extension_services[%d]: %q is in a package the plugin connection reserves", i, name)
		case services[name]:
			return fmt.Errorf("extension_services[%d]: %q is declared twice", i, name)
		}
		services[name] = true
	}
	if tenant && len(descriptor.GetCommands()) > 0 {
		return errors.New("commands: a tenant plugin calls no Host command")
	}
	for i, command := range descriptor.GetCommands() {
		if !commandName.MatchString(command) {
			return fmt.Errorf("commands[%d]: %q is not a Host command name", i, command)
		}
	}
	return nil
}

// refuseUnserved refuses a declaration this host does not serve yet, so no
// plugin runs with part of its manifest silently ignored. A tenant plugin
// serves the tenant host: administration routes under the tenant console,
// member routes under an organization, anonymous routes as public routes,
// and on the base host anonymous routes only, which name no tenant. A
// platform plugin serves the base host: administration routes under the
// platform console, principal routes under /me, anonymous routes as public
// routes. An anonymous route answers a whole document, since a visitor has
// no shell, and no navigation entry leads to one. A platform plugin may
// declare the tenancy commands of the Host service, and no other command.
// Only a tenant plugin declares slots, among those the host renders.
func refuseUnserved(descriptor *pluginv1.Descriptor) error {
	consoleHost := pluginv1.RouteHost_ROUTE_HOST_TENANT
	served := map[pluginv1.RouteAccess]bool{pluginv1.RouteAccess_ROUTE_ACCESS_ANONYMOUS: true, pluginv1.RouteAccess_ROUTE_ACCESS_ADMIN: true, pluginv1.RouteAccess_ROUTE_ACCESS_MEMBER: true}
	if descriptor.GetScope() == pluginv1.Scope_SCOPE_PLATFORM {
		consoleHost = pluginv1.RouteHost_ROUTE_HOST_BASE
		served = map[pluginv1.RouteAccess]bool{pluginv1.RouteAccess_ROUTE_ACCESS_ANONYMOUS: true, pluginv1.RouteAccess_ROUTE_ACCESS_ADMIN: true, pluginv1.RouteAccess_ROUTE_ACCESS_PRINCIPAL: true}
	}
	for i, route := range descriptor.GetRoutes() {
		// A tenant plugin serves anonymous routes only there, which name no
		// tenant.
		tenantOnBase := descriptor.GetScope() != pluginv1.Scope_SCOPE_PLATFORM && route.GetHost() == pluginv1.RouteHost_ROUTE_HOST_BASE
		switch {
		case tenantOnBase && route.GetAccess() != pluginv1.RouteAccess_ROUTE_ACCESS_ANONYMOUS:
			return fmt.Errorf("routes[%d].host: this host serves a tenant plugin anonymous routes only on its base host", i)
		case route.GetHost() != consoleHost && !tenantOnBase:
			return fmt.Errorf("routes[%d].host: this host serves a %s plugin on its %s only", i, scopeWord(descriptor.GetScope()), hostWord(consoleHost))
		case !served[route.GetAccess()]:
			return fmt.Errorf("routes[%d].access: this host serves no %s route for a %s plugin", i, accessWord(route.GetAccess()), scopeWord(descriptor.GetScope()))
		case route.GetAccess() == pluginv1.RouteAccess_ROUTE_ACCESS_ANONYMOUS && !route.GetFullDocument():
			return fmt.Errorf("routes[%d].full_document: an anonymous route answers a whole document", i)
		}
	}
	for i, entry := range descriptor.GetNavigation() {
		if route, ok := routeFor(descriptor.GetRoutes(), consoleHost, entry.GetPath()); !ok || route.GetAccess() == pluginv1.RouteAccess_ROUTE_ACCESS_ANONYMOUS {
			return fmt.Errorf("navigation[%d].path: %q leads to no signed-in route on the %s", i, entry.GetPath(), hostWord(consoleHost))
		}
	}
	for i, command := range descriptor.GetCommands() {
		if !tenancyCommands[command] {
			return fmt.Errorf("commands[%d]: this host serves no command %q", i, command)
		}
	}
	for i, slot := range descriptor.GetSlots() {
		switch {
		case descriptor.GetScope() == pluginv1.Scope_SCOPE_PLATFORM:
			return fmt.Errorf("slots[%d]: a platform plugin renders no slot", i)
		case !hostSlots[slot.GetName()]:
			return fmt.Errorf("slots[%d].name: this host renders no slot %q", i, slot.GetName())
		}
	}
	return nil
}

// hostSlots are the slots the host renders, all on tenant pages.
var hostSlots = map[string]bool{pluginsdk.SlotTenantHome: true, pluginsdk.SlotTenantConsoleOverview: true}

// routeFor returns the most specific route on host covering path, by
// segment.
func routeFor(routes []*pluginv1.Route, host pluginv1.RouteHost, path string) (*pluginv1.Route, bool) {
	var best *pluginv1.Route
	for _, route := range routes {
		prefix := route.GetPrefix()
		if route.GetHost() != host || (path != prefix && prefix != "/" && !strings.HasPrefix(path, prefix+"/")) {
			continue
		}
		if best == nil || len(prefix) > len(best.GetPrefix()) {
			best = route
		}
	}
	return best, best != nil
}

// validateRoutesPort refuses routes from a plugin that serves no UI, and a
// UI no route declares, which the host would otherwise mount undeclared.
func validateRoutesPort(descriptor *pluginv1.Descriptor, uiPort uint32) error {
	switch {
	case uiPort == 0 && len(descriptor.GetRoutes()) > 0:
		return errors.New("routes: the plugin declares routes but serves no UI")
	case uiPort != 0 && len(descriptor.GetRoutes()) == 0:
		return errors.New("routes: the plugin serves a UI but declares no route")
	}
	return nil
}

// unknownField names the first message, the descriptor or one nested in it,
// that carries a field this host's contract does not define: a plugin built
// against a newer SDK may declare more than the host would read, and no
// declaration is dropped silently. It returns "" when there is none.
func unknownField(message protoreflect.Message, path string) string {
	if len(message.GetUnknown()) > 0 {
		if path == "" {
			return "descriptor"
		}
		return path
	}
	var found string
	message.Range(func(field protoreflect.FieldDescriptor, value protoreflect.Value) bool {
		if field.Kind() != protoreflect.MessageKind && field.Kind() != protoreflect.GroupKind {
			return true
		}
		name := string(field.Name())
		if path != "" {
			name = path + "." + name
		}
		switch {
		case field.IsList():
			for i := range value.List().Len() {
				if found = unknownField(value.List().Get(i).Message(), fmt.Sprintf("%s[%d]", name, i)); found != "" {
					return false
				}
			}
		case field.IsMap():
			value.Map().Range(func(key protoreflect.MapKey, entry protoreflect.Value) bool {
				if field.MapValue().Kind() == protoreflect.MessageKind {
					found = unknownField(entry.Message(), fmt.Sprintf("%s[%v]", name, key.Interface()))
				}
				return found == ""
			})
		default:
			found = unknownField(value.Message(), name)
		}
		return found == ""
	})
	return found
}

func definedNonZero(names map[int32]string, value int32) bool {
	_, ok := names[value]
	return ok && value != 0
}

// underRoute reports whether path is a route prefix or lies below one, by
// segment.
func underRoute(path string, routes []*pluginv1.Route) bool {
	for _, route := range routes {
		prefix := route.GetPrefix()
		if path == prefix || prefix == "/" || strings.HasPrefix(path, prefix+"/") {
			return true
		}
	}
	return false
}

// validateOrigin accepts a bare https origin: a scheme, a lower-case DNS
// name and an optional port, written exactly as its parts, with nothing after
// it. An IP address is refused: a redirect target is named, never addressed.
func validateOrigin(origin string) error {
	parsed, err := url.Parse(origin)
	if err != nil || parsed.Scheme != "https" || parsed.Hostname() == "" || parsed.User != nil || parsed.Scheme+"://"+parsed.Host != origin {
		return fmt.Errorf("%q is not an https origin", origin)
	}
	if !dnsName.MatchString(parsed.Hostname()) || net.ParseIP(parsed.Hostname()) != nil || ipv4Like.MatchString(parsed.Hostname()) {
		return fmt.Errorf("%q does not name a lower-case DNS host", origin)
	}
	if port := parsed.Port(); port != "" || strings.HasSuffix(parsed.Host, ":") {
		// The canonical form only: a redirect compares ports as written.
		if number, err := strconv.Atoi(port); err != nil || number < 1 || number > 65535 || strconv.Itoa(number) != port {
			return fmt.Errorf("%q has an invalid port", origin)
		}
	}
	return nil
}

func scopeWord(scope pluginv1.Scope) string {
	if scope == pluginv1.Scope_SCOPE_PLATFORM {
		return "platform"
	}
	return "tenant"
}

func accessWord(access pluginv1.RouteAccess) string {
	switch access {
	case pluginv1.RouteAccess_ROUTE_ACCESS_ANONYMOUS:
		return "anonymous"
	case pluginv1.RouteAccess_ROUTE_ACCESS_PRINCIPAL:
		return "principal"
	case pluginv1.RouteAccess_ROUTE_ACCESS_MEMBER:
		return "member"
	}
	return "administration"
}

func hostWord(host pluginv1.RouteHost) string {
	if host == pluginv1.RouteHost_ROUTE_HOST_BASE {
		return "base host"
	}
	return "tenant host"
}
