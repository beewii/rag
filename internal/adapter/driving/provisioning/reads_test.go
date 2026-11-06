package provisioning

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/kvitrvn/go-saas/internal/core/tenancy/domain"
	"github.com/kvitrvn/go-saas/internal/core/tenancy/service"
)

type readStub struct {
	service.ProvisioningReadStore
	items []domain.Tenant
	page  domain.ReadPage
	calls int
	err   error
}

func (s *readStub) ReadTenant(context.Context, string) (domain.Tenant, error) {
	s.calls++
	return domain.Tenant{ID: provisionTenant, Slug: "fixture", Name: "Private name", Status: domain.StatusSuspended, UpdatedAt: time.UnixMicro(1790812800123456)}, s.err
}
func (s *readStub) ListProvisioningTenants(_ context.Context, page domain.ReadPage) ([]domain.Tenant, error) {
	s.calls++
	s.page = page
	return s.items, s.err
}

func TestReadHTTPPolicy(t *testing.T) {
	for _, tt := range []struct {
		path, method, code string
		status             int
		storeErr           error
		authorized         bool
	}{
		{"/v1/tenants/" + provisionTenant, "GET", "", 200, nil, true},
		{"/v1/tenants/" + provisionTenant, "GET", "not_found", 404, domain.ErrNotFound, true},
		{"/v1/tenants/" + provisionTenant, "GET", "internal_error", 500, errors.New("private database error"), true},
		{"/v1/tenants/" + provisionTenant, "GET", "client_certificate_rejected", 403, nil, false},
		{"/v1/tenants/" + provisionTenant, "HEAD", "not_found", 404, nil, true},
		{"/v1/tenants/invalid", "GET", "invalid_representation", 400, nil, true},
		{"/v1/tenants/private@example.test", "GET", "invalid_representation", 400, nil, true},
		{"/v1/tenants/invalid/members", "GET", "invalid_representation", 400, nil, true},
		{"/v1/tenants/" + provisionTenant + "/organizations/invalid", "GET", "invalid_representation", 400, nil, true},
		{"/v1/tenants/" + provisionTenant + "/organizations/invalid/members", "GET", "invalid_representation", 400, nil, true},
		{"/v1/tenants/" + provisionTenant + "/members/invalid", "GET", "invalid_representation", 400, nil, true},
		{"/v1/tenants/" + provisionTenant + "/organizations/" + provisionOrganization + "/members/invalid", "GET", "invalid_representation", 400, nil, true},
		{"/v1/tenants/" + provisionTenant + "/domains/private@example.test", "GET", "invalid_hostname", 400, nil, true},
		{"/v1/tenants/" + provisionTenant + "?filter=x", "GET", "invalid_parameter", 400, nil, true},
		{"/v1/tenants?filter=x", "GET", "invalid_parameter", 400, nil, true},
		{"/v1/tenants?limit=0", "GET", "invalid_parameter", 400, nil, true},
		{"/v1/tenants?limit=1001", "GET", "invalid_parameter", 400, nil, true},
		{"/v1/tenants?limit=1.5", "GET", "invalid_parameter", 400, nil, true},
		{"/v1/tenants?limit=-1", "GET", "invalid_parameter", 400, nil, true},
		{"/v1/tenants?limit=", "GET", "invalid_parameter", 400, nil, true},
		{"/v1/tenants?limit=1&limit=2", "GET", "invalid_parameter", 400, nil, true},
		{"/v1/tenants?cursor=", "GET", "invalid_cursor", 400, nil, true},
		{"/v1/tenants?cursor=bad", "GET", "invalid_cursor", 400, nil, true},
		{"/v1/tenants?cursor=a&cursor=b", "GET", "invalid_parameter", 400, nil, true},
		{"/v1/tenants?limit=%zz", "GET", "invalid_parameter", 400, nil, true},
	} {
		t.Run(tt.method+tt.path+tt.code, func(t *testing.T) {
			store := &readStub{err: tt.storeErr}
			var logs bytes.Buffer
			h := NewHandler(Options{Reads: service.NewProvisioningReader(store), CursorKey: bytes.Repeat([]byte{1}, 32), Logger: slog.New(slog.NewJSONHandler(&logs, nil)), AllowedClientURIs: []string{allowedURI}})
			uris := []string{}
			if tt.authorized {
				uris = append(uris, allowedURI)
			}
			res := authorizedRequest(t, h, tt.method, tt.path, "", "", uris...)
			if res.Code != tt.status {
				t.Fatalf("status=%d want=%d", res.Code, tt.status)
			}
			if !validRequestID(res.Header().Get("X-Request-ID")) {
				t.Fatal("missing request ID")
			}
			if tt.code != "" && !strings.Contains(res.Body.String(), `"code":"`+tt.code+`"`) {
				t.Fatal("wrong error code")
			}
			if tt.status == 200 {
				if res.Header().Get("ETag") != `W/"u-1790812800123456"` || res.Header().Get("Cache-Control") != "no-store" {
					t.Fatal("missing read headers")
				}
				if !strings.Contains(logs.String(), `"operation":"GET /v1/tenants/{tenantID}"`) {
					t.Fatal("GET audit operation not distinguished")
				}
			}
			for _, secret := range []string{"Private name", "private database error", "private@example.test", "filter=x", "cursor="} {
				if strings.Contains(logs.String(), secret) {
					t.Fatal("read diagnostics leaked private input")
				}
			}
			if tt.status < 500 && tt.status != 200 && tt.storeErr == nil && store.calls != 0 {
				t.Fatal("invalid request reached store")
			}
		})
	}
}

func TestListContinuationAndExpiry(t *testing.T) {
	key := bytes.Repeat([]byte{2}, 32)
	store := &readStub{items: []domain.Tenant{
		{ID: provisionTenant, UpdatedAt: time.UnixMicro(123456)},
		{ID: provisionOrganization, UpdatedAt: time.UnixMicro(654321)},
	}}
	h := NewHandler(Options{Reads: service.NewProvisioningReader(store), CursorKey: key, AllowedClientURIs: []string{allowedURI}})
	res := authorizedRequest(t, h, "GET", "/v1/tenants?limit=1", "", "", allowedURI)
	var page resourcePage
	if res.Code != 200 || json.Unmarshal(res.Body.Bytes(), &page) != nil || len(page.Items) != 1 || page.NextCursor == nil {
		t.Fatal("invalid first page")
	}
	if page.Items[0].Key["tenant_id"] != provisionTenant || page.Items[0].ETag != `W/"u-123456"` {
		t.Fatal("invalid item")
	}
	next := *page.NextCursor
	store.items = nil
	res = authorizedRequest(t, h, "GET", "/v1/tenants?limit=1&cursor="+next, "", "", allowedURI)
	if res.Code != 200 || store.page.After != provisionTenant || res.Body.String() != "{\"items\":[],\"next_cursor\":null}\n" {
		t.Fatal("invalid terminal page")
	}
	for _, path := range []string{
		"/v1/tenants?limit=2&cursor=" + next,
		"/v1/tenants/" + provisionTenant + "/members?limit=1&cursor=" + next,
		"/v1/tenants?limit=1&cursor=" + next + "x",
	} {
		if res := authorizedRequest(t, h, "GET", path, "", "", allowedURI); res.Code != 400 {
			t.Fatalf("invalid cursor accepted: %d", res.Code)
		}
	}
	expired := encodeListCursor(key, listCursor{Version: 1, Scope: "/v1/tenants", Limit: 1, After: provisionTenant, Expires: time.Now().Add(-time.Second).Unix()})
	if res := authorizedRequest(t, h, "GET", "/v1/tenants?limit=1&cursor="+expired, "", "", allowedURI); res.Code != 410 {
		t.Fatalf("expired cursor status=%d", res.Code)
	}
	other := NewHandler(Options{Reads: service.NewProvisioningReader(store), CursorKey: bytes.Repeat([]byte{3}, 32), AllowedClientURIs: []string{allowedURI}})
	if res := authorizedRequest(t, other, "GET", "/v1/tenants?limit=1&cursor="+next, "", "", allowedURI); res.Code != 400 {
		t.Fatal("other instance accepted cursor")
	}
	restarted := NewHandler(Options{Reads: service.NewProvisioningReader(store), CursorKey: key, AllowedClientURIs: []string{allowedURI}})
	if res := authorizedRequest(t, restarted, "GET", "/v1/tenants?limit=1&cursor="+next, "", "", allowedURI); res.Code != 200 {
		t.Fatal("same instance lost cursor")
	}
	for _, query := range []string{"", "?limit=1000"} {
		if res := authorizedRequest(t, h, "GET", "/v1/tenants"+query, "", "", allowedURI); res.Code != 200 {
			t.Fatal("valid page limit rejected")
		}
		expected := 100
		if query != "" {
			expected = 1000
		}
		if store.page.Limit != expected {
			t.Fatal("wrong effective limit")
		}
	}
}
