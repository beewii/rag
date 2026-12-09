// Package driven declares persistence required by standalone platform use cases.
package driven

import (
	"context"
	"time"

	"github.com/beewii/rag/internal/core/platform/domain"
)

type Store interface {
	ListTenants(context.Context) ([]domain.Tenant, error)
	CreateTenant(context.Context, domain.Actor, domain.CreateTenant) (domain.Tenant, error)
	SetTenantStatus(context.Context, domain.Actor, string, domain.Status) error
	SetDomainStatus(context.Context, domain.Actor, string, string, domain.Status) error
	// ScheduleTenantDeletion suspends the tenant and sets its purge after the
	// retention; a tenant already pending deletion keeps its schedule.
	ScheduleTenantDeletion(context.Context, domain.Actor, string, time.Duration) error
	// CancelTenantDeletion takes back a pending deletion and leaves the tenant
	// suspended; a tenant with none pending is unchanged.
	CancelTenantDeletion(context.Context, domain.Actor, string) error
	// SetTenantLimits sets the most active members of the tenant, 0 for none.
	SetTenantLimits(context.Context, domain.Actor, string, int64) error
}
