// Package driven declares persistence required by standalone platform use cases.
package driven

import (
	"context"

	"github.com/kvitrvn/go-saas/internal/core/platform/domain"
)

type Store interface {
	ListTenants(context.Context) ([]domain.Tenant, error)
	CreateTenant(context.Context, domain.Actor, domain.CreateTenant) (domain.Tenant, error)
	SetTenantStatus(context.Context, domain.Actor, string, domain.Status) error
	SetDomainStatus(context.Context, domain.Actor, string, string, domain.Status) error
}
