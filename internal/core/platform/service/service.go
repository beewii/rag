// Package service authorizes and orchestrates standalone platform operations.
package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/beewii/rag/internal/core/platform/domain"
	"github.com/beewii/rag/internal/core/platform/port/driven"
)

type Service struct {
	store            driven.Store
	reservedHostname string
	retention        time.Duration
}

// New serves the platform operations. reservedHostname is the shared
// application origin no tenant may claim; retention is how long a tenant
// stays pending deletion before its purge.
func New(store driven.Store, reservedHostname string, retention time.Duration) *Service {
	reserved := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(reservedHostname)), ".")
	return &Service{store: store, reservedHostname: reserved, retention: retention}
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

// ScheduleTenantDeletion, CancelTenantDeletion and SetTenantLimits serve the
// Host commands of platform plugins only.
func (s *Service) ScheduleTenantDeletion(ctx context.Context, actor domain.Actor, tenantID string) error {
	tenantID, err := authorizePlugin(actor, tenantID)
	if err != nil {
		return err
	}
	if s.retention < time.Second || s.retention > 3650*24*time.Hour {
		return errors.New("invalid deletion retention")
	}
	if err := s.store.ScheduleTenantDeletion(ctx, actor, tenantID, s.retention); err != nil {
		return fmt.Errorf("schedule platform tenant deletion: %w", err)
	}
	return nil
}

func (s *Service) CancelTenantDeletion(ctx context.Context, actor domain.Actor, tenantID string) error {
	tenantID, err := authorizePlugin(actor, tenantID)
	if err != nil {
		return err
	}
	if err := s.store.CancelTenantDeletion(ctx, actor, tenantID); err != nil {
		return fmt.Errorf("cancel platform tenant deletion: %w", err)
	}
	return nil
}

// SetTenantLimits sets how many active members the tenant may have, 0 for
// no limit. A lower limit suspends nobody: it refuses the next activations.
func (s *Service) SetTenantLimits(ctx context.Context, actor domain.Actor, tenantID string, maxActiveMembers uint32) error {
	tenantID, err := authorizePlugin(actor, tenantID)
	if err != nil {
		return err
	}
	if err := s.store.SetTenantLimits(ctx, actor, tenantID, int64(maxActiveMembers)); err != nil {
		return fmt.Errorf("set platform tenant limits: %w", err)
	}
	return nil
}

func authorizePlugin(actor domain.Actor, tenantID string) (string, error) {
	if err := domain.Authorize(actor); err != nil {
		return "", err
	}
	if !actor.IsPlugin() {
		return "", domain.ErrForbidden
	}
	return domain.NormalizeID(tenantID)
}
