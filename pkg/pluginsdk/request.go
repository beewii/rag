// SPDX-License-Identifier: Apache-2.0

package pluginsdk

import (
	"context"
	"slices"
	"strings"
)

// The host injects these headers into every request it forwards to a plugin
// UI, after removing every client header that starts with HeaderPrefix, and
// with the Cookie and Authorization headers. HX-* headers pass unchanged.
const (
	HeaderPrefix    = "X-Plugin-"
	HeaderTenantID  = "X-Plugin-Tenant-Id"
	HeaderUserID    = "X-Plugin-User-Id"
	HeaderLocale    = "X-Plugin-Locale"
	HeaderBasePath  = "X-Plugin-Base-Path"
	HeaderRequestID = "X-Plugin-Request-Id"
	HeaderSourceURL = "X-Plugin-Source-URL"
	// HeaderTheme is the theme the viewer chose: light, dark, or system,
	// which leaves the operating system in charge.
	HeaderTheme = "X-Plugin-Theme"
	// HeaderOrigin is the public origin the request reached the host on,
	// such as https://acme.example.com: the base origin or a tenant host.
	HeaderOrigin = "X-Plugin-Origin"
	// HeaderBaseOrigin is the public origin of the base host, outside any
	// tenant, such as https://example.com.
	HeaderBaseOrigin = "X-Plugin-Base-Origin"
	// HeaderPrincipalID and HeaderPlatformRole state the platform
	// administrator on a platform console page, which names no tenant or
	// user.
	HeaderPrincipalID  = "X-Plugin-Principal-Id"
	HeaderPlatformRole = "X-Plugin-Platform-Role"
	// HeaderOrganizationID names the organization of a member page.
	HeaderOrganizationID = "X-Plugin-Organization-Id"
	// HeaderPermissions lists, comma-separated, the declared permissions the
	// visitor is granted on this page.
	HeaderPermissions = "X-Plugin-Permissions"
	// HeaderToken carries the UI token of Initialize. ServeWithUI refuses a
	// request without it and removes it before the handler runs.
	HeaderToken = "X-Plugin-Token"
)

// Request is what the host states about a forwarded request. BasePath is the
// public path the plugin is mounted at, such as /plugins/example/,
// /o/acme/plugins/example/ or /platform/plugins/billing/: links and form
// actions of the plugin pages are built under it. A tenant page carries
// TenantID and UserID, and a member page OrganizationID too; a platform
// console page carries PrincipalID and PlatformRole instead, and a principal
// page PrincipalID only. Permissions are the declared permissions the
// visitor is granted there, checked by the host on every request. Origin is
// the public origin of the host the request reached, the base origin or a
// tenant host, without a trailing slash: with BasePath it makes the absolute
// address an external service calls back, which the plugin never reads from
// the request itself. BaseOrigin is the public origin of the base host, the
// same on every tenant host: a tenant plugin builds on it the one address an
// external service calls back for all tenants, a public route it declares
// on the base host.
type Request struct {
	TenantID       string
	UserID         string
	OrganizationID string
	PrincipalID    string
	PlatformRole   string
	Permissions    []string
	Locale         string
	BasePath       string
	RequestID      string
	SourceURL      string
	Theme          string
	Origin         string
	BaseOrigin     string
}

// HasPermission reports whether the visitor is granted the declared
// permission key.
func (r Request) HasPermission(key string) bool {
	return slices.Contains(r.Permissions, key)
}

// parsePermissions reads the comma-separated keys of HeaderPermissions.
func parsePermissions(value string) []string {
	var keys []string
	for key := range strings.SplitSeq(value, ",") {
		if key = strings.TrimSpace(key); key != "" {
			keys = append(keys, key)
		}
	}
	return keys
}

type requestKey struct{}

// ContextWithRequest returns ctx carrying request. ServeWithUI sets it for
// each request; plugin tests use it directly.
func ContextWithRequest(ctx context.Context, request Request) context.Context {
	return context.WithValue(ctx, requestKey{}, request)
}

// RequestFromContext returns the request carried by ctx, or the zero value.
func RequestFromContext(ctx context.Context) Request {
	request, _ := ctx.Value(requestKey{}).(Request)
	return request
}
