package provisioning

import (
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"github.com/kvitrvn/go-saas/internal/core/tenancy/domain"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"slices"
	"testing"
)

func TestManifestReturnsBuildAndContractVersionsWithoutStores(t *testing.T) {
	for _, tt := range []struct{ version, want string }{{"v1.2.3", "v1.2.3"}, {"dev", "dev"}, {"", "unknown"}, {" \t", "unknown"}} {
		t.Run(tt.want, func(t *testing.T) {
			h := NewHandler(Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), ApplicationVersion: tt.version, AllowedClientURIs: []string{allowedURI}})
			response := authorizedRequest(t, h, http.MethodGet, "/v1/manifest", "", "", allowedURI)
			media, _, err := mime.ParseMediaType(response.Header().Get("Content-Type"))
			if err != nil || response.Code != 200 || media != "application/json" || response.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("unexpected manifest status or headers: %d %v", response.Code, response.Header())
			}
			var got map[string]string
			if err := json.Unmarshal(response.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			want := map[string]string{"name": "go-saas", "version": tt.want, "contract_version": "0.1.0-draft.3"}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("manifest=%v want=%v", got, want)
			}
			if !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(response.Header().Get("X-Request-ID")) {
				t.Fatal("manifest bypassed request context")
			}
		})
	}
}

func TestManifestKeepsAuthorizationAndRouteBoundaries(t *testing.T) {
	h := NewHandler(Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), AllowedClientURIs: []string{allowedURI}})
	for _, uris := range [][]string{nil, {"spiffe://other/workload"}, {allowedURI, "spiffe://other/workload"}} {
		response := authorizedRequest(t, h, "GET", "/v1/manifest", "", "", uris...)
		if response.Code != 403 {
			t.Fatalf("unauthorized manifest status=%d", response.Code)
		}
	}
	for _, cert := range []*x509.Certificate{nil, {Subject: pkix.Name{CommonName: allowedURI}}} {
		req := httptest.NewRequest("GET", "/v1/manifest", nil)
		req.Header.Set("X-Forwarded-Client-Cert", allowedURI)
		req.Header.Set("Authorization", "Bearer ignored")
		req.Header.Set("Cookie", "session=ignored")
		if cert != nil {
			req.TLS = &tls.ConnectionState{PeerCertificates: []*x509.Certificate{cert}}
		}
		response := httptest.NewRecorder()
		h.ServeHTTP(response, req)
		if response.Code != 403 {
			t.Fatal("certificate or forwarded headers bypassed authorization")
		}
	}
	for _, tt := range []struct{ method, path string }{{"PUT", "/v1/manifest"}, {"POST", "/v1/manifest"}, {"GET", "/manifest"}, {"GET", "/v2/manifest"}} {
		response := authorizedRequest(t, h, tt.method, tt.path, "", "", allowedURI)
		if response.Code != 404 {
			t.Fatalf("unsupported route %s %s status=%d", tt.method, tt.path, response.Code)
		}
	}
}

func TestFullManifestDescribesMountedResourcesAndActualPermissions(t *testing.T) {
	h := NewHandler(Options{ApplicationVersion: "test", ApplicationCommit: "abc123", AllowedClientURIs: []string{allowedURI}})
	response := authorizedRequest(t, h, "GET", "/v1/manifest?profile="+ManifestProfile, "", "", allowedURI)
	var got fullManifest
	if err := json.Unmarshal(response.Body.Bytes(), &got); err != nil || response.Code != 200 {
		t.Fatalf("manifest %d: %s", response.Code, response.Body)
	}
	if got.Commit != "abc123" || got.Profile != ManifestProfile || len(got.Resources) != 6 || len(got.Authorization) != 2 {
		t.Fatalf("manifest=%+v", got)
	}
	events := map[string]bool{}
	for _, resource := range got.Resources {
		if resource.Ownership != "control_plane" || len(resource.Keys) == 0 || resource.UnitPath == resource.CollectionPath {
			t.Fatalf("resource=%+v", resource)
		}
		for _, event := range resource.EventTypes {
			events[event] = true
		}
	}
	if len(events) != len(got.EventTypes) {
		t.Fatal("event catalogue drift")
	}
	for _, scope := range got.Authorization {
		if scope.Model != "closed" {
			t.Fatal("custom roles incorrectly advertised")
		}
		for _, role := range scope.Roles {
			for _, permission := range append(append([]domain.Permission{}, scope.Permissions...), domain.Permission("unknown")) {
				permits := domain.TenantRole(role.Name).Permits(permission)
				if scope.Scope == "organization" {
					permits = domain.OrganizationRole(role.Name).Permits(permission)
				}
				if slices.Contains(role.Permissions, permission) != permits {
					t.Fatal("manifest grants differ from authorization")
				}
			}
		}
	}
	for _, query := range []string{"profile=unknown", "profile=", "profile=go-saas-v1&profile=go-saas-v1", "other=x", "profile=go-saas-v1&other=x", "profile=%ZZ"} {
		if res := authorizedRequest(t, h, "GET", "/v1/manifest?"+query, "", "", allowedURI); res.Code != 400 {
			t.Fatalf("query %s: %d", query, res.Code)
		}
	}
	if res := authorizedRequest(t, h, "HEAD", "/v1/manifest?profile="+ManifestProfile, "", "", allowedURI); res.Code != 404 {
		t.Fatal("HEAD exposed manifest")
	}
	if res := authorizedRequest(t, h, "GET", "/v1/manifest?profile="+ManifestProfile, "", "", "spiffe://other"); res.Code != 403 {
		t.Fatal("full manifest bypassed authorization")
	}
	limited := NewHandler(Options{AllowedClientURIs: []string{allowedURI}, RateLimitPerURI: 1})
	for _, status := range []int{200, 429} {
		if res := authorizedRequest(t, limited, "GET", "/v1/manifest?profile="+ManifestProfile, "", "", allowedURI); res.Code != status {
			t.Fatal("full manifest bypassed limiter")
		}
	}
}
