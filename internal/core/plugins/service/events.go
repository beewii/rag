package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/beewii/rag/internal/core/plugins/domain"
	"github.com/beewii/rag/internal/core/plugins/port/driven"
)

const (
	// firstRetryDelay and maxRetryDelay bound the wait before the next
	// attempt of an event, doubled after each failure.
	firstRetryDelay = 5 * time.Second
	maxRetryDelay   = 15 * time.Minute
	// defaultEventPoll spaces the reads of a plugin that has nothing due.
	defaultEventPoll = time.Second
	// leaseMargin covers the store calls around a delivery: a lease outlives
	// the deadline of the call it protects.
	leaseMargin = 30 * time.Second
	// outcomeTimeout bounds the write of an outcome, also during a shutdown.
	outcomeTimeout = 5 * time.Second
)

// Activity reports whether a tenant plugin serves a tenant.
type Activity interface {
	Active(ctx context.Context, tenantID, plugin string) (bool, error)
}

// DispatcherOptions bound the delivery: Timeout each call, MaxAttempts the
// failed calls of one event. Poll spaces the reads when nothing is due,
// one second when zero.
type DispatcherOptions struct {
	Timeout     time.Duration
	MaxAttempts int
	Poll        time.Duration
}

// Dispatcher delivers the change feed to the plugins that subscribe to it,
// at least once and in order: one event at a time per plugin, the same
// event again after a failure, with a delay doubling from five seconds to
// fifteen minutes, until MaxAttempts failures record it and move past it.
// A tenant plugin receives the events of the tenants it is active for,
// read before every attempt; the others are skipped. The store leases each
// delivery, so replicas running the same plugin deliver an event once.
type Dispatcher struct {
	store     driven.EventStore
	deliverer driven.EventDeliverer
	activity  Activity
	logger    *slog.Logger
	options   DispatcherOptions
}

func NewDispatcher(store driven.EventStore, deliverer driven.EventDeliverer, activity Activity, logger *slog.Logger, options DispatcherOptions) (*Dispatcher, error) {
	if store == nil || deliverer == nil || activity == nil || logger == nil {
		return nil, errors.New("event dispatcher requires a store, a deliverer, an activity check and a logger")
	}
	if options.Timeout <= 0 || options.MaxAttempts < 1 {
		return nil, errors.New("event dispatcher requires a positive timeout and at least one attempt")
	}
	if options.Poll <= 0 {
		options.Poll = defaultEventPoll
	}
	return &Dispatcher{store: store, deliverer: deliverer, activity: activity, logger: logger, options: options}, nil
}

// Statuses returns the delivery state of every subscribed plugin.
func (d *Dispatcher) Statuses(ctx context.Context) ([]domain.EventStatus, error) {
	statuses, err := d.store.Statuses(ctx)
	if err != nil {
		return nil, fmt.Errorf("read plugin event statuses: %w", err)
	}
	return statuses, nil
}

// Run delivers the events of plugin until ctx is done. A new plugin starts
// at the horizon of the feed: it receives the events that follow, not the
// history.
func (d *Dispatcher) Run(ctx context.Context, plugin string) error {
	if _, err := domain.NormalizePlugin(plugin); err != nil {
		return err
	}
	for {
		err := d.store.Subscribe(ctx, plugin)
		if err == nil {
			break
		}
		if ctx.Err() != nil {
			return nil
		}
		d.logger.ErrorContext(ctx, "plugin event subscription failed", "plugin", plugin, "error", err)
		if !sleep(ctx, d.options.Poll) {
			return nil
		}
	}
	for {
		worked, err := d.Step(ctx, plugin)
		// An outcome that failed to write during a shutdown is logged too.
		if err != nil && !errors.Is(err, context.Canceled) {
			d.logger.ErrorContext(ctx, "plugin event delivery step failed", "plugin", plugin, "error", err)
		}
		if ctx.Err() != nil {
			return nil
		}
		if (!worked || err != nil) && !sleep(ctx, d.options.Poll) {
			return nil
		}
	}
}

// Step delivers at most one event of plugin and reports whether it found
// one.
func (d *Dispatcher) Step(ctx context.Context, plugin string) (bool, error) {
	subscription, ok := d.deliverer.Subscription(plugin)
	if !ok || len(subscription.EventTypes) == 0 {
		return false, nil
	}
	claim, ok, err := d.store.Claim(ctx, plugin, subscription.EventTypes, d.options.Timeout+leaseMargin)
	if err != nil {
		return false, fmt.Errorf("claim plugin event: %w", err)
	}
	if !ok {
		return false, nil
	}
	event := claim.Event
	// One deadline, inside the lease, bounds the activation read and the
	// call: once the lease may have passed to another replica, nothing is
	// sent.
	call, cancel := context.WithTimeout(ctx, d.options.Timeout)
	defer cancel()
	if !subscription.Platform {
		active, err := d.activity.Active(call, event.TenantID, plugin)
		if err != nil {
			// Unknown is not inactive: the event waits, without an attempt.
			released := d.outcome(ctx, func(ctx context.Context) error { return d.store.Release(ctx, claim, firstRetryDelay) })
			if ctx.Err() != nil {
				return true, released
			}
			return true, errors.Join(fmt.Errorf("read plugin activation: %w", err), released)
		}
		if !active {
			return true, d.outcome(ctx, func(ctx context.Context) error { return d.store.Complete(ctx, claim, false) })
		}
	}
	err = d.deliverer.DeliverEvent(call, plugin, subscription.Platform, event)
	timedOut := errors.Is(call.Err(), context.DeadlineExceeded)
	switch {
	case ctx.Err() != nil:
		// A shutdown cut the call short: the event is due again at once.
		return true, d.outcome(ctx, func(ctx context.Context) error { return d.store.Release(ctx, claim, 0) })
	case err == nil:
		return true, d.outcome(ctx, func(ctx context.Context) error { return d.store.Complete(ctx, claim, true) })
	case errors.Is(err, domain.ErrNotSubscribed):
		return true, d.outcome(ctx, func(ctx context.Context) error { return d.store.Complete(ctx, claim, false) })
	}
	failure := domain.FailureFailed
	switch {
	case timedOut:
		failure = domain.FailureTimeout
	case errors.Is(err, domain.ErrPluginUnavailable):
		failure = domain.FailureUnavailable
	}
	attempts := claim.Attempts + 1
	if attempts >= d.options.MaxAttempts {
		d.logger.WarnContext(ctx, "plugin event failed, moving past it", "plugin", plugin, "event_id", event.ID, "event_type", event.Type, "sequence", event.Sequence, "attempts", attempts, "failure", string(failure), "error", err)
		return true, d.outcome(ctx, func(ctx context.Context) error { return d.store.Fail(ctx, claim, failure) })
	}
	delay := RetryDelay(attempts)
	d.logger.WarnContext(ctx, "plugin event delivery failed, retrying", "plugin", plugin, "event_id", event.ID, "event_type", event.Type, "sequence", event.Sequence, "attempt", attempts, "failure", string(failure), "retry_in", delay, "error", err)
	return true, d.outcome(ctx, func(ctx context.Context) error { return d.store.Retry(ctx, claim, failure, delay) })
}

// outcome records the result of a delivery even when ctx was cancelled
// meanwhile: a delivered event must not be delivered again for a shutdown.
func (d *Dispatcher) outcome(ctx context.Context, write func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), outcomeTimeout)
	defer cancel()
	if err := write(ctx); err != nil {
		return fmt.Errorf("record plugin event outcome: %w", err)
	}
	return nil
}

// RetryDelay is the wait after the given number of failed attempts: five
// seconds after the first, doubled after each other, at most fifteen
// minutes.
func RetryDelay(attempts int) time.Duration {
	delay := firstRetryDelay
	for range attempts - 1 {
		delay *= 2
		if delay >= maxRetryDelay {
			return maxRetryDelay
		}
	}
	return delay
}

func sleep(ctx context.Context, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
