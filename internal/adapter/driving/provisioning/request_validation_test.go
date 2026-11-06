package provisioning

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"regexp"
	"strings"
	"testing"

	authdomain "github.com/kvitrvn/go-saas/internal/core/auth/domain"
)

func TestProvisioningRequestIDSelectionAndLogCorrelation(t *testing.T) {
	const valid = "0123456789abcdef0123456789abcdef"
	cases := []struct {
		name   string
		values []string
		echoed bool
	}{
		{"valid", []string{valid}, true},
		{"zeros", []string{strings.Repeat("0", 32)}, true},
		{"absent", nil, false},
		{"empty", []string{""}, false},
		{"uppercase", []string{strings.ToUpper(valid)}, false},
		{"short", []string{valid[:31]}, false},
		{"long", []string{valid + "0"}, false},
		{"nonhex", []string{strings.Repeat("g", 32)}, false},
		{"unicode", []string{strings.Repeat("é", 16)}, false},
		{"padded", []string{" " + valid + " "}, false},
		{"multiple", []string{valid, valid}, false},
		{"combined", []string{valid + ", " + valid}, false},
		{"private-input", []string{"private@example.test"}, false},
	}
	generated := map[string]bool{}
	for _, status := range []int{200, 400, 403, 404, 500} {
		for _, tc := range cases {
			t.Run(http.StatusText(status)+"/"+tc.name, func(t *testing.T) {
				var logs bytes.Buffer
				h := &handler{logger: slog.New(slog.NewJSONHandler(&logs, nil))}
				var contextID any
				wrapped := h.requestContext(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					contextID = r.Context().Value(requestIDKey)
					h.logger.InfoContext(r.Context(), "downstream operation", "request_id", contextID)
					w.WriteHeader(status)
				}))
				req := httptest.NewRequest("GET", "/v1/manifest", nil)
				for _, value := range tc.values {
					req.Header.Add("X-Request-ID", value)
				}
				response := httptest.NewRecorder()
				wrapped.ServeHTTP(response, req)
				values := response.Header().Values("X-Request-ID")
				if len(values) != 1 || !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(values[0]) {
					t.Fatal("invalid selected request ID")
				}
				id := values[0]
				if contextID != id || response.Code != status {
					t.Fatal("context/response mismatch")
				}
				if tc.echoed {
					if id != tc.values[0] {
						t.Fatal("valid ID was replaced")
					}
				} else {
					if generated[id] {
						t.Fatal("generated ID was reused")
					}
					generated[id] = true
					for _, rejected := range tc.values {
						if id == rejected {
							t.Fatal("rejected ID was echoed")
						}
					}
				}
				decoder := json.NewDecoder(&logs)
				count := 0
				for {
					var entry map[string]any
					err := decoder.Decode(&entry)
					if errors.Is(err, io.EOF) {
						break
					}
					if err != nil {
						t.Fatal(err)
					}
					if entry["request_id"] != id {
						t.Fatal("log ID differs from response")
					}
					for _, value := range entry {
						if text, ok := value.(string); ok && !tc.echoed {
							for _, rejected := range tc.values {
								if rejected != "" && text == rejected {
									t.Fatal("rejected input leaked into logs")
								}
							}
						}
					}
					count++
				}
				if count != 2 {
					t.Fatal("missing correlated operation/request logs")
				}
			})
		}
	}
}

type recordingMemberProvisioner struct {
	calls     int
	requestID any
	account   authdomain.AccountProvisioning
	err       error
}

func (m *recordingMemberProvisioner) EnsureUser(ctx context.Context, actor authdomain.ProvisioningActor, account authdomain.AccountProvisioning, condition *authdomain.WriteCondition) (authdomain.User, error) {
	m.calls++
	m.account = account
	m.requestID = ctx.Value(requestIDKey)
	return authdomain.User{Email: account.Email, DisplayName: strings.TrimSpace(account.DisplayName), TenantRole: account.TenantRole}, m.err
}

func TestProvisioningDisplayNameRejectsNullAndPreservesClearing(t *testing.T) {
	for _, tc := range []struct {
		name, field, display, code string
		status                     int
	}{
		{name: "omitted", status: 200},
		{name: "empty", field: `,"display_name":""`, status: 200},
		{name: "blank", field: `,"display_name":"  "`, status: 200},
		{name: "string", field: `,"display_name":" Fixture "`, display: "Fixture", status: 200},
		{name: "null", field: `,"display_name":null`, code: "invalid_representation", status: 400},
		{name: "number", field: `,"display_name":42`, code: "invalid_json", status: 400},
		{name: "boolean", field: `,"display_name":false`, code: "invalid_json", status: 400},
		{name: "object", field: `,"display_name":{}`, code: "invalid_json", status: 400},
		{name: "array", field: `,"display_name":[]`, code: "invalid_json", status: 400},
		{name: "unknown", field: `,"extra":true`, code: "invalid_json", status: 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			members := &recordingMemberProvisioner{}
			h := NewHandler(Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Members: members, AllowedClientURIs: []string{allowedURI}})
			body := `{"email":"fixture@example.test","tenant_role":"member","status":"active"` + tc.field + `}`
			response := authorizedRequest(t, h, "PUT", "/v1/tenants/"+provisionTenant+"/members/"+provisionMember, body, "application/json", allowedURI)
			if response.Code != tc.status {
				t.Fatalf("status=%d want=%d", response.Code, tc.status)
			}
			if tc.status != 200 {
				var envelope struct {
					Error struct {
						Code string `json:"code"`
					} `json:"error"`
				}
				if json.Unmarshal(response.Body.Bytes(), &envelope) != nil || envelope.Error.Code != tc.code {
					t.Fatal("wrong error envelope")
				}
				if members.calls != 0 {
					t.Fatal("invalid input reached the write service")
				}
				return
			}
			if members.calls != 1 || strings.TrimSpace(members.account.DisplayName) != tc.display {
				t.Fatal("wrong member write")
			}
			want := map[string]string{"email": "fixture@example.test", "tenant_role": "member", "status": "active"}
			if tc.display != "" {
				want["display_name"] = tc.display
			}
			var got map[string]string
			if json.Unmarshal(response.Body.Bytes(), &got) != nil || !reflect.DeepEqual(got, want) {
				t.Fatal("wrong normalized representation")
			}
		})
	}
}

func TestProvisioningRequestIDReachesSuccessAndErrorPaths(t *testing.T) {
	const incoming = "abcdef0123456789abcdef0123456789"
	for _, tc := range []struct {
		name, method, path, body string
		authorized               bool
		serviceErr               error
		status                   int
	}{
		{name: "manifest", method: "GET", path: "/v1/manifest", authorized: true, status: 200},
		{name: "authorization", method: "GET", path: "/v1/manifest", status: 403},
		{name: "route", method: "GET", path: "/missing", authorized: true, status: 404},
		{name: "null", method: "PUT", path: "/v1/tenants/" + provisionTenant + "/members/" + provisionMember, body: `{"email":"fixture@example.test","tenant_role":"member","status":"active","display_name":null}`, authorized: true, status: 400},
		{name: "internal", method: "PUT", path: "/v1/tenants/" + provisionTenant + "/members/" + provisionMember, body: `{"email":"fixture@example.test","tenant_role":"member","status":"active"}`, authorized: true, serviceErr: errors.New("private backend detail"), status: 500},
		{name: "write", method: "PUT", path: "/v1/tenants/" + provisionTenant + "/members/" + provisionMember, body: `{"email":"fixture@example.test","tenant_role":"member","status":"active"}`, authorized: true, status: 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			members := &recordingMemberProvisioner{err: tc.serviceErr}
			h := NewHandler(Options{Logger: slog.New(slog.NewJSONHandler(&logs, nil)), Members: members, AllowedClientURIs: []string{allowedURI}})
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-Request-ID", incoming)
			if tc.authorized {
				uri, _ := url.Parse(allowedURI)
				req.TLS = &tls.ConnectionState{PeerCertificates: []*x509.Certificate{{URIs: []*url.URL{uri}}}}
			}
			response := httptest.NewRecorder()
			h.ServeHTTP(response, req)
			if response.Code != tc.status || response.Header().Get("X-Request-ID") != incoming {
				t.Fatal("wrong status or request ID")
			}
			if members.calls > 0 && members.requestID != incoming {
				t.Fatal("service context lost request ID")
			}
			if strings.Contains(logs.String(), "private backend detail") || strings.Contains(logs.String(), "fixture@example.test") {
				t.Fatal("private data leaked")
			}
			decoder := json.NewDecoder(&logs)
			count := 0
			for {
				var entry map[string]any
				err := decoder.Decode(&entry)
				if errors.Is(err, io.EOF) {
					break
				}
				if err != nil {
					t.Fatal(err)
				}
				if entry["request_id"] != incoming {
					t.Fatal("uncorrelated log")
				}
				count++
			}
			want := 1
			if tc.serviceErr != nil {
				want = 2
			}
			if count != want {
				t.Fatal("missing request or error log")
			}
		})
	}
}
