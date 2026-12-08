package httpadapter

import (
	"bytes"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/beewii/rag/pkg/pluginsdk"
)

func TestRouteMuxRecordsFirstSegments(t *testing.T) {
	mux := newRouteMux()
	noop := func(http.ResponseWriter, *http.Request) {}
	for _, pattern := range []string{"GET /{$}", "/", "GET /auth/complete", "POST /tenants/{tenantID}/select", "/oidc/continue"} {
		mux.HandleFunc(pattern, noop)
	}
	mux.Handle("GET /assets/", http.NotFoundHandler())
	for path, want := range map[string]bool{"/auth": true, "/tenants": true, "/oidc": true, "/assets": true, "/billing": false, "/authx": false} {
		if got := mux.routes(path); got != want {
			t.Errorf("routes(%q) = %t, want %t", path, got, want)
		}
	}
	wildcard := newRouteMux()
	wildcard.HandleFunc("GET /{slug}/page", noop)
	if !wildcard.routes("/billing") {
		t.Error("a wildcard first segment covers every path")
	}
}

// A namespace whose only host route is a named child, such as
// /checkout/complete, is not claimed by a plugin, even absent from
// reservedPluginPaths.
func TestDirectClaimOnANamespaceWithANamedChildIsRefused(t *testing.T) {
	var logs bytes.Buffer
	base := pluginsdk.RouteHostBase
	h := &handler{
		logger:    slog.New(slog.NewTextHandler(&logs, nil)),
		plugins:   &fakePluginHost{plugins: []PluginInfo{platformPlugin("site", anonymous("/checkout", base), anonymous("/pricing", base))}},
		baseMux:   newRouteMux(),
		tenantMux: newRouteMux(),
	}
	h.baseMux.HandleFunc("GET /checkout/complete", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "host") })
	h.registerPublicPluginRoutes(newAuthRateLimiter(30, 100, nil))
	if !strings.Contains(logs.String(), `plugin=site host=base path=/checkout reason="the host routes this path"`) {
		t.Fatalf("claim not refused:\n%s", logs.String())
	}
	for path, want := range map[string]string{"/checkout": "", "/checkout/other": "", "/checkout/complete": "GET /checkout/complete", "/pricing": "/pricing"} {
		if _, pattern := h.baseMux.Handler(httptest.NewRequest(http.MethodGet, "http://app.localhost"+path, nil)); pattern != want {
			t.Errorf("%s routed by %q, want %q", path, pattern, want)
		}
	}
	if h.baseMux.routes("/pricing") {
		t.Error("a plugin route counts as a host route")
	}
}
