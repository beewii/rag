package httpadapter

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/kvitrvn/go-saas/internal/core/auth/domain"
	authservice "github.com/kvitrvn/go-saas/internal/core/auth/service"
)

type logoutAuth struct {
	fakeAuth
	calls           int
	token, provider string
	err             error
}

func (f *logoutAuth) BackChannelLogout(_ context.Context, provider, token string) error {
	f.calls++
	f.token = token
	f.provider = provider
	return f.err
}

func TestBackChannelLogoutHTTP(t *testing.T) {
	for _, tt := range []struct {
		name, body, contentType, host, origin string
		err                                   error
		status, calls                         int
	}{
		{name: "valid without cookie", body: "logout_token=signed", status: 200, calls: 1},
		{name: "unknown form field", body: "logout_token=signed&extension=value", status: 200, calls: 1},
		{name: "replay", body: "logout_token=signed", err: domain.ErrInvalidLogout, status: 400, calls: 1},
		{name: "unconfigured", body: "logout_token=signed", err: authservice.ErrUnknownProvider, status: 404, calls: 1},
		{name: "database failure", body: "logout_token=signed", err: errors.New("database"), status: 500, calls: 1},
		{name: "missing", body: "other=signed", status: 400},
		{name: "duplicate", body: "logout_token=one&logout_token=two", status: 400},
		{name: "query is not body", status: 400},
		{name: "invalid encoding", body: "logout_token=%XX", status: 400},
		{name: "json", contentType: "application/json", body: `{"logout_token":"signed"}`, status: 400},
		{name: "large token", body: "logout_token=" + strings.Repeat("x", (16<<10)+1), status: 400},
		{name: "large form", body: "logout_token=signed&extra=" + strings.Repeat("x", 33<<10), status: 400},
		{name: "unknown host", host: "unknown.example", body: "logout_token=signed", status: 404},
		{name: "cross origin", origin: "https://evil.example", body: "logout_token=signed", status: 403},
	} {
		t.Run(tt.name, func(t *testing.T) {
			auth := &logoutAuth{err: tt.err}
			handler := NewHandler(Options{BaseURL: "https://app.example", Auth: auth})
			host := tt.host
			if host == "" {
				host = "app.example"
			}
			req := httptest.NewRequest(http.MethodPost, "https://"+host+"/oidc/backchannel-logout?logout_token=query", strings.NewReader(tt.body))
			ct := tt.contentType
			if ct == "" {
				ct = "application/x-www-form-urlencoded"
			}
			req.Header.Set("Content-Type", ct)
			if tt.origin != "" {
				req.Header.Set("Origin", tt.origin)
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != tt.status || auth.calls != tt.calls {
				t.Fatalf("status=%d calls=%d body=%s", rec.Code, auth.calls, rec.Body.String())
			}
			if rec.Header().Get("X-Request-ID") == "" || rec.Header().Get("X-Content-Type-Options") != "nosniff" {
				t.Fatal("missing middleware protection")
			}
			if tt.calls == 1 && (auth.token != "signed" || auth.provider != "oidc") {
				t.Fatal("wrong provider/token")
			}
		})
	}
}

func TestBackChannelLogoutRateLimit(t *testing.T) {
	auth := &logoutAuth{}
	handler := NewHandler(Options{BaseURL: "https://app.example", Auth: auth, AuthRateLimitPerClient: 1, AuthRateLimitGlobal: 2})
	for i, want := range []int{200, 429} {
		req := httptest.NewRequest("POST", "https://app.example/oidc/backchannel-logout", strings.NewReader(url.Values{"logout_token": {"signed"}}.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("request %d status=%d", i, rec.Code)
		}
	}
	if auth.calls != 1 {
		t.Fatal("rate limiter did not guard token verification")
	}
}
