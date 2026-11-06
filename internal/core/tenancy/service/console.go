package service

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/kvitrvn/go-saas/internal/core/tenancy/domain"
)

type accountCreator interface {
	CreateAccount(context.Context, domain.Actor, domain.AccountCreation) (domain.Account, error)
}

// maxAuditEvents bounds one audit page independently of retention policy.
const maxAuditEvents = 200

// authorizeTenant validates the actor and the permission it claims at tenant
// scope. An unparseable role holds no permission, so a value the database check
// constraint should have prevented still fails closed.
func authorizeTenant(actor domain.Actor, permission domain.Permission) (domain.Actor, error) {
	tenantID, userID, err := normalizeSubject(actor.TenantID, actor.UserID)
	if err != nil {
		return domain.Actor{}, domain.ErrForbidden
	}
	role, err := domain.ParseTenantRole(string(actor.TenantRole))
	if err != nil || !role.Permits(permission) {
		return domain.Actor{}, domain.ErrForbidden
	}
	actor.TenantID, actor.UserID, actor.TenantRole = tenantID, userID, role
	return actor, nil
}

// authorizeOrganization validates the actor against the role it holds in one
// organization. The access value comes from ResolveAccessibleOrganization, so
// it already proves an active membership.
func authorizeOrganization(actor domain.Actor, access domain.OrganizationAccess, permission domain.Permission) (domain.Actor, error) {
	tenantID, userID, err := normalizeSubject(actor.TenantID, actor.UserID)
	if err != nil {
		return domain.Actor{}, domain.ErrForbidden
	}
	if access.Organization.TenantID != tenantID {
		return domain.Actor{}, domain.ErrForbidden
	}
	role, err := domain.ParseOrganizationRole(string(access.Role))
	if err != nil || !role.Permits(permission) {
		return domain.Actor{}, domain.ErrForbidden
	}
	actor.TenantID, actor.UserID = tenantID, userID
	return actor, nil
}

func (s *Service) ListTenantOrganizations(ctx context.Context, actor domain.Actor) ([]domain.Organization, error) {
	actor, err := authorizeTenant(actor, domain.PermissionManageOrganizations)
	if err != nil {
		return nil, err
	}
	result, err := s.store.ListTenantOrganizations(ctx, actor.TenantID)
	if err != nil {
		return nil, fmt.Errorf("list tenant organizations: %w", err)
	}
	return result, nil
}

func (s *Service) ListTenantAccounts(ctx context.Context, actor domain.Actor) ([]domain.Account, error) {
	actor, err := authorizeTenant(actor, domain.PermissionManageAccounts)
	if err != nil {
		return nil, err
	}
	result, err := s.store.ListTenantAccounts(ctx, actor.TenantID)
	if err != nil {
		return nil, fmt.Errorf("list tenant accounts: %w", err)
	}
	return result, nil
}

func (s *Service) CreateAccount(ctx context.Context, actor domain.Actor, email string, role domain.TenantRole) (domain.Account, error) {
	actor, err := authorizeTenant(actor, domain.PermissionManageAccounts)
	if err != nil {
		return domain.Account{}, err
	}
	email = strings.ToLower(strings.TrimSpace(email))
	if email == "" || len(email) > 320 || !strings.Contains(email, "@") || strings.IndexFunc(email, func(r rune) bool { return r < 0x20 || r == 0x7f }) >= 0 {
		return domain.Account{}, &domain.ValidationError{Field: "email", Message: "must be a normalized email address"}
	}
	if role, err = domain.ParseTenantRole(string(role)); err != nil {
		return domain.Account{}, err
	}
	store, ok := s.store.(accountCreator)
	if !ok {
		return domain.Account{}, errors.New("account creation is unavailable")
	}
	item, err := store.CreateAccount(ctx, actor, domain.AccountCreation{TenantID: actor.TenantID, Email: email, TenantRole: role})
	if err != nil {
		return domain.Account{}, fmt.Errorf("create account: %w", err)
	}
	return item, nil
}

func (s *Service) ListAuditEvents(ctx context.Context, actor domain.Actor, limit int) ([]domain.Event, error) {
	actor, err := authorizeTenant(actor, domain.PermissionViewAuditLog)
	if err != nil {
		return nil, err
	}
	if limit <= 0 || limit > maxAuditEvents {
		limit = maxAuditEvents
	}
	result, err := s.store.ListEvents(ctx, actor.TenantID, limit)
	if err != nil {
		return nil, fmt.Errorf("list audit events: %w", err)
	}
	return result, nil
}

func (s *Service) CreateOrganization(ctx context.Context, actor domain.Actor, slug, name string) (domain.Organization, error) {
	actor, err := authorizeTenant(actor, domain.PermissionManageOrganizations)
	if err != nil {
		return domain.Organization{}, err
	}
	item := domain.Organization{TenantID: actor.TenantID, Status: domain.StatusActive}
	if item.Slug, err = domain.NormalizeSlug(slug); err != nil {
		return domain.Organization{}, err
	}
	if item.Name, err = domain.NormalizeName("name", name); err != nil {
		return domain.Organization{}, err
	}
	result, err := s.store.CreateOrganization(ctx, actor, item)
	if err != nil {
		return domain.Organization{}, fmt.Errorf("create organization: %w", err)
	}
	return result, nil
}

func (s *Service) SetOrganizationStatus(ctx context.Context, actor domain.Actor, slug string, status domain.Status) (domain.Organization, error) {
	actor, err := authorizeTenant(actor, domain.PermissionManageOrganizations)
	if err != nil {
		return domain.Organization{}, err
	}
	value, err := domain.NormalizeSlug(slug)
	if err != nil {
		return domain.Organization{}, domain.ErrNotFound
	}
	if status, err = domain.ParseStatus(string(status)); err != nil {
		return domain.Organization{}, err
	}
	result, err := s.store.SetOrganizationStatus(ctx, actor, value, status)
	if err != nil {
		return domain.Organization{}, fmt.Errorf("set organization status: %w", err)
	}
	return result, nil
}

// ListTenantOrganizationMembers serves the console. It resolves the
// organization by slug without a membership, which is why it needs the
// tenant-scoped permission rather than an organization role.
func (s *Service) ListTenantOrganizationMembers(ctx context.Context, actor domain.Actor, slug string) (domain.Organization, []domain.OrganizationMember, error) {
	actor, err := authorizeTenant(actor, domain.PermissionManageOrganizations)
	if err != nil {
		return domain.Organization{}, nil, err
	}
	value, err := domain.NormalizeSlug(slug)
	if err != nil {
		return domain.Organization{}, nil, domain.ErrNotFound
	}
	organization, err := s.store.ResolveTenantOrganization(ctx, actor.TenantID, value)
	if err != nil {
		return domain.Organization{}, nil, fmt.Errorf("resolve tenant organization: %w", err)
	}
	members, err := s.store.ListOrganizationMembers(ctx, actor.TenantID, organization.ID)
	if err != nil {
		return domain.Organization{}, nil, fmt.Errorf("list organization members: %w", err)
	}
	return organization, members, nil
}

// SetTenantOrganizationMembership is the console path. A tenant owner granting
// itself a membership here is how it reaches an organization's contents, and
// the audit record the store writes is what makes that visible.
func (s *Service) SetTenantOrganizationMembership(ctx context.Context, actor domain.Actor, slug, userID string, role domain.OrganizationRole, status domain.Status) (domain.OrganizationMembership, error) {
	actor, err := authorizeTenant(actor, domain.PermissionManageOrganizations)
	if err != nil {
		return domain.OrganizationMembership{}, err
	}
	value, err := domain.NormalizeSlug(slug)
	if err != nil {
		return domain.OrganizationMembership{}, domain.ErrNotFound
	}
	organization, err := s.store.ResolveTenantOrganization(ctx, actor.TenantID, value)
	if err != nil {
		return domain.OrganizationMembership{}, fmt.Errorf("resolve tenant organization: %w", err)
	}
	return s.setMembership(ctx, actor, organization.ID, userID, role, status, true)
}

func (s *Service) ListOrganizationMembers(ctx context.Context, actor domain.Actor, access domain.OrganizationAccess) ([]domain.OrganizationMember, error) {
	actor, err := authorizeOrganization(actor, access, domain.PermissionManageOrganizationMembers)
	if err != nil {
		return nil, err
	}
	result, err := s.store.ListOrganizationMembers(ctx, actor.TenantID, access.Organization.ID)
	if err != nil {
		return nil, fmt.Errorf("list organization members: %w", err)
	}
	return result, nil
}

func (s *Service) SetOrganizationMembership(ctx context.Context, actor domain.Actor, access domain.OrganizationAccess, userID string, role domain.OrganizationRole, status domain.Status) (domain.OrganizationMembership, error) {
	actor, err := authorizeOrganization(actor, access, domain.PermissionManageOrganizationMembers)
	if err != nil {
		return domain.OrganizationMembership{}, err
	}
	return s.setMembership(ctx, actor, access.Organization.ID, userID, role, status, access.Role.Permits(domain.PermissionManageOrganizationOwners))
}

func (s *Service) setMembership(ctx context.Context, actor domain.Actor, organizationID, userID string, role domain.OrganizationRole, status domain.Status, manageOwners bool) (domain.OrganizationMembership, error) {
	membership := domain.OrganizationMembership{TenantID: actor.TenantID, OrganizationID: organizationID}
	var err error
	if membership.UserID, err = domain.NormalizeID("user_id", userID); err != nil {
		return domain.OrganizationMembership{}, err
	}
	if membership.Role, err = domain.ParseOrganizationRole(string(role)); err != nil {
		return domain.OrganizationMembership{}, err
	}
	if membership.Status, err = domain.ParseStatus(string(status)); err != nil {
		return domain.OrganizationMembership{}, err
	}
	if membership.Role == domain.OrganizationRoleOwner && !manageOwners {
		return domain.OrganizationMembership{}, domain.ErrForbidden
	}
	result, err := s.store.SetOrganizationMembership(ctx, actor, domain.MembershipChange{Membership: membership, ManageOwners: manageOwners})
	if err != nil {
		return domain.OrganizationMembership{}, fmt.Errorf("set organization membership: %w", err)
	}
	return result, nil
}

func (s *Service) SetAccountStatus(ctx context.Context, actor domain.Actor, userID string, status domain.Status) (domain.Account, error) {
	actor, err := authorizeTenant(actor, domain.PermissionManageAccounts)
	if err != nil {
		return domain.Account{}, err
	}
	if userID, err = domain.NormalizeID("user_id", userID); err != nil {
		return domain.Account{}, err
	}
	if status, err = domain.ParseStatus(string(status)); err != nil {
		return domain.Account{}, err
	}
	result, err := s.store.SetAccountStatus(ctx, actor, userID, status)
	if err != nil {
		return domain.Account{}, fmt.Errorf("set account status: %w", err)
	}
	return result, nil
}

func (s *Service) SetAccountTenantRole(ctx context.Context, actor domain.Actor, userID string, role domain.TenantRole) (domain.Account, error) {
	actor, err := authorizeTenant(actor, domain.PermissionManageAccounts)
	if err != nil {
		return domain.Account{}, err
	}
	if userID, err = domain.NormalizeID("user_id", userID); err != nil {
		return domain.Account{}, err
	}
	if role, err = domain.ParseTenantRole(string(role)); err != nil {
		return domain.Account{}, err
	}
	result, err := s.store.SetAccountTenantRole(ctx, actor, userID, role)
	if err != nil {
		return domain.Account{}, fmt.Errorf("set account tenant role: %w", err)
	}
	return result, nil
}
