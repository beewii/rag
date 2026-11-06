// Package service runs the bounded access-email delivery loop.
package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/kvitrvn/go-saas/internal/core/accessmail/domain"
	"github.com/kvitrvn/go-saas/internal/core/accessmail/port/driven"
)

type Worker struct {
	store                                     driven.Store
	sender                                    driven.Sender
	logger                                    *slog.Logger
	poll, lease                               time.Duration
	maxAttempts                               int
	outboxRetention, orphanPrincipalRetention time.Duration
	now                                       func() time.Time
}

func New(store driven.Store, sender driven.Sender, logger *slog.Logger, poll, lease time.Duration, maxAttempts int, retention ...time.Duration) (*Worker, error) {
	if store == nil || sender == nil || poll <= 0 || lease <= 0 || maxAttempts <= 0 {
		return nil, errors.New("access-email worker dependencies and limits must be valid")
	}
	if logger == nil {
		logger = slog.Default()
	}
	outboxRetention, orphanRetention := 30*24*time.Hour, 30*24*time.Hour
	if len(retention) > 0 {
		outboxRetention = retention[0]
	}
	if len(retention) > 1 {
		orphanRetention = retention[1]
	}
	if outboxRetention <= 0 || orphanRetention <= 0 {
		return nil, errors.New("access-email retention limits must be positive")
	}
	return &Worker{store: store, sender: sender, logger: logger, poll: poll, lease: lease, maxAttempts: maxAttempts, outboxRetention: outboxRetention, orphanPrincipalRetention: orphanRetention, now: time.Now}, nil
}

func (w *Worker) Run(ctx context.Context) error {
	purger, canPurge := w.store.(driven.Purger)
	nextPurge := w.now()
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-timer.C:
		}
		if canPurge && !w.now().Before(nextPurge) {
			now := w.now()
			if err := purger.Purge(ctx, now.Add(-w.outboxRetention), now.Add(-w.orphanPrincipalRetention)); err != nil {
				w.logger.ErrorContext(ctx, "expired access identity data purge failed", "error", err)
			} else {
				nextPurge = now.Add(time.Hour)
			}
		}
		worked, err := w.processOne(ctx)
		if err != nil && !errors.Is(err, context.Canceled) {
			w.logger.ErrorContext(ctx, "access email processing failed", "error", err)
		}
		delay := w.poll
		if worked {
			delay = 0
		}
		timer.Reset(delay)
	}
}

func (w *Worker) processOne(ctx context.Context) (bool, error) {
	message, err := w.store.Claim(ctx, w.now(), w.lease, w.maxAttempts)
	if errors.Is(err, domain.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("claim access email: %w", err)
	}
	if err := w.sender.SendAccess(ctx, message); err != nil {
		permanent := message.Attempt >= w.maxAttempts
		next := w.now().Add(retryDelay(message.Attempt))
		if markErr := w.store.Retry(ctx, message.ID, "smtp_delivery_failed", next, permanent); markErr != nil {
			return true, fmt.Errorf("record access email failure: %w", markErr)
		}
		w.logger.WarnContext(ctx, "access email delivery failed", "message_id", message.ID, "message_type", domain.MessageType, "attempt", message.Attempt, "permanent", permanent)
		return true, nil
	}
	if err := w.store.Complete(ctx, message.ID, w.now()); err != nil {
		return true, fmt.Errorf("complete access email: %w", err)
	}
	w.logger.InfoContext(ctx, "access email delivered", "message_id", message.ID, "message_type", domain.MessageType, "attempt", message.Attempt)
	return true, nil
}

func retryDelay(attempt int) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	if attempt > 8 {
		attempt = 8
	}
	return time.Duration(1<<(attempt-1)) * time.Second
}
