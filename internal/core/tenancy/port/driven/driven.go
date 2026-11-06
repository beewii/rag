// Package driven declares persistence required by tenancy use cases.
package driven

import (
	"context"

	"github.com/kvitrvn/go-saas/internal/core/tenancy/domain"
)

type Store interface {
	EnsureTenant(context.Context, domain.ProvisioningActor, domain.Tenant, *domain.WriteCondition) (domain.Tenant, error)
	EnsureTenantDomain(context.Context, domain.ProvisioningActor, domain.TenantDomain, *domain.WriteCondition) (domain.TenantDomain, error)
	EnsureOrganization(context.Context, domain.ProvisioningActor, domain.Organization, *domain.WriteCondition) (domain.Organization, error)
	EnsureOrganizationMembership(context.Context, domain.ProvisioningActor, domain.OrganizationMembership, *domain.WriteCondition) (domain.OrganizationMembership, error)
	ResolveActiveTenantByHostname(context.Context, string) (domain.Tenant, error)
	ListAccessibleOrganizations(context.Context, string, string) ([]domain.Organization, error)
	ResolveAccessibleOrganization(context.Context, string, string, string) (domain.OrganizationAccess, error)

	// Tenant-scoped reads for the console. They return metadata only: no
	// implementation may reach organization contents from tenant scope.
	ResolveTenantOrganization(context.Context, string, string) (domain.Organization, error)
	ListTenantOrganizations(context.Context, string) ([]domain.Organization, error)
	ListTenantAccounts(context.Context, string) ([]domain.Account, error)
	ListOrganizationMembers(context.Context, string, string) ([]domain.OrganizationMember, error)
	ListEvents(context.Context, string, int) ([]domain.Event, error)

	// Mutations. Each writes its audit records in the same transaction as the
	// change, so an applied change can never lack its record, and each enforces
	// the last-owner invariant under the same lock as the write.
	CreateOrganization(context.Context, domain.Actor, domain.Organization) (domain.Organization, error)
	SetOrganizationStatus(context.Context, domain.Actor, string, domain.Status) (domain.Organization, error)
	SetOrganizationMembership(context.Context, domain.Actor, domain.MembershipChange) (domain.OrganizationMembership, error)
	SetAccountStatus(context.Context, domain.Actor, string, domain.Status) (domain.Account, error)
	SetAccountTenantRole(context.Context, domain.Actor, string, domain.TenantRole) (domain.Account, error)
}
