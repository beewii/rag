package provisioning

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/kvitrvn/go-saas/internal/core/tenancy/domain"
)

type changeStub struct {
	calls int
	after int64
	limit int
	err   error
	page  domain.ChangePage
}

func (s *changeStub) CaptureChangePosition(context.Context) (int64, error) {
	s.calls++
	return 42, s.err
}
func (s *changeStub) ReadChanges(_ context.Context, after int64, limit int) (domain.ChangePage, error) {
	s.calls++
	s.after = after
	s.limit = limit
	return s.page, s.err
}

func TestEventRoutesAndCursorBoundaries(t *testing.T) {
	key := bytes.Repeat([]byte{1}, 32)
	const source = "urn:uuid:00000000-0000-0000-0000-000000000001"
	token := EncodeEventCursor(key, source, 7)
	list := encodeListCursor(key, listCursor{Version: 1, Scope: "/v1/tenants", Limit: 100, After: provisionTenant, Expires: time.Now().Add(time.Hour).Unix()})
	for _, tc := range []struct {
		path, method string
		code         int
		storeErr     error
		authorized   bool
	}{
		{"/v1/events/cursor", "GET", 200, nil, true},
		{"/v1/events/cursor?limit=1", "GET", 400, nil, true},
		{"/v1/events/cursor?bad=%zz", "GET", 400, nil, true},
		{"/v1/events/cursor", "HEAD", 404, nil, true},
		{"/v1/events/cursor", "GET", 403, nil, false},
		{"/v1/events?cursor=" + token, "GET", 200, nil, true},
		{"/v1/events?cursor=" + token + "&limit=1", "GET", 200, nil, true},
		{"/v1/events?cursor=" + token + "&limit=1000", "GET", 200, nil, true},
		{"/v1/events?cursor=" + token, "GET", 410, domain.ErrChangeHistoryExpired, true},
		{"/v1/events?cursor=" + token, "GET", 400, domain.ErrInvalidChangePosition, true},
		{"/v1/events?cursor=" + token, "GET", 500, errors.New("private database error"), true},
		{"/v1/events?cursor=" + token, "GET", 403, nil, false},
		{"/v1/events", "GET", 400, nil, true},
		{"/v1/events?cursor=", "GET", 400, nil, true},
		{"/v1/events?cursor=bad", "GET", 400, nil, true},
		{"/v1/events?cursor=" + token + "&cursor=" + token, "GET", 400, nil, true},
		{"/v1/events?cursor=" + token + "&limit=0", "GET", 400, nil, true},
		{"/v1/events?cursor=" + token + "&limit=1001", "GET", 400, nil, true},
		{"/v1/events?cursor=" + token + "&limit=1&limit=2", "GET", 400, nil, true},
		{"/v1/events?cursor=" + token + "&tenant_id=private", "GET", 400, nil, true},
		{"/v1/events?cursor=" + list, "GET", 400, nil, true},
		{"/v1/events?cursor=" + EncodeEventCursor(key, "urn:other", 7), "GET", 400, nil, true},
		{"/v1/events?cursor=" + EncodeEventCursor(bytes.Repeat([]byte{2}, 32), source, 7), "GET", 400, nil, true},
		{"/v1/events?cursor=" + token, "HEAD", 404, nil, true},
	} {
		t.Run(tc.method+tc.path, func(t *testing.T) {
			stub := &changeStub{err: tc.storeErr, page: domain.ChangePage{NextSequence: 42}}
			var logs bytes.Buffer
			h := NewHandler(Options{Changes: stub, EventSource: source, CursorKey: key, AllowedClientURIs: []string{allowedURI}, Logger: slog.New(slog.NewJSONHandler(&logs, nil))})
			var uris []string
			if tc.authorized {
				uris = []string{allowedURI}
			}
			res := authorizedRequest(t, h, tc.method, tc.path, "", "", uris...)
			if res.Code != tc.code {
				t.Fatalf("status=%d want=%d body=%s", res.Code, tc.code, res.Body)
			}
			if !validRequestID(res.Header().Get("X-Request-ID")) {
				t.Fatal("missing correlation header")
			}
			if tc.code == 200 {
				if res.Header().Get("Cache-Control") != "no-store" {
					t.Fatal("cacheable event response")
				}
				if strings.Contains(tc.path, "/cursor") {
					var body struct{ Cursor string }
					if err := json.Unmarshal(res.Body.Bytes(), &body); err != nil {
						t.Fatal(err)
					}
					if n, err := decodeEventCursor(key, source, body.Cursor); err != nil || n != 42 {
						t.Fatal("wrong capture")
					}
				} else {
					var body eventPage
					if err := json.Unmarshal(res.Body.Bytes(), &body); err != nil {
						t.Fatal(err)
					}
					if body.Items == nil || body.HasMore || stub.after != 7 {
						t.Fatal("wrong empty event page")
					}
					if n, err := decodeEventCursor(key, source, body.NextCursor); err != nil || n != 42 {
						t.Fatal("wrong continuation")
					}
				}
			} else if tc.storeErr == nil && stub.calls != 0 {
				t.Fatal("invalid request reached store")
			}
			for _, secret := range []string{token, "private database error", "cursor="} {
				if strings.Contains(logs.String(), secret) {
					t.Fatal("feed log leaked input or database error")
				}
			}
		})
	}
	if _, err := decodeListCursor(key, token, "/v1/tenants", 100, time.Now()); !errors.Is(err, errInvalidCursor) {
		t.Fatal("event cursor accepted by list")
	}
}

func TestCloudEventProfileAndRateLimit(t *testing.T) {
	const source = "urn:uuid:00000000-0000-0000-0000-000000000001"
	const position int64 = 9007199254740993
	key := bytes.Repeat([]byte{3}, 32)
	stub := &changeStub{page: domain.ChangePage{Items: []domain.PublishedChange{{Sequence: position, ID: provisionMember, Type: "member.updated.v1", ResourceType: "member", Key: map[string]string{"tenant_id": provisionTenant, "member_id": provisionMember}, Version: `W/"u-42"`, RequestID: strings.Repeat("a", 32), OccurredAt: time.Date(2026, 10, 2, 10, 0, 0, 123456000, time.UTC)}}, NextSequence: position, HasMore: true}}
	h := NewHandler(Options{Changes: stub, EventSource: source, CursorKey: key, AllowedClientURIs: []string{allowedURI}, RateLimitPerURI: 1})
	path := "/v1/events?cursor=" + url.QueryEscape(EncodeEventCursor(key, source, 0))
	res := authorizedRequest(t, h, "GET", path, "", "", allowedURI)
	var page eventPage
	if res.Code != 200 || json.Unmarshal(res.Body.Bytes(), &page) != nil || len(page.Items) != 1 {
		t.Fatal("missing event")
	}
	event := page.Items[0]
	if event.Sequence != "9007199254740993" || event.SpecVersion != "1.0" || event.Source != source || event.DataContentType != "application/json" || event.Data.ETag != `W/"u-42"` || !page.HasMore {
		t.Fatalf("wrong event %+v", event)
	}
	var raw struct{ Items []map[string]any }
	_ = json.Unmarshal(res.Body.Bytes(), &raw)
	if len(raw.Items[0]) != 9 || len(raw.Items[0]["data"].(map[string]any)) != 3 {
		t.Fatal("unexpected event fields")
	}
	res = authorizedRequest(t, h, "GET", "/v1/events/cursor", "", "", allowedURI)
	if res.Code != 429 || res.Header().Get("Retry-After") == "" || stub.calls != 1 {
		t.Fatal("feed bypassed URI rate limit")
	}
}
