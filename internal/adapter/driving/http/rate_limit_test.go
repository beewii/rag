package httpadapter

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
	"time"
)

func TestAuthRateLimiterEnforcesClientAndGlobalBounds(t *testing.T) {
	now := time.Date(2026, 8, 13, 12, 0, 0, 0, time.UTC)
	limiter := newAuthRateLimiter(2, 3, nil)
	limiter.now = func() time.Time { return now }

	if allowed, _ := limiter.allow(httpTenantID, "client-a"); !allowed {
		t.Fatal("first client-a request was refused")
	}
	if allowed, _ := limiter.allow(httpTenantID, "client-a"); !allowed {
		t.Fatal("second client-a request was refused")
	}
	if allowed, retry := limiter.allow(httpTenantID, "client-a"); allowed || retry <= 0 {
		t.Fatal("per-client limit was not enforced")
	}
	if allowed, _ := limiter.allow(httpTenantID, "client-b"); !allowed {
		t.Fatal("first client-b request was refused before the global limit")
	}
	if allowed, _ := limiter.allow(httpTenantID, "client-c"); allowed {
		t.Fatal("global limit was not enforced")
	}

	now = now.Add(authRateLimitWindow)
	if allowed, _ := limiter.allow(httpTenantID, "client-a"); !allowed {
		t.Fatal("limit did not reset after the window")
	}
}

// One tenant exhausting its budget must not affect another tenant, nor the
// shared application origin.
func TestAuthRateLimiterIsolatesTenants(t *testing.T) {
	now := time.Date(2026, 8, 13, 12, 0, 0, 0, time.UTC)
	limiter := newAuthRateLimiter(1, 1, nil)
	limiter.now = func() time.Time { return now }

	if allowed, _ := limiter.allow(httpTenantID, "client-a"); !allowed {
		t.Fatal("first tenant request was refused")
	}
	if allowed, _ := limiter.allow(httpTenantID, "client-b"); allowed {
		t.Fatal("the tenant budget was not enforced")
	}
	if allowed, _ := limiter.allow(otherHTTPTenantID, "client-a"); !allowed {
		t.Fatal("a second tenant was refused because of the first")
	}
	if allowed, _ := limiter.allow("", "client-a"); !allowed {
		t.Fatal("the base host was refused because of a tenant")
	}
}

func TestAuthRateLimiterReturnsTooManyRequests(t *testing.T) {
	limiter := newAuthRateLimiter(1, 1, nil)
	handler := limiter.middleware(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	request := httptest.NewRequest(http.MethodPost, "/sign-in/oidc", nil)

	first := httptest.NewRecorder()
	handler(first, request)
	if first.Code != http.StatusNoContent {
		t.Fatalf("first status = %d", first.Code)
	}
	second := httptest.NewRecorder()
	handler(second, request)
	if second.Code != http.StatusTooManyRequests || second.Header().Get("Retry-After") == "" {
		t.Fatalf("limited response = status %d headers %v", second.Code, second.Header())
	}
}

func TestAuthRateLimiterClientAddress(t *testing.T) {
	trusted := []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("fd00::/8")}
	tests := []struct {
		name       string
		trusted    []netip.Prefix
		remoteAddr string
		forwarded  []string
		want       string
	}{
		{name: "direct exposure ignores forwarding", remoteAddr: "203.0.113.7:4000", forwarded: []string{"198.51.100.1"}, want: "203.0.113.7"},
		{name: "untrusted peer ignores forwarding", trusted: trusted, remoteAddr: "203.0.113.7:4000", forwarded: []string{"198.51.100.1"}, want: "203.0.113.7"},
		{name: "trusted peer uses forwarded client", trusted: trusted, remoteAddr: "10.0.0.2:4000", forwarded: []string{"198.51.100.1"}, want: "198.51.100.1"},
		{name: "spoofed leftmost entry is ignored", trusted: trusted, remoteAddr: "10.0.0.2:4000", forwarded: []string{"192.0.2.99, 198.51.100.1"}, want: "198.51.100.1"},
		{name: "trusted hops are skipped", trusted: trusted, remoteAddr: "10.0.0.2:4000", forwarded: []string{"198.51.100.1, 10.0.0.3"}, want: "198.51.100.1"},
		{name: "repeated headers are joined", trusted: trusted, remoteAddr: "10.0.0.2:4000", forwarded: []string{"192.0.2.99", "198.51.100.1"}, want: "198.51.100.1"},
		{name: "missing header keeps the proxy", trusted: trusted, remoteAddr: "10.0.0.2:4000", want: "10.0.0.2"},
		{name: "garbage falls back to the socket peer", trusted: trusted, remoteAddr: "10.0.0.2:4000", forwarded: []string{"nonsense, 10.0.0.3"}, want: "10.0.0.2"},
		{name: "fully trusted chain falls back to the socket peer", trusted: trusted, remoteAddr: "10.0.0.2:4000", forwarded: []string{"10.9.9.9, 10.0.0.3"}, want: "10.0.0.2"},
		{name: "IPv6 client behind IPv6 proxy", trusted: trusted, remoteAddr: "[fd00::2]:4000", forwarded: []string{"2001:db8::1"}, want: "2001:db8::1"},
		{name: "IPv4-mapped peer matches IPv4 prefix", trusted: trusted, remoteAddr: "[::ffff:10.0.0.2]:4000", forwarded: []string{"198.51.100.1"}, want: "198.51.100.1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			limiter := newAuthRateLimiter(1, 1, tt.trusted)
			request := httptest.NewRequest(http.MethodPost, "/sign-in/oidc", nil)
			request.RemoteAddr = tt.remoteAddr
			for _, value := range tt.forwarded {
				request.Header.Add("X-Forwarded-For", value)
			}
			if got := limiter.clientAddress(request); got != tt.want {
				t.Fatalf("clientAddress() = %q, want %q", got, tt.want)
			}
		})
	}
}

// Behind a trusted proxy, one client exhausting its budget must not lock out
// the other clients sharing that proxy.
func TestAuthRateLimiterSeparatesClientsBehindTrustedProxy(t *testing.T) {
	limiter := newAuthRateLimiter(1, 10, []netip.Prefix{netip.MustParsePrefix("10.0.0.2/32")})
	handler := limiter.middleware(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	send := func(client string) int {
		request := httptest.NewRequest(http.MethodPost, "/sign-in/oidc", nil)
		request.RemoteAddr = "10.0.0.2:4000"
		request.Header.Set("X-Forwarded-For", client)
		recorder := httptest.NewRecorder()
		handler(recorder, request)
		return recorder.Code
	}
	if code := send("198.51.100.1"); code != http.StatusNoContent {
		t.Fatalf("first client status = %d", code)
	}
	if code := send("198.51.100.1"); code != http.StatusTooManyRequests {
		t.Fatalf("first client second status = %d, want 429", code)
	}
	if code := send("198.51.100.2"); code != http.StatusNoContent {
		t.Fatalf("second client status = %d, want it unaffected", code)
	}
}
