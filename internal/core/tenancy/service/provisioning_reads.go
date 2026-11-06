package service

import (
	"context"
	"fmt"

	"github.com/kvitrvn/go-saas/internal/core/tenancy/domain"
)

// ProvisioningReadStore is separate from console queries: authorized control-plane
// readers include suspended resources and never impersonate a browser actor.
type ProvisioningReadStore interface {
	ReadTenant(context.Context, string) (domain.Tenant, error)
	ListProvisioningTenants(context.Context, domain.ReadPage) ([]domain.Tenant, error)
	ReadDomain(context.Context, string, string) (domain.TenantDomain, error)
	ListProvisioningDomains(context.Context, string, domain.ReadPage) ([]domain.TenantDomain, error)
	ReadOrganization(context.Context, string, string) (domain.Organization, error)
	ListProvisioningOrganizations(context.Context, string, domain.ReadPage) ([]domain.Organization, error)
	ReadMember(context.Context, string, string) (domain.Account, error)
	ListProvisioningMembers(context.Context, string, domain.ReadPage) ([]domain.Account, error)
	ReadMembership(context.Context, string, string, string) (domain.OrganizationMembership, error)
	ListProvisioningMemberships(context.Context, string, string, domain.ReadPage) ([]domain.OrganizationMembership, error)
}

type ProvisioningReader struct{ store ProvisioningReadStore }

func NewProvisioningReader(store ProvisioningReadStore) *ProvisioningReader {
	return &ProvisioningReader{store: store}
}

func (s *ProvisioningReader) ReadTenant(ctx context.Context, tenantID string) (domain.Tenant, error) {
	var err error
	tenantID, err = domain.NormalizeID("tenant_id", tenantID)
	if err != nil {
		return domain.Tenant{}, err
	}
	item, err := s.store.ReadTenant(ctx, tenantID)
	if err != nil {
		return domain.Tenant{}, fmt.Errorf("read provisioning tenant: %w", err)
	}
	return item, nil
}

func (s *ProvisioningReader) ListProvisioningTenants(ctx context.Context, page domain.ReadPage) ([]domain.Tenant, error) {
	if page.Limit < 1 || page.Limit > 1000 {
		return nil, &domain.ValidationError{Field: "limit", Message: "must be between 1 and 1000"}
	}
	items, err := s.store.ListProvisioningTenants(ctx, page)
	if err != nil {
		return nil, fmt.Errorf("list provisioning tenants: %w", err)
	}
	return items, nil
}

func (s *ProvisioningReader) ReadDomain(ctx context.Context, tenantID, hostname string) (domain.TenantDomain, error) {
	var err error
	tenantID, err = domain.NormalizeID("tenant_id", tenantID)
	if err != nil {
		return domain.TenantDomain{}, err
	}
	hostname, err = domain.NormalizeHostname(hostname)
	if err != nil {
		return domain.TenantDomain{}, err
	}
	item, err := s.store.ReadDomain(ctx, tenantID, hostname)
	if err != nil {
		return domain.TenantDomain{}, fmt.Errorf("read provisioning domain: %w", err)
	}
	return item, nil
}

func (s *ProvisioningReader) ListProvisioningDomains(ctx context.Context, tenantID string, page domain.ReadPage) ([]domain.TenantDomain, error) {
	var err error
	tenantID, err = domain.NormalizeID("tenantID", tenantID)
	if err != nil {
		return nil, err
	}
	if page.Limit < 1 || page.Limit > 1000 {
		return nil, &domain.ValidationError{Field: "limit", Message: "must be between 1 and 1000"}
	}
	items, err := s.store.ListProvisioningDomains(ctx, tenantID, page)
	if err != nil {
		return nil, fmt.Errorf("list provisioning domains: %w", err)
	}
	return items, nil
}

func (s *ProvisioningReader) ReadOrganization(ctx context.Context, tenantID, organizationID string) (domain.Organization, error) {
	var err error
	tenantID, err = domain.NormalizeID("tenant_id", tenantID)
	if err != nil {
		return domain.Organization{}, err
	}
	organizationID, err = domain.NormalizeID("organization_id", organizationID)
	if err != nil {
		return domain.Organization{}, err
	}
	item, err := s.store.ReadOrganization(ctx, tenantID, organizationID)
	if err != nil {
		return domain.Organization{}, fmt.Errorf("read provisioning organization: %w", err)
	}
	return item, nil
}

func (s *ProvisioningReader) ListProvisioningOrganizations(ctx context.Context, tenantID string, page domain.ReadPage) ([]domain.Organization, error) {
	var err error
	tenantID, err = domain.NormalizeID("tenantID", tenantID)
	if err != nil {
		return nil, err
	}
	if page.Limit < 1 || page.Limit > 1000 {
		return nil, &domain.ValidationError{Field: "limit", Message: "must be between 1 and 1000"}
	}
	items, err := s.store.ListProvisioningOrganizations(ctx, tenantID, page)
	if err != nil {
		return nil, fmt.Errorf("list provisioning organizations: %w", err)
	}
	return items, nil
}

func (s *ProvisioningReader) ReadMember(ctx context.Context, tenantID, memberID string) (domain.Account, error) {
	var err error
	tenantID, err = domain.NormalizeID("tenant_id", tenantID)
	if err != nil {
		return domain.Account{}, err
	}
	memberID, err = domain.NormalizeID("member_id", memberID)
	if err != nil {
		return domain.Account{}, err
	}
	item, err := s.store.ReadMember(ctx, tenantID, memberID)
	if err != nil {
		return domain.Account{}, fmt.Errorf("read provisioning member: %w", err)
	}
	return item, nil
}

func (s *ProvisioningReader) ListProvisioningMembers(ctx context.Context, tenantID string, page domain.ReadPage) ([]domain.Account, error) {
	var err error
	tenantID, err = domain.NormalizeID("tenantID", tenantID)
	if err != nil {
		return nil, err
	}
	if page.Limit < 1 || page.Limit > 1000 {
		return nil, &domain.ValidationError{Field: "limit", Message: "must be between 1 and 1000"}
	}
	items, err := s.store.ListProvisioningMembers(ctx, tenantID, page)
	if err != nil {
		return nil, fmt.Errorf("list provisioning members: %w", err)
	}
	return items, nil
}

func (s *ProvisioningReader) ReadMembership(ctx context.Context, tenantID, organizationID, memberID string) (domain.OrganizationMembership, error) {
	var err error
	tenantID, err = domain.NormalizeID("tenant_id", tenantID)
	if err != nil {
		return domain.OrganizationMembership{}, err
	}
	organizationID, err = domain.NormalizeID("organization_id", organizationID)
	if err != nil {
		return domain.OrganizationMembership{}, err
	}
	memberID, err = domain.NormalizeID("member_id", memberID)
	if err != nil {
		return domain.OrganizationMembership{}, err
	}
	item, err := s.store.ReadMembership(ctx, tenantID, organizationID, memberID)
	if err != nil {
		return domain.OrganizationMembership{}, fmt.Errorf("read provisioning membership: %w", err)
	}
	return item, nil
}

func (s *ProvisioningReader) ListProvisioningMemberships(ctx context.Context, tenantID, organizationID string, page domain.ReadPage) ([]domain.OrganizationMembership, error) {
	var err error
	tenantID, err = domain.NormalizeID("tenantID", tenantID)
	if err != nil {
		return nil, err
	}
	organizationID, err = domain.NormalizeID("organizationID", organizationID)
	if err != nil {
		return nil, err
	}
	if page.Limit < 1 || page.Limit > 1000 {
		return nil, &domain.ValidationError{Field: "limit", Message: "must be between 1 and 1000"}
	}
	items, err := s.store.ListProvisioningMemberships(ctx, tenantID, organizationID, page)
	if err != nil {
		return nil, fmt.Errorf("list provisioning memberships: %w", err)
	}
	return items, nil
}
