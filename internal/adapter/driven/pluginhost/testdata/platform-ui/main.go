// Command platform-ui is a test fixture: a platform plugin with a UI. It
// describes itself under its file name, so a copy can replace another plugin.
package main

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"

	"github.com/beewii/rag/pkg/pluginsdk"
)

type fixture struct{}

func (fixture) Describe(context.Context) (pluginsdk.Descriptor, error) {
	return pluginsdk.Descriptor{Name: filepath.Base(os.Args[0]), Version: "0.0.0", Manifest: pluginsdk.Manifest{
		Scope:       pluginsdk.ScopePlatform,
		Routes:      []pluginsdk.Route{{Prefix: "/", Host: pluginsdk.RouteHostBase, Access: pluginsdk.RouteAccessAdmin, Permission: "console", FullDocument: true}},
		Permissions: []pluginsdk.Permission{{Key: "console", DefaultRoles: []string{pluginsdk.RolePlatformAdmin}}},
	}}, nil
}

func main() {
	pluginsdk.ServeWithUI(fixture{}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		request := pluginsdk.RequestFromContext(r.Context())
		_, _ = io.WriteString(w, "platform-ui principal="+request.PrincipalID+" role="+request.PlatformRole)
	}))
}
