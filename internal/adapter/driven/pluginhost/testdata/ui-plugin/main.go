// Command ui-plugin is a test fixture that serves a UI through
// pluginsdk.ServeWithUI, echoing what the host states about each request: a
// console page and a framed member page.
package main

import (
	"context"
	"io"
	"net/http"
	"strings"

	"github.com/beewii/rag/pkg/pluginsdk"
)

type fixture struct{}

func (fixture) Describe(context.Context) (pluginsdk.Descriptor, error) {
	return pluginsdk.Descriptor{Name: "ui-plugin", Version: "0.0.0", Manifest: pluginsdk.Manifest{
		Routes: []pluginsdk.Route{
			{Prefix: "/", Host: pluginsdk.RouteHostTenant, Access: pluginsdk.RouteAccessAdmin, Permission: "manage", FullDocument: true},
			{Prefix: "/reports", Host: pluginsdk.RouteHostTenant, Access: pluginsdk.RouteAccessMember, Permission: "reports.read"},
		},
		Permissions: []pluginsdk.Permission{
			{Key: "manage", DefaultRoles: []string{pluginsdk.RoleTenantOwner}},
			{Key: "reports.read", DefaultRoles: []string{pluginsdk.RoleOrganizationMember}},
		},
		Navigation: []pluginsdk.NavigationEntry{{Label: map[string]string{"en": "Reports"}, Path: "/reports"}},
	}}, nil
}

func main() {
	pluginsdk.ServeWithUI(fixture{}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		request := pluginsdk.RequestFromContext(r.Context())
		_, _ = io.WriteString(w, "ui-plugin "+r.URL.Path+" tenant="+request.TenantID+" base="+request.BasePath+" permissions="+strings.Join(request.Permissions, ","))
	}))
}
