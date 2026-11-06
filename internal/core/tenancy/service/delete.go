package service

import (
	"context"
	"fmt"

	"github.com/kvitrvn/go-saas/internal/core/tenancy/domain"
)

// LeafResourceStore deletes only resources with no dependent business records.
// Implementations preserve owner invariants and journal an effective deletion
// atomically. Missing resources succeed unless a write condition was supplied.
type LeafResourceStore interface {
	DeleteDomain(context.Context, domain.ProvisioningActor, string, string, *domain.WriteCondition) error
	DeleteMembership(context.Context, domain.ProvisioningActor, string, string, string, *domain.WriteCondition) error
}

type ResourceDeleter struct{ store LeafResourceStore }

func NewResourceDeleter(store LeafResourceStore) *ResourceDeleter {
	return &ResourceDeleter{store: store}
}

func (s *ResourceDeleter) DeleteDomain(ctx context.Context, actor domain.ProvisioningActor, tenantID, hostname string, condition *domain.WriteCondition) error {
	if err := actor.Validate(); err != nil {
		return err
	}
	id, err := domain.NormalizeID("tenant_id", tenantID)
	if err != nil {
		return err
	}
	host, err := domain.NormalizeHostname(hostname)
	if err != nil {
		return err
	}
	if err := s.store.DeleteDomain(ctx, actor, id, host, condition); err != nil {
		return fmt.Errorf("delete domain: %w", err)
	}
	return nil
}
func (s *ResourceDeleter) DeleteMembership(ctx context.Context, actor domain.ProvisioningActor, tenantID, organizationID, memberID string, condition *domain.WriteCondition) error {
	if err := actor.Validate(); err != nil {
		return err
	}
	tenant, err := domain.NormalizeID("tenant_id", tenantID)
	if err != nil {
		return err
	}
	org, err := domain.NormalizeID("organization_id", organizationID)
	if err != nil {
		return err
	}
	member, err := domain.NormalizeID("member_id", memberID)
	if err != nil {
		return err
	}
	if err := s.store.DeleteMembership(ctx, actor, tenant, org, member, condition); err != nil {
		return fmt.Errorf("delete membership: %w", err)
	}
	return nil
}
