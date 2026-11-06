// Package service exposes tenancy provisioning and access-resolution use cases.
package service

import (
	"context"
	"fmt"

	"github.com/kvitrvn/go-saas/internal/core/tenancy/domain"
	"github.com/kvitrvn/go-saas/internal/core/tenancy/port/driven"
)

type Service struct{ store driven.Store }

func New(store driven.Store) *Service { return &Service{store: store} }

func (s *Service) EnsureTenant(ctx context.Context, actor domain.ProvisioningActor, tenant domain.Tenant, condition *domain.WriteCondition) (domain.Tenant, error) {
	if err := actor.Validate(); err != nil {
		return domain.Tenant{}, err
	}
	var err error
	if tenant.ID, err = domain.NormalizeID("tenant_id", tenant.ID); err != nil {
		return domain.Tenant{}, err
	}
	if tenant.Slug, err = domain.NormalizeSlug(tenant.Slug); err != nil {
		return domain.Tenant{}, err
	}
	if tenant.Name, err = domain.NormalizeName("name", tenant.Name); err != nil {
		return domain.Tenant{}, err
	}
	if tenant.Status, err = domain.ParseStatus(string(tenant.Status)); err != nil {
		return domain.Tenant{}, err
	}
	result, err := s.store.EnsureTenant(ctx, actor, tenant, condition)
	if err != nil {
		return domain.Tenant{}, fmt.Errorf("ensure tenant: %w", err)
	}
	return result, nil
}

func (s *Service) EnsureTenantDomain(ctx context.Context, actor domain.ProvisioningActor, item domain.TenantDomain, condition *domain.WriteCondition) (domain.TenantDomain, error) {
	if err := actor.Validate(); err != nil {
		return domain.TenantDomain{}, err
	}
	var err error
	if item.TenantID, err = domain.NormalizeID("tenant_id", item.TenantID); err != nil {
		return domain.TenantDomain{}, err
	}
	if item.Hostname, err = domain.NormalizeHostname(item.Hostname); err != nil {
		return domain.TenantDomain{}, err
	}
	if item.Status, err = domain.ParseStatus(string(item.Status)); err != nil {
		return domain.TenantDomain{}, err
	}
	result, err := s.store.EnsureTenantDomain(ctx, actor, item, condition)
	if err != nil {
		return domain.TenantDomain{}, fmt.Errorf("ensure tenant domain: %w", err)
	}
	return result, nil
}

func (s *Service) EnsureOrganization(ctx context.Context, actor domain.ProvisioningActor, item domain.Organization, condition *domain.WriteCondition) (domain.Organization, error) {
	if err := actor.Validate(); err != nil {
		return domain.Organization{}, err
	}
	var err error
	if item.ID, err = domain.NormalizeID("organization_id", item.ID); err != nil {
		return domain.Organization{}, err
	}
	if item.TenantID, err = domain.NormalizeID("tenant_id", item.TenantID); err != nil {
		return domain.Organization{}, err
	}
	if item.Slug, err = domain.NormalizeSlug(item.Slug); err != nil {
		return domain.Organization{}, err
	}
	if item.Name, err = domain.NormalizeName("name", item.Name); err != nil {
		return domain.Organization{}, err
	}
	if item.Status, err = domain.ParseStatus(string(item.Status)); err != nil {
		return domain.Organization{}, err
	}
	result, err := s.store.EnsureOrganization(ctx, actor, item, condition)
	if err != nil {
		return domain.Organization{}, fmt.Errorf("ensure organization: %w", err)
	}
	return result, nil
}

func (s *Service) EnsureOrganizationMembership(ctx context.Context, actor domain.ProvisioningActor, item domain.OrganizationMembership, condition *domain.WriteCondition) (domain.OrganizationMembership, error) {
	if err := actor.Validate(); err != nil {
		return domain.OrganizationMembership{}, err
	}
	var err error
	if item.TenantID, err = domain.NormalizeID("tenant_id", item.TenantID); err != nil {
		return domain.OrganizationMembership{}, err
	}
	if item.OrganizationID, err = domain.NormalizeID("organization_id", item.OrganizationID); err != nil {
		return domain.OrganizationMembership{}, err
	}
	if item.UserID, err = domain.NormalizeID("user_id", item.UserID); err != nil {
		return domain.OrganizationMembership{}, err
	}
	if item.Role, err = domain.ParseOrganizationRole(string(item.Role)); err != nil {
		return domain.OrganizationMembership{}, err
	}
	if item.Status, err = domain.ParseStatus(string(item.Status)); err != nil {
		return domain.OrganizationMembership{}, err
	}
	result, err := s.store.EnsureOrganizationMembership(ctx, actor, item, condition)
	if err != nil {
		return domain.OrganizationMembership{}, fmt.Errorf("ensure organization membership: %w", err)
	}
	return result, nil
}

func (s *Service) ResolveActiveTenantByHostname(ctx context.Context, hostname string) (domain.Tenant, error) {
	value, err := domain.NormalizeHostname(hostname)
	if err != nil {
		return domain.Tenant{}, domain.ErrNotFound
	}
	result, err := s.store.ResolveActiveTenantByHostname(ctx, value)
	if err != nil {
		return domain.Tenant{}, fmt.Errorf("resolve tenant: %w", err)
	}
	return result, nil
}

func (s *Service) ListAccessibleOrganizations(ctx context.Context, tenantID, userID string) ([]domain.Organization, error) {
	tenantID, userID, err := normalizeSubject(tenantID, userID)
	if err != nil {
		return nil, err
	}
	result, err := s.store.ListAccessibleOrganizations(ctx, tenantID, userID)
	if err != nil {
		return nil, fmt.Errorf("list accessible organizations: %w", err)
	}
	return result, nil
}

func (s *Service) ResolveAccessibleOrganization(ctx context.Context, tenantID, userID, slug string) (domain.OrganizationAccess, error) {
	tenantID, userID, err := normalizeSubject(tenantID, userID)
	if err != nil {
		return domain.OrganizationAccess{}, err
	}
	value, err := domain.NormalizeSlug(slug)
	if err != nil {
		return domain.OrganizationAccess{}, domain.ErrNotFound
	}
	result, err := s.store.ResolveAccessibleOrganization(ctx, tenantID, userID, value)
	if err != nil {
		return domain.OrganizationAccess{}, fmt.Errorf("resolve accessible organization: %w", err)
	}
	return result, nil
}

// normalizeSubject guards the tenant and user identifiers that reach the store,
// where the tenant identifier becomes the row-security context. A request can
// carry either value, so an unusable one reports ErrNotFound rather than a
// validation error the caller would have to translate.
func normalizeSubject(tenantID, userID string) (string, string, error) {
	tenantID, err := domain.NormalizeID("tenant_id", tenantID)
	if err != nil {
		return "", "", domain.ErrNotFound
	}
	userID, err = domain.NormalizeID("user_id", userID)
	if err != nil {
		return "", "", domain.ErrNotFound
	}
	return tenantID, userID, nil
}
