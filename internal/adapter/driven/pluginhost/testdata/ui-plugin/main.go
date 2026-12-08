// Command ui-plugin is a test fixture that serves a UI through
// pluginsdk.ServeWithUI, echoing what the host states about each request.
package main

import (
	"context"
	"io"
	"net/http"

	"github.com/beewii/rag/pkg/pluginsdk"
)

type fixture struct{}

func (fixture) Describe(context.Context) (pluginsdk.Descriptor, error) {
	return pluginsdk.Descriptor{Name: "ui-plugin", Version: "0.0.0", Manifest: pluginsdk.Manifest{
		Routes: []pluginsdk.Route{{Prefix: "/", Host: pluginsdk.RouteHostTenant, Access: pluginsdk.RouteAccessAdmin, FullDocument: true}},
	}}, nil
}

func main() {
	pluginsdk.ServeWithUI(fixture{}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		request := pluginsdk.RequestFromContext(r.Context())
		_, _ = io.WriteString(w, "ui-plugin "+r.URL.Path+" tenant="+request.TenantID+" base="+request.BasePath)
	}))
}
