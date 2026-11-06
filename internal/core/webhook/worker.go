package webhook

import (
	"context"
	"errors"
	"log/slog"
	"math/rand/v2"
	"time"
)

type Delivery struct {
	ID, SubscriptionID, LeaseID, URL string
	Secrets                          []string
	Body                             []byte
	Attempt                          int
	CreatedAt, EventAt               time.Time
}

type Outcome struct {
	Code      string
	Permanent bool
}

type DeliveryStore interface {
	Enqueue(context.Context) (bool, error)
	Claim(context.Context, time.Time, time.Duration, int, time.Duration) (Delivery, error)
	Finish(context.Context, Delivery, string, bool, time.Time) error
	Maintain(context.Context, time.Time, time.Time, time.Time, time.Time) error
}
type Sender interface {
	Send(context.Context, Delivery) Outcome
}

type WorkerOptions struct {
	Poll, Lease, DeliveryLifetime, DeliveryRetention, AuditRetention, PublicationRetention, OrphanRetention time.Duration
	MaxAttempts                                                                                             int
}

type Worker struct {
	store   DeliveryStore
	sender  Sender
	logger  *slog.Logger
	options WorkerOptions
}

func NewWorker(store DeliveryStore, sender Sender, logger *slog.Logger, options WorkerOptions) *Worker {
	return &Worker{store: store, sender: sender, logger: logger, options: options}
}

func (w *Worker) Run(ctx context.Context) error {
	timer := time.NewTimer(0)
	defer timer.Stop()
	nextMaintenance := time.Time{}
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-timer.C:
		}
		if ctx.Err() != nil {
			return nil
		}
		now := time.Now()
		if !now.Before(nextMaintenance) {
			o := w.options
			if err := w.store.Maintain(ctx, now.Add(-o.AuditRetention), now.Add(-o.PublicationRetention), now.Add(-o.OrphanRetention), now.Add(-o.DeliveryRetention)); err != nil {
				w.logger.ErrorContext(ctx, "webhook maintenance failed")
				nextMaintenance = now.Add(time.Minute)
			} else {
				nextMaintenance = now.Add(time.Hour)
			}
		}
		worked, err := w.Step(ctx, now)
		if err != nil && ctx.Err() == nil {
			w.logger.ErrorContext(ctx, "webhook processing failed")
		}
		delay := w.options.Poll
		if worked && err == nil {
			delay = 0
		}
		timer.Reset(delay)
	}
}

func (w *Worker) Step(ctx context.Context, now time.Time) (bool, error) {
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	queued, err := w.store.Enqueue(ctx)
	if err != nil {
		return false, err
	}
	d, err := w.store.Claim(ctx, now, w.options.Lease, w.options.MaxAttempts, w.options.DeliveryLifetime)
	if errors.Is(err, ErrNotFound) {
		return queued, nil
	}
	if err != nil {
		return queued, err
	}
	if ctx.Err() != nil {
		return true, ctx.Err()
	}
	started := time.Now()
	result := w.sender.Send(ctx, d)
	if ctx.Err() != nil {
		return true, ctx.Err()
	}
	permanent := result.Permanent || d.Attempt >= w.options.MaxAttempts
	next := time.Now()
	if result.Code != "" {
		next = next.Add(retryDelay(d.Attempt))
	}
	if err := w.store.Finish(ctx, d, result.Code, permanent, next); err != nil {
		return true, err
	}
	w.logger.InfoContext(ctx, "webhook attempt completed", "subscription_id", d.SubscriptionID, "event_id", d.ID, "attempt", d.Attempt, "result", result.Code, "permanent", result.Code != "" && permanent, "queue_age_ms", time.Since(d.CreatedAt).Milliseconds(), "event_age_ms", time.Since(d.EventAt).Milliseconds(), "duration_ms", time.Since(started).Milliseconds())
	return true, nil
}

func retryDelay(attempt int) time.Duration {
	base := min(5*time.Second*time.Duration(1<<min(max(attempt-1, 0), 8)), 15*time.Minute)
	return base + time.Duration(rand.Int64N(int64(base/4)+1))
}
