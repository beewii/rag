package httpadapter

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	authdomain "github.com/kvitrvn/go-saas/internal/core/auth/domain"
)

func TestMixedOwnershipControlsRoutesAndBothViewShapes(t *testing.T) {
	auth, tenancy := ownerFakes()
	ownership := map[string]string{"tenant": "control_plane", "tenant_domain": "control_plane", "member": "local", "organization": "control_plane", "organization_membership": "local"}
	h := NewHandler(Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Auth: auth, Tenancy: tenancy, BaseURL: "http://app.localhost:8080", Development: true, SessionTTL: time.Hour, Ownership: ownership})
	for _, fragment := range []bool{false, true} {
		for _, tc := range []struct {
			path string
			form bool
		}{{"/admin/accounts", true}, {"/admin", false}} {
			r := httptest.NewRequest("GET", "http://demo.localhost"+tc.path, nil)
			r.AddCookie(session())
			if fragment {
				r.Header.Set("HX-Request", "true")
			}
			res := httptest.NewRecorder()
			h.ServeHTTP(res, r)
			if res.Code != 200 || strings.Contains(res.Body.String(), `action="`+map[string]string{"/admin/accounts": "/admin/accounts", "/admin": "/admin/organizations"}[tc.path]+`"`) != tc.form {
				t.Fatalf("view %s fragment=%t: %d %s", tc.path, fragment, res.Code, res.Body)
			}
		}
	}
	before := tenancy.writes
	res := request(t, h, "POST", "http://demo.localhost/admin/organizations", strings.NewReader("slug=blocked&name=Blocked"), session())
	if res.Code != http.StatusForbidden || tenancy.writes != before {
		t.Fatal("external organization mutated locally")
	}
	res = request(t, h, "POST", "http://demo.localhost/admin/accounts/"+httpUserID+"/role", strings.NewReader("tenant_role=member"), session())
	if res.Code != http.StatusSeeOther || tenancy.writes != before+1 {
		t.Fatalf("local member write=%d writes=%d", res.Code, tenancy.writes)
	}
}

func TestMixedPlatformOwnershipHidesAndRejectsBootstrap(t *testing.T) {
	auth, tenancy := defaultFakes()
	auth.identity = authdomain.Identity{PrincipalID: "00000000-0000-0000-0000-000000000301", PlatformRole: "admin:platform"}
	platform := &recordingPlatform{}
	ownership := map[string]string{"tenant": "local", "tenant_domain": "local", "organization": "local", "member": "control_plane", "organization_membership": "local"}
	h := NewHandler(Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Auth: auth, Tenancy: tenancy, Platform: platform, Standalone: true, BaseURL: "http://app.localhost:8080", Development: true, SessionTTL: time.Hour, Ownership: ownership})
	for _, fragment := range []bool{false, true} {
		r := httptest.NewRequest("GET", "http://app.localhost:8080/platform", nil)
		r.AddCookie(session())
		if fragment {
			r.Header.Set("HX-Request", "true")
		}
		res := httptest.NewRecorder()
		h.ServeHTTP(res, r)
		if res.Code != 200 || strings.Contains(res.Body.String(), `action="/platform/tenants"`) || !strings.Contains(res.Body.String(), `action="/platform/tenants/`+httpTenantID+`/status"`) {
			t.Fatalf("mixed platform fragment=%t: %d %s", fragment, res.Code, res.Body)
		}
	}
	res := request(t, h, "POST", "http://app.localhost:8080/platform/tenants", strings.NewReader("name=Blocked&slug=blocked&owner_email=owner@example.test"), session())
	if res.Code != http.StatusForbidden || platform.creates != 0 {
		t.Fatalf("cross-resource bootstrap: %d creates=%d", res.Code, platform.creates)
	}
}
