// Command invalid-manifest is a test fixture whose manifest the host refuses:
// it declares a route but serves no UI. It describes itself under its file
// name, so a copy can replace another plugin.
package main

import (
	"context"
	"os"
	"path/filepath"

	"github.com/beewii/rag/pkg/pluginsdk"
)

type fixture struct{}

func (fixture) Describe(context.Context) (pluginsdk.Descriptor, error) {
	return pluginsdk.Descriptor{
		Name:    filepath.Base(os.Args[0]),
		Version: "0.0.0",
		Manifest: pluginsdk.Manifest{
			Routes:      []pluginsdk.Route{{Prefix: "/", Host: pluginsdk.RouteHostTenant, Access: pluginsdk.RouteAccessAdmin, Permission: "manage", FullDocument: true}},
			Permissions: []pluginsdk.Permission{{Key: "manage", DefaultRoles: []string{pluginsdk.RoleTenantOwner}}},
		},
	}, nil
}

func main() { pluginsdk.Serve(fixture{}) }
