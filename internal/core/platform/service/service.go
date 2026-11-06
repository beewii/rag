// Package service authorizes and orchestrates standalone platform operations.
package service

import (
	"context"
	"fmt"
	"strings"

	"github.com/kvitrvn/go-saas/internal/core/platform/domain"
	"github.com/kvitrvn/go-saas/internal/core/platform/port/driven"
)

type Service struct {
	store            driven.Store
	reservedHostname string
}

func New(store driven.Store, reservedHostname ...string) *Service {
	reserved := ""
	if len(reservedHostname) > 0 {
		reserved = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(reservedHostname[0])), ".")
	}
	return &Service{store: store, reservedHostname: reserved}
}

func (s *Service) ListTenants(ctx context.Context, actor domain.Actor) ([]domain.Tenant, error) {
	if err := domain.Authorize(actor); err != nil {
		return nil, err
	}
	items, err := s.store.ListTenants(ctx)
	if err != nil {
		return nil, fmt.Errorf("list platform tenants: %w", err)
	}
	return items, nil
}
func (s *Service) CreateTenant(ctx context.Context, actor domain.Actor, input domain.CreateTenant) (domain.Tenant, error) {
	if err := domain.Authorize(actor); err != nil {
		return domain.Tenant{}, err
	}
	input, err := domain.NormalizeCreate(input)
	if err != nil {
		return domain.Tenant{}, err
	}
	if input.Domain != "" && input.Domain == s.reservedHostname {
		return domain.Tenant{}, &domain.ValidationError{Field: "domain", Message: "is reserved by the shared application origin"}
	}
	item, err := s.store.CreateTenant(ctx, actor, input)
	if err != nil {
		return domain.Tenant{}, fmt.Errorf("create platform tenant: %w", err)
	}
	return item, nil
}
func (s *Service) SetTenantStatus(ctx context.Context, actor domain.Actor, tenantID string, status domain.Status) error {
	if err := domain.Authorize(actor); err != nil {
		return err
	}
	var err error
	if tenantID, err = domain.NormalizeID(tenantID); err != nil {
		return err
	}
	if status, err = domain.ParseStatus(string(status)); err != nil {
		return err
	}
	if err := s.store.SetTenantStatus(ctx, actor, tenantID, status); err != nil {
		return fmt.Errorf("set platform tenant status: %w", err)
	}
	return nil
}
func (s *Service) SetDomainStatus(ctx context.Context, actor domain.Actor, tenantID, hostname string, status domain.Status) error {
	if err := domain.Authorize(actor); err != nil {
		return err
	}
	var err error
	if tenantID, err = domain.NormalizeID(tenantID); err != nil {
		return err
	}
	if hostname, err = domain.NormalizeHostname(hostname); err != nil {
		return err
	}
	if status, err = domain.ParseStatus(string(status)); err != nil {
		return err
	}
	if err := s.store.SetDomainStatus(ctx, actor, tenantID, hostname, status); err != nil {
		return fmt.Errorf("set platform domain status: %w", err)
	}
	return nil
}
