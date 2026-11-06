package webhook

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"
)

type storeStub struct {
	called    int
	finish    bool
	permanent bool
	code      string
	next      time.Time
	claimErr  error
	secrets   []string
}

func (s *storeStub) Ensure(_ context.Context, v Subscription, secrets []string, _ *Condition) (Subscription, error) {
	s.called++
	s.secrets = secrets
	return v, nil
}
func (s *storeStub) Read(context.Context, string) (Subscription, error)        { return Subscription{}, nil }
func (s *storeStub) List(context.Context, string, int) ([]Subscription, error) { return nil, nil }
func (s *storeStub) Status(context.Context, string) (Status, error)            { return Status{}, nil }
func (s *storeStub) Enqueue(context.Context) (bool, error)                     { s.called++; return false, nil }
func (s *storeStub) Claim(context.Context, time.Time, time.Duration, int, time.Duration) (Delivery, error) {
	return Delivery{Attempt: 2, CreatedAt: time.Now()}, s.claimErr
}
func (s *storeStub) Finish(_ context.Context, _ Delivery, code string, permanent bool, at time.Time) error {
	s.finish = true
	s.code = code
	s.permanent = permanent
	s.next = at
	return nil
}
func (s *storeStub) Maintain(context.Context, time.Time, time.Time, time.Time, time.Time) error {
	return nil
}

type senderStub struct {
	outcome Outcome
	cancel  context.CancelFunc
}

func (s senderStub) Send(context.Context, Delivery) Outcome {
	if s.cancel != nil {
		s.cancel()
	}
	return s.outcome
}

func TestSubscriptionValidation(t *testing.T) {
	key := "whsec_" + base64.StdEncoding.EncodeToString(make([]byte, 32))
	for _, tc := range []struct {
		url, status string
		secrets     []string
		valid       bool
	}{
		{"https://console.example/hook", "active", []string{key}, true},
		{"http://console.example/hook", "active", []string{key}, false},
		{"https://u:p@console.example/hook", "active", []string{key}, false},
		{"https://console.example/hook#fragment", "active", []string{key}, false},
		{"https://console.example/hook", "bad", []string{key}, false},
		{"https://console.example/hook", "active", nil, false},
		{"https://console.example/hook", "active", []string{key, key}, false},
		{"https://console.example/hook", "active", []string{"whsec_bad"}, false},
	} {
		s := &storeStub{}
		_, err := NewService(s).Ensure(t.Context(), Subscription{ID: "10000000-0000-0000-0000-000000000001", URL: tc.url, Status: tc.status}, tc.secrets, nil)
		if (err == nil) != tc.valid || (s.called == 1) != tc.valid {
			t.Fatalf("validation=%v calls=%d", err, s.called)
		}
	}
}
func TestWorkerRetriesAndCancellation(t *testing.T) {
	for _, tc := range []struct {
		outcome           Outcome
		max               int
		cancel, permanent bool
	}{
		{Outcome{}, 24, false, false}, {Outcome{Code: "http_503"}, 24, false, false}, {Outcome{Code: "http_400", Permanent: true}, 24, false, true}, {Outcome{Code: "transport_failed"}, 2, false, true}, {Outcome{}, 24, true, false},
	} {
		s := &storeStub{}
		ctx, cancel := context.WithCancel(t.Context())
		sender := senderStub{outcome: tc.outcome}
		if tc.cancel {
			sender.cancel = cancel
		}
		w := NewWorker(s, sender, slog.New(slog.NewTextHandler(io.Discard, nil)), WorkerOptions{MaxAttempts: tc.max})
		_, err := w.Step(ctx, time.Now())
		cancel()
		if tc.cancel {
			if !errors.Is(err, context.Canceled) || s.finish {
				t.Fatal("interrupted delivery acknowledged")
			}
			continue
		}
		if err != nil || !s.finish || s.permanent != tc.permanent || s.code != tc.outcome.Code {
			t.Fatal("wrong delivery disposition")
		}
		if s.code != "" && !s.next.After(time.Now()) {
			t.Fatal("retry not delayed")
		}
	}
	for attempt := 1; attempt <= 100; attempt++ {
		delay := retryDelay(attempt)
		if delay < 5*time.Second || delay > 1125*time.Second {
			t.Fatal("unbounded retry delay")
		}
	}
}
