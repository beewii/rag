package provisioning

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	core "github.com/kvitrvn/go-saas/internal/core/webhook"
)

type subscriptionStub struct {
	calls int
	item  core.Subscription
}

func (s *subscriptionStub) Ensure(_ context.Context, v core.Subscription, _ []string, c *core.Condition) (core.Subscription, error) {
	s.calls++
	if c != nil {
		return core.Subscription{}, core.ErrPrecondition
	}
	v.UpdatedAt = time.Unix(1, 0)
	s.item = v
	return v, nil
}
func (s *subscriptionStub) Read(context.Context, string) (core.Subscription, error) {
	s.calls++
	return s.item, nil
}
func (s *subscriptionStub) List(context.Context, string, int) ([]core.Subscription, error) {
	s.calls++
	return []core.Subscription{s.item}, nil
}
func (s *subscriptionStub) Status(context.Context, string) (core.Status, error) {
	s.calls++
	return core.Status{}, nil
}

func TestWebhookRoutesProtectSecretsAndAuthorization(t *testing.T) {
	key := "whsec_" + base64.StdEncoding.EncodeToString(make([]byte, 32))
	body := `{"url":"https://receiver.example/hook","status":"active","secrets":["` + key + `"]}`
	const path = "/v1/webhook-subscriptions/c0000000-0000-0000-0000-000000000001"
	for _, method := range []string{"PUT", "GET"} {
		s := &subscriptionStub{}
		h := NewHandler(Options{Webhooks: core.NewService(s), AllowedClientURIs: []string{allowedURI}})
		res := authorizedRequest(t, h, method, path, body, "application/json")
		if res.Code != 403 || s.calls != 0 {
			t.Fatal("subscription bypassed authorization")
		}
	}
	s := &subscriptionStub{}
	var logs bytes.Buffer
	h := NewHandler(Options{Webhooks: core.NewService(s), CursorKey: bytes.Repeat([]byte{1}, 32), AllowedClientURIs: []string{allowedURI}, Logger: slog.New(slog.NewJSONHandler(&logs, nil))})
	for _, tc := range []struct {
		method, path, body string
		status             int
	}{
		{"PUT", path, body, 200}, {"GET", path, "", 200}, {"GET", "/v1/webhook-subscriptions", "", 200}, {"GET", path + "/delivery-status", "", 200},
		{"PUT", path, `{"url":"https://receiver.example","status":"active","secrets":null}`, 400},
		{"GET", path + "?bad=1", "", 400}, {"GET", "/v1/webhook-subscriptions?limit=0", "", 400}, {"HEAD", path, "", 404},
	} {
		res := authorizedRequest(t, h, tc.method, tc.path, tc.body, "application/json", allowedURI)
		if res.Code != tc.status || !json.Valid(res.Body.Bytes()) {
			t.Fatalf("%s %s status=%d", tc.method, tc.path, res.Code)
		}
		if strings.Contains(res.Body.String(), key) || strings.Contains(res.Body.String(), `"secrets"`) {
			t.Fatal("secret exposed")
		}
	}
	if strings.Contains(logs.String(), key) || strings.Contains(logs.String(), "receiver.example") {
		t.Fatal("request log exposed destination or key")
	}
	limited := NewHandler(Options{Webhooks: core.NewService(s), AllowedClientURIs: []string{allowedURI}, RateLimitPerURI: 1})
	_ = authorizedRequest(t, limited, http.MethodGet, path, "", "", allowedURI)
	res := authorizedRequest(t, limited, http.MethodGet, path+"/delivery-status", "", "", allowedURI)
	if res.Code != 429 {
		t.Fatal("status bypassed URI budget")
	}
}
