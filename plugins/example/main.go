// Command example is the reference plugin bundled with RAG. It is part of
// the AGPL core: it describes itself and serves one page, a greeting stored in
// its tenant configuration and a write-only token stored as a secret. It builds
// against the plugin SDK only and ships its own catalogs.
package main

import (
	"context"
	"embed"
	"fmt"
	"io/fs"
	"os"

	"github.com/beewii/rag/pkg/pluginsdk"
)

// locales holds the UI copy of the plugin, one catalog per language.
//
//go:embed locales/*.json
var locales embed.FS

type example struct{}

func (example) Describe(context.Context) (pluginsdk.Descriptor, error) {
	return pluginsdk.Descriptor{
		Name:        "example",
		Version:     "0.1.0",
		DisplayName: "Example plugin",
		Description: "Reference plugin bundled with RAG: a greeting setting and a write-only token.",
		// A tenant plugin with one page in the tenant administration space,
		// granted to the tenant owner by default.
		Manifest: pluginsdk.Manifest{
			Scope:       pluginsdk.ScopeTenant,
			Routes:      []pluginsdk.Route{{Prefix: "/", Host: pluginsdk.RouteHostTenant, Access: pluginsdk.RouteAccessAdmin, Permission: "settings.manage", FullDocument: true}},
			Permissions: []pluginsdk.Permission{{Key: "settings.manage", DefaultRoles: []string{pluginsdk.RoleTenantOwner}}},
		},
	}, nil
}

// loadCatalogs reads the embedded catalogs.
func loadCatalogs() (*pluginsdk.Catalogs, error) {
	files, err := fs.Sub(locales, "locales")
	if err != nil {
		return nil, err
	}
	return pluginsdk.LoadCatalogs(files)
}

func main() {
	catalogs, err := loadCatalogs()
	if err != nil {
		fmt.Fprintln(os.Stderr, "load catalogs:", err)
		os.Exit(1)
	}
	pluginsdk.ServeWithUI(example{}, newUI(catalogs))
}
