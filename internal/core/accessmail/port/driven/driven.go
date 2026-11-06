// Package driven declares the queue and SMTP seams consumed by access mail.
package driven

import (
	"context"
	"time"

	"github.com/kvitrvn/go-saas/internal/core/accessmail/domain"
)

type Store interface {
	Claim(context.Context, time.Time, time.Duration, int) (domain.Message, error)
	Complete(context.Context, string, time.Time) error
	Retry(context.Context, string, string, time.Time, bool) error
}

type Sender interface {
	SendAccess(context.Context, domain.Message) error
}

type Purger interface {
	Purge(context.Context, time.Time, time.Time) error
}
