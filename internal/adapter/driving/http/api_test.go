package httpadapter

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	tenantdomain "github.com/beewii/rag/internal/core/tenancy/domain"
)

// recordingAPI stands for the retrieval API adapter: it records the tenant
// each request reached it with, and panics when told to.
type recordingAPI struct {
	tenants []string
	failed  int
	panics  bool
}

func (a *recordingAPI) ServeTenant(w http.ResponseWriter, _ *http.Request, tenantID string) {
	a.tenants = append(a.tenants, tenantID)
	if a.panics {
		panic("the API panicked")
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *recordingAPI) Fail(w http.ResponseWriter, _ *http.Request) {
	a.failed++
	w.WriteHeader(http.StatusInternalServerError)
}

func newAPIHandler(api *recordingAPI) http.Handler {
	tenancy := &fakeTenancy{tenants: map[string]tenantdomain.Tenant{"acme.app.localhost": {ID: "tenant-acme", Slug: "acme", Status: tenantdomain.StatusActive}}}
	return NewHandler(Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Auth: &fakeAuth{}, Tenancy: tenancy, API: api,
		BaseURL: "http://app.localhost:8080", Development: true, SessionTTL: time.Hour})
}

func TestAPIPathsReachTheAPIWithTheTenantOfTheHost(t *testing.T) {
	api := &recordingAPI{}
	handler := newAPIHandler(api)
	for _, tc := range []struct {
		host, path, tenant string
	}{
		{host: "acme.app.localhost:8080", path: "/api/v1/organizations/o/collections", tenant: "tenant-acme"},
		{host: "app.localhost:8080", path: "/api/v1/organizations/o/collections", tenant: ""},
		{host: "unknown.app.localhost:8080", path: "/api/v1/organizations/o/collections", tenant: ""},
		{host: "acme.app.localhost:8080", path: "/api", tenant: "tenant-acme"},
	} {
		request := httptest.NewRequest(http.MethodGet, tc.path, nil)
		request.Host = tc.host
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		if got := api.tenants[len(api.tenants)-1]; got != tc.tenant || recorder.Code != http.StatusNoContent {
			t.Errorf("%s%s reached the API with %q, status %d", tc.host, tc.path, got, recorder.Code)
		}
		// The common protections stay on.
		if recorder.Header().Get("Cache-Control") != "no-store" || recorder.Header().Get("X-Content-Type-Options") != "nosniff" || recorder.Header().Get("X-Request-ID") == "" || recorder.Header().Get("Set-Cookie") != "" {
			t.Errorf("%s%s headers = %v", tc.host, tc.path, recorder.Header())
		}
	}
	// A web path is not an API path.
	request := httptest.NewRequest(http.MethodGet, "/apis", nil)
	request.Host = "acme.app.localhost:8080"
	before := len(api.tenants)
	handler.ServeHTTP(httptest.NewRecorder(), request)
	if len(api.tenants) != before {
		t.Fatal("/apis reached the API")
	}
}

func TestAPIRequestsStayUnderTheCommonMiddleware(t *testing.T) {
	api := &recordingAPI{}
	handler := newAPIHandler(api)
	// A cross-origin browser request is refused before the API, and the
	// refusal is not stored.
	request := httptest.NewRequest(http.MethodPost, "/api/v1/organizations/o/retrieve", strings.NewReader("{}"))
	request.Host = "acme.app.localhost:8080"
	request.Header.Set("Sec-Fetch-Site", "cross-site")
	request.Header.Set("Origin", "https://evil.example")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusForbidden || len(api.tenants) != 0 || recorder.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("cross-origin request = %d, reached %v, headers %v", recorder.Code, api.tenants, recorder.Header())
	}
	// A server-to-server request, with no browser header, passes.
	request = httptest.NewRequest(http.MethodPost, "/api/v1/organizations/o/retrieve", strings.NewReader("{}"))
	request.Host = "acme.app.localhost:8080"
	recorder = httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusNoContent || len(api.tenants) != 1 {
		t.Fatalf("server request = %d, reached %v", recorder.Code, api.tenants)
	}
	// A panic the API lets through is still recovered.
	api.panics = true
	request = httptest.NewRequest(http.MethodGet, "/api/v1/organizations/o/collections", nil)
	request.Host = "acme.app.localhost:8080"
	recorder = httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusInternalServerError || recorder.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("panic = %d, headers %v", recorder.Code, recorder.Header())
	}
}

func TestWithoutAnAPIApiPathsAreWebNotFound(t *testing.T) {
	tenancy := &fakeTenancy{tenants: map[string]tenantdomain.Tenant{"acme.app.localhost": {ID: "tenant-acme", Slug: "acme", Status: tenantdomain.StatusActive}}}
	handler := NewHandler(Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Auth: &fakeAuth{}, Tenancy: tenancy, BaseURL: "http://app.localhost:8080", Development: true, SessionTTL: time.Hour})
	request := httptest.NewRequest(http.MethodGet, "/api/v1/organizations/o/collections", nil)
	request.Host = "acme.app.localhost:8080"
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("status = %d", recorder.Code)
	}
}
