package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/kvitrvn/go-saas/internal/core/tenancy/domain"
)

type lifecycleStub struct{ calls int }

func (s *lifecycleStub) ReadDeletion(context.Context, string, string, string) (Deletion, error) {
	s.calls++
	return Deletion{}, nil
}
func (s *lifecycleStub) ScheduleDeletion(context.Context, domain.ProvisioningActor, string, string, string, *domain.WriteCondition, time.Duration) (Deletion, error) {
	s.calls++
	return Deletion{}, nil
}
func (s *lifecycleStub) ConfirmExport(context.Context, domain.ProvisioningActor, string, string, string, *domain.WriteCondition, string) (Deletion, error) {
	s.calls++
	return Deletion{}, nil
}
func TestLifecycleRejectsUnversionedOrInvalidExport(t *testing.T) {
	store := &lifecycleStub{}
	s := NewLifecycle(store, time.Hour)
	actor := domain.ProvisioningActor{URI: "spiffe://control.example/app", RequestID: strings.Repeat("a", 32)}
	for _, condition := range []*domain.WriteCondition{nil, {Any: true}, {}} {
		if _, err := s.ConfirmExport(t.Context(), actor, "tenant", testTenant, testTenant, condition, strings.Repeat("a", 64)); !errors.Is(err, domain.ErrPreconditionFailed) {
			t.Fatal(err)
		}
	}
	condition := &domain.WriteCondition{UpdatedAtMicros: []int64{1}}
	for _, digest := range []string{"", strings.Repeat("A", 64), strings.Repeat("a", 63)} {
		if _, err := s.ConfirmExport(t.Context(), actor, "tenant", testTenant, testTenant, condition, digest); err == nil {
			t.Fatal("invalid digest accepted")
		}
	}
	if _, err := s.ScheduleDeletion(t.Context(), domain.ProvisioningActor{}, "tenant", testTenant, testTenant, nil); err == nil {
		t.Fatal("missing actor")
	}
	if _, err := s.ScheduleDeletion(t.Context(), actor, "webhook_subscription", testTenant, testTenant, nil); err == nil {
		t.Fatal("unknown kind")
	}
	if store.calls != 0 {
		t.Fatal("invalid lifecycle input reached persistence")
	}
	if _, err := s.ConfirmExport(t.Context(), actor, "tenant", testTenant, testTenant, condition, strings.Repeat("a", 64)); err != nil || store.calls != 1 {
		t.Fatal(err)
	}
}
