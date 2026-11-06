package service

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/kvitrvn/go-saas/internal/core/accessmail/domain"
)

type workerStore struct {
	message   domain.Message
	claimErr  error
	completed int
	retried   int
	permanent bool
}

func (s *workerStore) Claim(context.Context, time.Time, time.Duration, int) (domain.Message, error) {
	if s.claimErr != nil {
		return domain.Message{}, s.claimErr
	}
	return s.message, nil
}
func (s *workerStore) Complete(context.Context, string, time.Time) error {
	s.completed++
	s.claimErr = domain.ErrNotFound
	return nil
}
func (s *workerStore) Retry(_ context.Context, _ string, _ string, _ time.Time, permanent bool) error {
	s.retried++
	s.permanent = permanent
	s.claimErr = domain.ErrNotFound
	return nil
}

type workerSender struct {
	calls int
	err   error
}

func (s *workerSender) SendAccess(context.Context, domain.Message) error { s.calls++; return s.err }

func newTestWorker(t *testing.T, store *workerStore, sender *workerSender) *Worker {
	t.Helper()
	result, err := New(store, sender, slog.New(slog.NewTextHandler(io.Discard, nil)), time.Second, time.Minute, 3)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func TestWorkerCompletesOneDeliveryOnlyOnce(t *testing.T) {
	store := &workerStore{message: domain.Message{ID: "message", Attempt: 1}}
	sender := &workerSender{}
	worker := newTestWorker(t, store, sender)
	worked, err := worker.processOne(context.Background())
	if err != nil || !worked {
		t.Fatalf("worked=%v err=%v", worked, err)
	}
	worked, err = worker.processOne(context.Background())
	if err != nil || worked {
		t.Fatalf("second worked=%v err=%v", worked, err)
	}
	if sender.calls != 1 || store.completed != 1 {
		t.Fatalf("sender=%d completed=%d", sender.calls, store.completed)
	}
}

func TestWorkerRetriesSMTPFailureAndStopsAtBound(t *testing.T) {
	for _, test := range []struct {
		attempt   int
		permanent bool
	}{{1, false}, {3, true}} {
		store := &workerStore{message: domain.Message{ID: "message", Attempt: test.attempt}}
		sender := &workerSender{err: errors.New("SMTP unavailable")}
		worker := newTestWorker(t, store, sender)
		worked, err := worker.processOne(context.Background())
		if err != nil || !worked {
			t.Fatalf("attempt=%d worked=%v err=%v", test.attempt, worked, err)
		}
		if store.retried != 1 || store.permanent != test.permanent {
			t.Fatalf("attempt=%d retried=%d permanent=%v", test.attempt, store.retried, store.permanent)
		}
	}
}

func TestWorkerStopsCleanly(t *testing.T) {
	store := &workerStore{claimErr: domain.ErrNotFound}
	sender := &workerSender{}
	worker := newTestWorker(t, store, sender)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := worker.Run(ctx); err != nil {
		t.Fatalf("Run() error=%v", err)
	}
}
