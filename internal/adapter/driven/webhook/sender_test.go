package webhook

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	core "github.com/kvitrvn/go-saas/internal/core/webhook"
)

func TestSignedDeliveryRotationAndRetry(t *testing.T) {
	secrets := []string{"whsec_" + base64.StdEncoding.EncodeToString([]byte(strings.Repeat("a", 32))), "whsec_" + base64.StdEncoding.EncodeToString([]byte(strings.Repeat("b", 32)))}
	var timestamps []string
	var mu sync.Mutex
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		body, _ := io.ReadAll(r.Body)
		if string(body) != `{"specversion":"1.0"}` || r.Method != "POST" || r.Header.Get("Content-Type") != "application/cloudevents+json" || r.Header.Get("Webhook-Id") != "event-id" {
			t.Error("wire profile mismatch")
		}
		timestamp := r.Header.Get("Webhook-Timestamp")
		timestamps = append(timestamps, timestamp)
		sigs := strings.Fields(r.Header.Get("Webhook-Signature"))
		expectedSecrets := secrets
		if len(timestamps) > 1 {
			expectedSecrets = secrets[1:]
		}
		if len(sigs) != len(expectedSecrets) {
			t.Error("missing overlap signature")
			return
		}
		for i, secret := range expectedSecrets {
			key, _ := base64.StdEncoding.DecodeString(strings.TrimPrefix(secret, "whsec_"))
			mac := hmac.New(sha256.New, key)
			_, _ = mac.Write([]byte("event-id." + timestamp + "." + string(body)))
			got, _ := base64.StdEncoding.DecodeString(strings.TrimPrefix(sigs[i], "v1,"))
			if !hmac.Equal(got, mac.Sum(nil)) {
				t.Error("invalid signature")
			}
		}
		if len(timestamps) == 1 {
			w.WriteHeader(503)
		} else {
			w.WriteHeader(204)
		}
	}))
	defer server.Close()
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	s := New(time.Second, roots)
	defer s.Close()
	d := core.Delivery{ID: "event-id", URL: server.URL, Secrets: secrets, Body: []byte(`{"specversion":"1.0"}`)}
	s.now = func() time.Time { return time.Unix(1000, 0) }
	if got := s.Send(t.Context(), d); got.Code != "http_503" || got.Permanent {
		t.Fatalf("transient=%+v", got)
	}
	d.Secrets = secrets[1:]
	s.now = func() time.Time { return time.Unix(4600, 0) }
	if got := s.Send(t.Context(), d); got.Code != "" {
		t.Fatal(got)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(timestamps) != 2 || timestamps[0] == timestamps[1] {
		t.Fatal("retry did not refresh timestamp")
	}
}

func TestDeliveryBoundsAndFailures(t *testing.T) {
	for _, tc := range []struct {
		name        string
		status      int
		large, slow bool
		want        string
		permanent   bool
	}{
		{"redirect", 302, false, false, "http_302", true},
		{"rejected", 400, false, false, "http_400", true},
		{"rate-limited", 429, false, false, "http_429", false},
		{"timeout-status", 408, false, false, "http_408", false},
		{"large", 200, true, false, "response_limit_or_read_failed", false},
		{"slow", 200, false, true, "transport_failed", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int64
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if tc.slow {
					<-r.Context().Done()
					return
				}
				w.Header().Set("Location", "/redirected")
				w.WriteHeader(tc.status)
				if tc.large {
					_, _ = io.WriteString(w, strings.Repeat("x", 65537))
				}
			}))
			defer server.Close()
			roots := x509.NewCertPool()
			roots.AddCert(server.Certificate())
			s := New(100*time.Millisecond, roots)
			defer s.Close()
			d := core.Delivery{ID: "id", URL: server.URL, Secrets: []string{"whsec_" + base64.StdEncoding.EncodeToString(make([]byte, 32))}}
			got := s.Send(t.Context(), d)
			if got.Code != tc.want || got.Permanent != tc.permanent {
				t.Fatalf("outcome=%+v", got)
			}
			if calls.Load() != 1 {
				t.Fatal("redirect followed or unexpected retry")
			}
		})
	}
	server := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("untrusted TLS reached handler") }))
	defer server.Close()
	s := New(time.Second, nil)
	defer s.Close()
	d := core.Delivery{URL: server.URL, Secrets: []string{"whsec_" + base64.StdEncoding.EncodeToString(make([]byte, 32))}}
	if got := s.Send(t.Context(), d); got.Code != "transport_failed" {
		t.Fatal("untrusted certificate accepted")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if got := s.Send(ctx, d); got.Code != "transport_failed" {
		t.Fatal("cancellation ignored")
	}
}
