package service

import (
	"context"
	"errors"
	"testing"

	"github.com/kvitrvn/go-saas/internal/core/tenancy/domain"
)

func tenantOwner() domain.Actor {
	return domain.Actor{TenantID: testTenant, UserID: testUser, TenantRole: domain.TenantRoleOwner}
}
func tenantMember() domain.Actor {
	return domain.Actor{TenantID: testTenant, UserID: testUser, TenantRole: domain.TenantRoleMember}
}

// A refused permission must be decided before the store is reached, so a
// missing check can never be masked by a query that happens to return nothing.
func TestConsoleRefusesAMemberWithoutTouchingTheStore(t *testing.T) {
	ctx := context.Background()
	tests := []struct {
		name string
		call func(*Service, domain.Actor) error
	}{
		{name: "list organizations", call: func(s *Service, a domain.Actor) error {
			_, err := s.ListTenantOrganizations(ctx, a)
			return err
		}},
		{name: "list accounts", call: func(s *Service, a domain.Actor) error {
			_, err := s.ListTenantAccounts(ctx, a)
			return err
		}},
		{name: "list audit events", call: func(s *Service, a domain.Actor) error {
			_, err := s.ListAuditEvents(ctx, a, 10)
			return err
		}},
		{name: "create organization", call: func(s *Service, a domain.Actor) error {
			_, err := s.CreateOrganization(ctx, a, "main", "Main")
			return err
		}},
		{name: "set organization status", call: func(s *Service, a domain.Actor) error {
			_, err := s.SetOrganizationStatus(ctx, a, "main", domain.StatusSuspended)
			return err
		}},
		{name: "list organization members", call: func(s *Service, a domain.Actor) error {
			_, _, err := s.ListTenantOrganizationMembers(ctx, a, "main")
			return err
		}},
		{name: "set organization membership", call: func(s *Service, a domain.Actor) error {
			_, err := s.SetTenantOrganizationMembership(ctx, a, "main", testUser, domain.OrganizationRoleMember, domain.StatusActive)
			return err
		}},
		{name: "set account status", call: func(s *Service, a domain.Actor) error {
			_, err := s.SetAccountStatus(ctx, a, testUser, domain.StatusSuspended)
			return err
		}},
		{name: "set account tenant role", call: func(s *Service, a domain.Actor) error {
			_, err := s.SetAccountTenantRole(ctx, a, testUser, domain.TenantRoleOwner)
			return err
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := &recordingStore{}
			if err := tt.call(New(store), tenantMember()); !errors.Is(err, domain.ErrForbidden) {
				t.Fatalf("error=%v, want forbidden", err)
			}
			if store.calls != 0 {
				t.Fatalf("store was called %d times", store.calls)
			}
		})
	}
}

// A tenant role the vocabulary does not recognize holds nothing, so a value
// that escaped the database check constraint still fails closed.
func TestUnknownTenantRoleGrantsNothing(t *testing.T) {
	store := &recordingStore{}
	actor := domain.Actor{TenantID: testTenant, UserID: testUser, TenantRole: "superuser"}
	if _, err := New(store).ListTenantOrganizations(context.Background(), actor); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("error=%v, want forbidden", err)
	}
	if store.calls != 0 {
		t.Fatalf("store was called %d times", store.calls)
	}
}

func TestTenantOwnerReachesEveryConsoleRead(t *testing.T) {
	ctx := context.Background()
	store := &recordingStore{}
	service := New(store)
	if _, err := service.ListTenantOrganizations(ctx, tenantOwner()); err != nil {
		t.Fatal(err)
	}
	if _, err := service.ListTenantAccounts(ctx, tenantOwner()); err != nil {
		t.Fatal(err)
	}
	if _, err := service.ListAuditEvents(ctx, tenantOwner(), 0); err != nil {
		t.Fatal(err)
	}
	if store.eventLimit != maxAuditEvents {
		t.Fatalf("event limit=%d, want %d", store.eventLimit, maxAuditEvents)
	}
	if _, err := service.ListAuditEvents(ctx, tenantOwner(), maxAuditEvents*10); err != nil {
		t.Fatal(err)
	}
	if store.eventLimit != maxAuditEvents {
		t.Fatalf("unclamped event limit=%d", store.eventLimit)
	}
}

func TestCreateAccountNormalizesEmailAndRejectsHeaderInjection(t *testing.T) {
	store := &recordingStore{}
	service := New(store)
	account, err := service.CreateAccount(context.Background(), tenantOwner(), " OWNER@Example.COM ", domain.TenantRoleOwner)
	if err != nil {
		t.Fatal(err)
	}
	if account.Email != "owner@example.com" {
		t.Fatalf("email=%q", account.Email)
	}
	if _, err := service.CreateAccount(context.Background(), tenantOwner(), "owner@example.com\r\nBcc:x@example.com", domain.TenantRoleMember); err == nil {
		t.Fatal("header-injection email was accepted")
	}
}

// The tenant console owns ownership changes, so it always passes ManageOwners.
func TestTenantConsoleMembershipCarriesOwnershipAuthority(t *testing.T) {
	store := &recordingStore{}
	if _, err := New(store).SetTenantOrganizationMembership(context.Background(), tenantOwner(), "main", testUser, domain.OrganizationRoleOwner, domain.StatusActive); err != nil {
		t.Fatal(err)
	}
	if !store.change.ManageOwners || store.change.Membership.Role != domain.OrganizationRoleOwner {
		t.Fatalf("change=%+v", store.change)
	}
	if store.actor.UserID != testUser {
		t.Fatalf("actor=%+v", store.actor)
	}
}

func organizationAccess(role domain.OrganizationRole) domain.OrganizationAccess {
	return domain.OrganizationAccess{
		Organization: domain.Organization{ID: testOrganization, TenantID: testTenant, Slug: "main", Name: "Main", Status: domain.StatusActive},
		Role:         role,
	}
}

func TestOrganizationMemberCannotManageMembers(t *testing.T) {
	store := &recordingStore{}
	service := New(store)
	access := organizationAccess(domain.OrganizationRoleMember)
	if _, err := service.ListOrganizationMembers(context.Background(), tenantOwner(), access); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("list error=%v, want forbidden", err)
	}
	if _, err := service.SetOrganizationMembership(context.Background(), tenantOwner(), access, testUser, domain.OrganizationRoleMember, domain.StatusActive); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("set error=%v, want forbidden", err)
	}
	if store.calls != 0 {
		t.Fatalf("store was called %d times", store.calls)
	}
}

// An organization admin manages ordinary members but never ownership, and the
// store is told so rather than being asked to trust the request.
func TestOrganizationAdminCannotGrantOwnership(t *testing.T) {
	ctx := context.Background()
	store := &recordingStore{}
	service := New(store)
	access := organizationAccess(domain.OrganizationRoleAdmin)

	if _, err := service.SetOrganizationMembership(ctx, tenantMember(), access, testUser, domain.OrganizationRoleOwner, domain.StatusActive); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("grant ownership error=%v, want forbidden", err)
	}
	if store.calls != 0 {
		t.Fatalf("store was called %d times", store.calls)
	}
	if _, err := service.SetOrganizationMembership(ctx, tenantMember(), access, testUser, domain.OrganizationRoleMember, domain.StatusActive); err != nil {
		t.Fatal(err)
	}
	if store.change.ManageOwners {
		t.Fatal("an organization admin was given ownership authority")
	}
}

func TestOrganizationOwnerKeepsOwnershipAuthority(t *testing.T) {
	store := &recordingStore{}
	access := organizationAccess(domain.OrganizationRoleOwner)
	if _, err := New(store).SetOrganizationMembership(context.Background(), tenantMember(), access, testUser, domain.OrganizationRoleOwner, domain.StatusActive); err != nil {
		t.Fatal(err)
	}
	if !store.change.ManageOwners {
		t.Fatal("an organization owner lost ownership authority")
	}
}

// An access value from another tenant must never authorize anything, even when
// its role would otherwise permit the operation.
func TestOrganizationAccessFromAnotherTenantIsRefused(t *testing.T) {
	store := &recordingStore{}
	access := organizationAccess(domain.OrganizationRoleOwner)
	access.Organization.TenantID = "00000000-0000-0000-0000-000000000201"
	if _, err := New(store).ListOrganizationMembers(context.Background(), tenantOwner(), access); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("error=%v, want forbidden", err)
	}
	if store.calls != 0 {
		t.Fatalf("store was called %d times", store.calls)
	}
}

func TestLastOwnerSentinelSurvivesWrapping(t *testing.T) {
	ctx := context.Background()
	service := New(&recordingStore{err: domain.ErrLastOwner})
	if _, err := service.SetAccountTenantRole(ctx, tenantOwner(), testUser, domain.TenantRoleMember); !errors.Is(err, domain.ErrLastOwner) {
		t.Fatalf("tenant role error=%v", err)
	}
	if _, err := service.SetTenantOrganizationMembership(ctx, tenantOwner(), "main", testUser, domain.OrganizationRoleMember, domain.StatusActive); !errors.Is(err, domain.ErrLastOwner) {
		t.Fatalf("membership error=%v", err)
	}
}
