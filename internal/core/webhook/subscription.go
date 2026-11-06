package webhook

import (
	"context"
	"encoding/base64"
	"errors"
	"net/url"
	"slices"
	"strings"
	"time"
)

var (
	ErrInvalid      = errors.New("invalid webhook subscription")
	ErrNotFound     = errors.New("webhook resource not found")
	ErrPrecondition = errors.New("webhook precondition failed")
)

type Subscription struct {
	ID, URL, Status string
	UpdatedAt       time.Time
}

type Condition struct {
	Any             bool
	UpdatedAtMicros []int64
}

type Status struct {
	Unqueued, Pending, Failed                                         int64
	OldestUnqueuedAt, OldestPendingAt, LastDeliveredAt, HistoryLostAt *time.Time
	Position                                                          int64
}

type SubscriptionStore interface {
	Ensure(context.Context, Subscription, []string, *Condition) (Subscription, error)
	Read(context.Context, string) (Subscription, error)
	List(context.Context, string, int) ([]Subscription, error)
	Status(context.Context, string) (Status, error)
}

type Service struct{ store SubscriptionStore }

func NewService(store SubscriptionStore) *Service { return &Service{store: store} }

func ValidID(id string) bool {
	if len(id) != 36 {
		return false
	}
	for i, c := range id {
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if c != '-' {
				return false
			}
			continue
		}
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func (s *Service) Ensure(ctx context.Context, sub Subscription, secrets []string, condition *Condition) (Subscription, error) {
	u, err := url.Parse(sub.URL)
	if !ValidID(sub.ID) || len(sub.URL) > 2048 || err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" || u.Opaque != "" || (sub.Status != "active" && sub.Status != "suspended") || len(secrets) < 1 || len(secrets) > 2 {
		return Subscription{}, ErrInvalid
	}
	for _, secret := range secrets {
		if !strings.HasPrefix(secret, "whsec_") {
			return Subscription{}, ErrInvalid
		}
		decoded, err := base64.StdEncoding.Strict().DecodeString(strings.TrimPrefix(secret, "whsec_"))
		if err != nil || len(decoded) != 32 || base64.StdEncoding.EncodeToString(decoded) != strings.TrimPrefix(secret, "whsec_") {
			return Subscription{}, ErrInvalid
		}
	}
	if len(secrets) == 2 && secrets[0] == secrets[1] {
		return Subscription{}, ErrInvalid
	}
	// The overlap is a set: reordering secrets must not interrupt delivery.
	secrets = slices.Clone(secrets)
	slices.Sort(secrets)
	return s.store.Ensure(ctx, sub, secrets, condition)
}

func (s *Service) Read(ctx context.Context, id string) (Subscription, error) {
	if !ValidID(id) {
		return Subscription{}, ErrInvalid
	}
	return s.store.Read(ctx, id)
}
func (s *Service) List(ctx context.Context, after string, limit int) ([]Subscription, error) {
	if (after != "" && !ValidID(after)) || limit < 1 || limit > 1000 {
		return nil, ErrInvalid
	}
	return s.store.List(ctx, after, limit)
}
func (s *Service) Status(ctx context.Context, id string) (Status, error) {
	if !ValidID(id) {
		return Status{}, ErrInvalid
	}
	return s.store.Status(ctx, id)
}
