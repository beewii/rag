package httpadapter

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	tenantdomain "github.com/kvitrvn/go-saas/internal/core/tenancy/domain"
)

func TestAdminCreateAccountWithAndWithoutCache(t *testing.T) {
	for _, ttl := range []time.Duration{0, 5 * time.Second} {
		for _, tt := range []struct {
			name      string
			role      tenantdomain.TenantRole
			ownership string
			status    int
		}{
			{name: "allowed", role: tenantdomain.TenantRoleOwner, ownership: "local", status: http.StatusSeeOther},
			{name: "no permission", role: tenantdomain.TenantRoleMember, ownership: "local", status: http.StatusForbidden},
			{name: "control plane", role: tenantdomain.TenantRoleOwner, ownership: "control_plane", status: http.StatusForbidden},
		} {
			for _, mode := range []string{"document", "fragment"} {
				t.Run(tt.name+"/"+ttl.String()+"/"+mode, func(t *testing.T) {
					auth, tenancy := defaultFakes()
					auth.identity.TenantRole = string(tt.role)
					calls := 0
					var actor tenantdomain.Actor
					creator := &accountCreatingResolver{
						tenancyResolver: tenancy,
						createAccount: func(_ context.Context, gotActor tenantdomain.Actor, email string, role tenantdomain.TenantRole) (tenantdomain.Account, error) {
							calls++
							actor = gotActor
							if email != "new@example.com" || role != tenantdomain.TenantRoleMember {
								t.Fatalf("email=%q role=%q", email, role)
							}
							return tenantdomain.Account{Email: email, TenantRole: role}, nil
						},
					}
					handler := NewHandler(Options{
						Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
						Auth:   auth, Tenancy: creator, BaseURL: "http://app.localhost:8080",
						TenantCacheTTL: ttl, TenantConsoleWrites: true, Development: true,
						Ownership: map[string]string{"member": tt.ownership},
					})
					req := httptest.NewRequest(http.MethodPost, "http://demo.localhost/admin/accounts",
						strings.NewReader("email=new%40example.com&tenant_role=member"))
					req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
					req.Header.Set("Sec-Fetch-Site", "same-origin")
					req.AddCookie(session())
					if mode == "fragment" {
						req.Header.Set("HX-Request", "true")
					}
					response := httptest.NewRecorder()
					handler.ServeHTTP(response, req)
					if response.Code != tt.status {
						t.Fatalf("status=%d, want %d: %s", response.Code, tt.status, response.Body)
					}
					if tt.status == http.StatusSeeOther {
						if calls != 1 || response.Header().Get("Location") != "/admin/accounts" {
							t.Fatalf("calls=%d location=%q", calls, response.Header().Get("Location"))
						}
						wantActor := tenantdomain.Actor{
							RequestID: response.Header().Get("X-Request-ID"), TenantID: httpTenantID,
							UserID: httpUserID, TenantRole: tenantdomain.TenantRoleOwner,
						}
						if actor != wantActor {
							t.Fatalf("actor=%+v, want %+v", actor, wantActor)
						}
						return
					}
					if calls != 0 {
						t.Fatalf("forbidden creation called the service %d times", calls)
					}
					body := response.Body.String()
					if strings.HasPrefix(body, "<!doctype html>") != (mode == "document") ||
						!strings.Contains(body, "main-content") {
						t.Fatalf("unexpected %s response: %s", mode, body)
					}
					if tt.ownership == "control_plane" && !strings.Contains(body, "control plane") {
						t.Fatalf("response did not explain control-plane ownership: %s", body)
					}
				})
			}
		}
	}
}
