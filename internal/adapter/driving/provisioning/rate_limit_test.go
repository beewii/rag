package provisioning

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestRateLimitWindowAndIndependentURIs(t *testing.T) {
	now := time.Unix(100, 0)
	l := newRateLimiter(1, 2*time.Second)
	l.now = func() time.Time { return now }
	if l.allow("first") != 0 || l.allow("first") != 2*time.Second {
		t.Fatal("first URI did not exhaust its budget")
	}
	now = now.Add(500 * time.Millisecond)
	if l.allow("second") != 0 || l.allow("first") != 1500*time.Millisecond {
		t.Fatal("independent URI or remaining delay is incorrect")
	}
	now = now.Add(1500 * time.Millisecond)
	if l.allow("first") != 0 || l.allow("second") != 500*time.Millisecond {
		t.Fatal("URI windows must reset independently at their deadline")
	}
	if l.allow("first") != 2*time.Second {
		t.Fatal("renewed window did not consume a request")
	}
}

func TestRateLimitConcurrentRequests(t *testing.T) {
	l := newRateLimiter(17, time.Minute)
	l.now = func() time.Time { return time.Unix(100, 0) }
	var accepted atomic.Int32
	var wg sync.WaitGroup
	start := make(chan struct{})
	for range 100 {
		wg.Go(func() {
			<-start
			if l.allow(allowedURI) == 0 {
				accepted.Add(1)
			}
		})
	}
	close(start)
	wg.Wait()
	if got := accepted.Load(); got != 17 {
		t.Fatalf("accepted %d concurrent requests, want 17", got)
	}
}

func TestRateLimitUsesAuthorizedURIAndPreventsAllWrites(t *testing.T) {
	var logs bytes.Buffer
	h := NewHandler(Options{Logger: slog.New(slog.NewJSONHandler(&logs, nil)), AllowedClientURIs: []string{allowedURI, allowedURI + "-second"}, RateLimitPerURI: 1, RateLimitWindow: time.Minute})
	for _, uris := range [][]string{nil, {allowedURI + "-unknown"}, {allowedURI, allowedURI + "-second"}} {
		if response := authorizedRequest(t, h, "GET", "/v1/manifest", "", "", uris...); response.Code != 403 {
			t.Fatal("unauthorized request must fail before rate limiting")
		}
	}
	if response := authorizedRequest(t, h, "GET", "/v1/manifest", "", "", allowedURI); response.Code != 200 {
		t.Fatal("unauthorized requests consumed an authorized budget")
	}
	const id = "0123456789abcdef0123456789abcdef"
	tenant := "/v1/tenants/" + provisionTenant
	for _, path := range []string{tenant, tenant + "/domains/fixture.localhost", tenant + "/organizations/" + provisionOrganization, tenant + "/members/" + provisionMember, tenant + "/organizations/" + provisionOrganization + "/members/" + provisionMember} {
		logs.Reset()
		req := httptest.NewRequest("PUT", path, nil)
		req.Body = unreadRateLimitedBody{t}
		uri, _ := url.Parse(allowedURI)
		// A new certificate object and a different peer still share the URI budget.
		req.TLS = &tls.ConnectionState{PeerCertificates: []*x509.Certificate{{URIs: []*url.URL{uri}}}}
		req.RemoteAddr = "192.0.2.2:1234"
		req.Header.Set("X-Forwarded-For", "192.0.2.3")
		req.Header.Set("X-Forwarded-Client-Cert", allowedURI+"-second")
		req.Header.Set("X-Request-ID", id)
		res := httptest.NewRecorder()
		h.ServeHTTP(res, req)
		seconds, err := strconv.Atoi(res.Header().Get("Retry-After"))
		if res.Code != 429 || err != nil || seconds < 1 || seconds > 60 || res.Header().Get("X-Request-ID") != id || res.Header().Get("Content-Type") != "application/json; charset=utf-8" {
			t.Fatalf("invalid rate-limit response: status %d, headers %v", res.Code, res.Header())
		}
		var body struct{ Error struct{ Code string } }
		if json.Unmarshal(res.Body.Bytes(), &body) != nil || body.Error.Code != "rate_limited" {
			t.Fatal("invalid rate-limit error envelope")
		}
		var entry map[string]any
		if json.Unmarshal(logs.Bytes(), &entry) != nil || entry["request_id"] != id || entry["status"] != float64(429) || entry["client_uri_san"] != allowedURI {
			t.Fatal("rate-limit response lacks a correlated audit log")
		}
	}
	if res := authorizedRequest(t, h, "GET", "/v1/manifest", "", "", allowedURI+"-second"); res.Code != 200 {
		t.Fatal("second URI shares the exhausted budget")
	}
}

type unreadRateLimitedBody struct{ t *testing.T }

func (b unreadRateLimitedBody) Read([]byte) (int, error) {
	b.t.Error("rate-limited request body was read")
	return 0, io.EOF
}
func (unreadRateLimitedBody) Close() error { return nil }

func TestRateLimitRetryAfterRoundingAndRecovery(t *testing.T) {
	now := time.Unix(100, 0)
	l := newRateLimiter(1, 2*time.Second)
	l.now = func() time.Time { return now }
	h := &handler{allowed: allowedURISet([]string{allowedURI})}
	wrapped := h.authorize(l.middleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) })))
	request := func() *httptest.ResponseRecorder {
		return authorizedRequest(t, wrapped, "GET", "/v1/manifest", "", "", allowedURI)
	}
	if request().Code != 204 {
		t.Fatal("initial request rejected")
	}
	for _, tc := range []struct {
		advance time.Duration
		delay   string
	}{{time.Millisecond, "2"}, {999 * time.Millisecond, "1"}, {999 * time.Millisecond, "1"}} {
		now = now.Add(tc.advance)
		res := request()
		if res.Code != 429 || res.Header().Get("Retry-After") != tc.delay {
			t.Fatal("Retry-After must round the remaining time up to positive seconds")
		}
	}
	now = now.Add(time.Millisecond)
	if res := request(); res.Code != 204 || res.Header().Get("Retry-After") != "" {
		t.Fatal("rejected requests extended the window or recovery kept Retry-After")
	}
}
