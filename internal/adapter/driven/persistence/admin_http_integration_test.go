//go:build integration

package persistence

import (
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	httpadapter "github.com/kvitrvn/go-saas/internal/adapter/driving/http"
	authservice "github.com/kvitrvn/go-saas/internal/core/auth/service"
	platformservice "github.com/kvitrvn/go-saas/internal/core/platform/service"
	tenantdomain "github.com/kvitrvn/go-saas/internal/core/tenancy/domain"
	tenantservice "github.com/kvitrvn/go-saas/internal/core/tenancy/service"
)

func TestAdminHTTPCreatesTenantAndAccountWithCache(t *testing.T) {
	fixture := newPlatformStoreFixture(t)
	ctx := t.Context()
	pool := fixture.store.pool
	sessions := NewSessionStore(pool)
	auth, err := authservice.New(authservice.Dependencies{
		Users: fixture.userStore, Sessions: sessions,
		AuthRequests: NewAuthRequestStore(pool), Handoffs: NewHandoffStore(pool),
		Standalone: true, Development: true,
	}, time.Hour, 10*time.Minute, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	tenancy := tenantservice.New(NewTenancyStore(pool))
	handler := httpadapter.NewHandler(httpadapter.Options{
		Auth: auth, Tenancy: tenancy, Platform: platformservice.New(fixture.store, "app.localhost"),
		BaseURL: "http://app.localhost", TenantCacheTTL: 5 * time.Second,
		Standalone: true, TenantConsoleWrites: true, Development: true,
	})
	seedSession := func(hostname, tenantID string) *http.Cookie {
		t.Helper()
		token := sha256.Sum256([]byte("test-session:" + hostname))
		hash := sha256.Sum256(token[:])
		now := time.Now().UTC()
		if err := sessions.RotateForHost(
			ctx, fixture.actor.ID, hostname, tenantID, "oidc", hash[:], nil, now, now.Add(time.Hour),
		); err != nil {
			t.Fatalf("seed %s session: %v", hostname, err)
		}
		return &http.Cookie{Name: "session", Value: base64.RawURLEncoding.EncodeToString(token[:])}
	}
	post := func(rawURL string, cookie *http.Cookie, form url.Values) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, rawURL, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", req.URL.Scheme+"://"+req.URL.Host)
		req.Header.Set("X-Request-ID", "client-request")
		req.AddCookie(cookie)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		if response.Code != http.StatusSeeOther {
			t.Fatalf("POST %s status=%d: %s", req.URL.Path, response.Code, response.Body)
		}
		if id := response.Header().Get("X-Request-ID"); !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(id) {
			t.Fatalf("POST %s request ID=%q", req.URL.Path, id)
		}
		return response
	}

	tenantResponse := post("http://app.localhost/platform/tenants", seedSession("app.localhost", ""), url.Values{
		"slug": {"created"}, "name": {"Created tenant"},
		"domain": {"created.localhost"}, "owner_email": {fixture.actor.Email},
	})
	if location := tenantResponse.Header().Get("Location"); location != "/platform" {
		t.Fatalf("tenant creation location=%q", location)
	}
	tenantRequestID := tenantResponse.Header().Get("X-Request-ID")
	var tenantID string
	if err := fixture.owner.QueryRowContext(ctx, `
		SELECT t.id FROM tenants t JOIN tenant_domains d ON d.tenant_id = t.id
		WHERE t.slug = 'created' AND t.name = 'Created tenant' AND t.disabled_at IS NULL
		  AND d.hostname = 'created.localhost' AND d.disabled_at IS NULL`).Scan(&tenantID); err != nil {
		t.Fatalf("query created tenant and domain: %v", err)
	}
	accesses, err := fixture.userStore.ListPrincipalTenants(ctx, fixture.actor.ID)
	if err != nil || len(accesses) != 1 {
		t.Fatalf("owner accesses=%+v error=%v", accesses, err)
	}
	if accesses[0].TenantID != tenantID || accesses[0].TenantRole != string(tenantdomain.TenantRoleOwner) {
		t.Fatalf("owner access=%+v", accesses[0])
	}
	ownerID := accesses[0].UserID

	accountResponse := post("http://created.localhost/admin/accounts", seedSession("created.localhost", tenantID), url.Values{
		"email": {"new@example.com"}, "tenant_role": {"member"},
	})
	if location := accountResponse.Header().Get("Location"); location != "/admin/accounts" {
		t.Fatalf("account creation location=%q", location)
	}
	accountRequestID := accountResponse.Header().Get("X-Request-ID")
	if accountRequestID == tenantRequestID {
		t.Fatal("separate requests shared an audit ID")
	}
	actor := tenantdomain.Actor{TenantID: tenantID, UserID: ownerID, TenantRole: tenantdomain.TenantRoleOwner}
	accounts, err := tenancy.ListTenantAccounts(ctx, actor)
	if err != nil || len(accounts) != 2 {
		t.Fatalf("accounts=%+v error=%v", accounts, err)
	}
	var accountID string
	for _, account := range accounts {
		if account.Email == "new@example.com" {
			accountID = account.UserID
			if account.TenantID != tenantID || account.TenantRole != tenantdomain.TenantRoleMember ||
				account.Status != tenantdomain.StatusActive {
				t.Fatalf("created account=%+v", account)
			}
		}
	}
	if accountID == "" {
		t.Fatal("created account is missing")
	}
	for _, userID := range []string{ownerID, accountID} {
		var pending int
		if err := fixture.owner.QueryRowContext(ctx, `
			SELECT count(*) FROM access_email_outbox
			WHERE tenant_id = $1 AND user_id = $2 AND status = 'pending'`, tenantID, userID).
			Scan(&pending); err != nil || pending != 1 {
			t.Fatalf("pending access emails for %s=%d error=%v", userID, pending, err)
		}
	}

	var platformEvents int
	if err := fixture.owner.QueryRowContext(ctx, `
		SELECT count(*) FROM platform_events
		WHERE request_id = $1 AND actor_principal_id = $2
		  AND ((action = 'tenant.created' AND subject_id = $3)
		    OR (action = 'tenant_domain.created' AND subject_id = $3 || ':created.localhost'))`,
		tenantRequestID, fixture.actor.ID, tenantID).Scan(&platformEvents); err != nil || platformEvents != 2 {
		t.Fatalf("platform events matching HTTP request ID=%d error=%v", platformEvents, err)
	}
	events, err := tenancy.ListAuditEvents(ctx, actor, 10)
	if err != nil || len(events) != 4 {
		t.Fatalf("tenant audit events=%+v error=%v", events, err)
	}
	accountEvents := 0
	for _, event := range events {
		wantRequestID := tenantRequestID
		if event.Action == tenantdomain.EventAccountCreated && event.SubjectID == accountID {
			wantRequestID = accountRequestID
			accountEvents++
		}
		if event.RequestID != wantRequestID || event.ActorUserID != ownerID || event.TenantID != tenantID {
			t.Fatalf("audit event=%+v, want request ID=%q and actor=%q", event, wantRequestID, ownerID)
		}
	}
	if accountEvents != 1 {
		t.Fatalf("account creation audit events=%d, want 1", accountEvents)
	}
}
