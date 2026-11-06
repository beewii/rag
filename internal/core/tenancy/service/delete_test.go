package service

import (
	"context"
	"errors"
	"testing"

	"github.com/kvitrvn/go-saas/internal/core/tenancy/domain"
)

type deletionStore struct {
	calls int
	err   error
}

func (s *deletionStore) DeleteDomain(context.Context, domain.ProvisioningActor, string, string, *domain.WriteCondition) error {
	s.calls++
	return s.err
}

func (s *deletionStore) DeleteMembership(context.Context, domain.ProvisioningActor, string, string, string, *domain.WriteCondition) error {
	s.calls++
	return s.err
}

func TestResourceDeleterRejectsInvalidActorAndKeysBeforeStorage(t *testing.T) {
	actor := domain.ProvisioningActor{URI: "spiffe://control.example/provisioner", RequestID: "0123456789abcdef0123456789abcdef"}
	sentinel := errors.New("storage unavailable")
	store := &deletionStore{err: sentinel}
	s := NewResourceDeleter(store)
	ctx := t.Context()
	for _, err := range []error{
		s.DeleteDomain(ctx, domain.ProvisioningActor{}, testTenant, "demo.test", nil),
		s.DeleteDomain(ctx, actor, "invalid", "demo.test", nil),
		s.DeleteDomain(ctx, actor, testTenant, "not a hostname", nil),
		s.DeleteMembership(ctx, domain.ProvisioningActor{}, testTenant, testOrganization, testUser, nil),
		s.DeleteMembership(ctx, actor, "invalid", testOrganization, testUser, nil),
		s.DeleteMembership(ctx, actor, testTenant, "invalid", testUser, nil),
		s.DeleteMembership(ctx, actor, testTenant, testOrganization, "invalid", nil),
	} {
		if err == nil || errors.Is(err, sentinel) {
			t.Fatalf("invalid deletion reached storage: %v", err)
		}
	}
	if store.calls != 0 {
		t.Fatal("storage called before validation")
	}
	if err := s.DeleteDomain(ctx, actor, testTenant, "demo.test", nil); !errors.Is(err, sentinel) {
		t.Fatal(err)
	}
	if err := s.DeleteMembership(ctx, actor, testTenant, testOrganization, testUser, nil); !errors.Is(err, sentinel) {
		t.Fatal(err)
	}
}
