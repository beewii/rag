package service

import (
	"context"
	"errors"
	"testing"

	"github.com/kvitrvn/go-saas/internal/core/tenancy/domain"
)

const (
	testTenant       = "00000000-0000-0000-0000-000000000101"
	testOrganization = "00000000-0000-0000-0000-000000000102"
	testUser         = "00000000-0000-0000-0000-000000000103"
)

type recordingStore struct {
	tenant       domain.Tenant
	tenantDomain domain.TenantDomain
	organization domain.Organization
	membership   domain.OrganizationMembership
	hostname     string
	listTenant   string
	listUser     string
	resolveSlug  string
	actor        domain.Actor
	change       domain.MembershipChange
	eventLimit   int
	account      domain.Account
	calls        int
	err          error
}

func (s *recordingStore) EnsureTenant(_ context.Context, actor domain.ProvisioningActor, item domain.Tenant, condition *domain.WriteCondition) (domain.Tenant, error) {
	s.calls, s.tenant = s.calls+1, item
	return item, s.err
}
func (s *recordingStore) EnsureTenantDomain(_ context.Context, actor domain.ProvisioningActor, item domain.TenantDomain, condition *domain.WriteCondition) (domain.TenantDomain, error) {
	s.calls, s.tenantDomain = s.calls+1, item
	return item, s.err
}
func (s *recordingStore) EnsureOrganization(_ context.Context, actor domain.ProvisioningActor, item domain.Organization, condition *domain.WriteCondition) (domain.Organization, error) {
	s.calls, s.organization = s.calls+1, item
	return item, s.err
}
func (s *recordingStore) EnsureOrganizationMembership(_ context.Context, actor domain.ProvisioningActor, item domain.OrganizationMembership, condition *domain.WriteCondition) (domain.OrganizationMembership, error) {
	s.calls, s.membership = s.calls+1, item
	return item, s.err
}
func (s *recordingStore) ResolveActiveTenantByHostname(_ context.Context, hostname string) (domain.Tenant, error) {
	s.calls, s.hostname = s.calls+1, hostname
	return domain.Tenant{ID: testTenant, Slug: "demo", Name: "Demo"}, s.err
}
func (s *recordingStore) ListAccessibleOrganizations(_ context.Context, tenantID, userID string) ([]domain.Organization, error) {
	s.calls, s.listTenant, s.listUser = s.calls+1, tenantID, userID
	return nil, s.err
}
func (s *recordingStore) ResolveAccessibleOrganization(_ context.Context, tenantID, userID, slug string) (domain.OrganizationAccess, error) {
	s.calls, s.listTenant, s.listUser, s.resolveSlug = s.calls+1, tenantID, userID, slug
	return domain.OrganizationAccess{}, s.err
}
func (s *recordingStore) ResolveTenantOrganization(_ context.Context, tenantID, slug string) (domain.Organization, error) {
	s.calls, s.listTenant, s.resolveSlug = s.calls+1, tenantID, slug
	return domain.Organization{ID: testOrganization, TenantID: tenantID, Slug: slug, Name: "Main", Status: domain.StatusActive}, s.err
}
func (s *recordingStore) ListTenantOrganizations(_ context.Context, tenantID string) ([]domain.Organization, error) {
	s.calls, s.listTenant = s.calls+1, tenantID
	return nil, s.err
}
func (s *recordingStore) ListTenantAccounts(_ context.Context, tenantID string) ([]domain.Account, error) {
	s.calls, s.listTenant = s.calls+1, tenantID
	return nil, s.err
}
func (s *recordingStore) ListOrganizationMembers(_ context.Context, tenantID, organizationID string) ([]domain.OrganizationMember, error) {
	s.calls, s.listTenant = s.calls+1, tenantID
	return nil, s.err
}
func (s *recordingStore) ListEvents(_ context.Context, tenantID string, limit int) ([]domain.Event, error) {
	s.calls, s.listTenant, s.eventLimit = s.calls+1, tenantID, limit
	return nil, s.err
}
func (s *recordingStore) CreateOrganization(_ context.Context, actor domain.Actor, item domain.Organization) (domain.Organization, error) {
	s.calls, s.actor, s.organization = s.calls+1, actor, item
	return item, s.err
}
func (s *recordingStore) CreateAccount(_ context.Context, actor domain.Actor, input domain.AccountCreation) (domain.Account, error) {
	s.calls, s.actor = s.calls+1, actor
	s.account = domain.Account{TenantID: input.TenantID, Email: input.Email, TenantRole: input.TenantRole}
	return s.account, s.err
}
func (s *recordingStore) SetOrganizationStatus(_ context.Context, actor domain.Actor, slug string, status domain.Status) (domain.Organization, error) {
	s.calls, s.actor, s.resolveSlug = s.calls+1, actor, slug
	return domain.Organization{Slug: slug, Status: status}, s.err
}
func (s *recordingStore) SetOrganizationMembership(_ context.Context, actor domain.Actor, change domain.MembershipChange) (domain.OrganizationMembership, error) {
	s.calls, s.actor, s.change = s.calls+1, actor, change
	return change.Membership, s.err
}
func (s *recordingStore) SetAccountStatus(_ context.Context, actor domain.Actor, userID string, status domain.Status) (domain.Account, error) {
	s.calls, s.actor, s.listUser = s.calls+1, actor, userID
	return domain.Account{UserID: userID, Status: status}, s.err
}
func (s *recordingStore) SetAccountTenantRole(_ context.Context, actor domain.Actor, userID string, role domain.TenantRole) (domain.Account, error) {
	s.calls, s.actor, s.listUser = s.calls+1, actor, userID
	return domain.Account{UserID: userID, TenantRole: role}, s.err
}

func TestEnsureNormalizesRepresentationsBeforeStoring(t *testing.T) {
	store := &recordingStore{}
	service := New(store)
	ctx := context.Background()

	if _, err := service.EnsureTenant(ctx, domain.ProvisioningActor{URI: "spiffe://control.example/provisioner", RequestID: "0123456789abcdef0123456789abcdef"}, domain.Tenant{ID: testTenant, Slug: " DEMO ", Name: "  Demo  ", Status: " active "}, nil); err != nil {
		t.Fatal(err)
	}
	if store.tenant.Slug != "demo" || store.tenant.Name != "Demo" || store.tenant.Status != domain.StatusActive {
		t.Fatalf("tenant=%+v", store.tenant)
	}

	if _, err := service.EnsureTenantDomain(ctx, domain.ProvisioningActor{URI: "spiffe://control.example/provisioner", RequestID: "0123456789abcdef0123456789abcdef"}, domain.TenantDomain{TenantID: testTenant, Hostname: " Demo.LocalHost ", Status: domain.StatusSuspended}, nil); err != nil {
		t.Fatal(err)
	}
	if store.tenantDomain.Hostname != "demo.localhost" {
		t.Fatalf("hostname=%q", store.tenantDomain.Hostname)
	}

	if _, err := service.EnsureOrganization(ctx, domain.ProvisioningActor{URI: "spiffe://control.example/provisioner", RequestID: "0123456789abcdef0123456789abcdef"}, domain.Organization{ID: testOrganization, TenantID: testTenant, Slug: "MAIN", Name: " Main ", Status: domain.StatusActive}, nil); err != nil {
		t.Fatal(err)
	}
	if store.organization.Slug != "main" || store.organization.Name != "Main" {
		t.Fatalf("organization=%+v", store.organization)
	}

	if _, err := service.EnsureOrganizationMembership(ctx, domain.ProvisioningActor{URI: "spiffe://control.example/provisioner", RequestID: "0123456789abcdef0123456789abcdef"}, domain.OrganizationMembership{TenantID: testTenant, OrganizationID: testOrganization, UserID: testUser, Role: " owner ", Status: domain.StatusActive}, nil); err != nil {
		t.Fatal(err)
	}
	if store.membership.UserID != testUser || store.membership.Role != domain.OrganizationRoleOwner {
		t.Fatalf("membership=%+v", store.membership)
	}
}

// Identifiers are generated by the control plane, so the use case rejects a
// non-canonical UUID instead of trusting the adapter that passed it.
func TestEnsureRejectsInvalidRepresentationsWithoutTouchingTheStore(t *testing.T) {
	ctx := context.Background()
	tests := []struct {
		name  string
		call  func(*Service) error
		field string
	}{
		{name: "tenant id", field: "tenant_id", call: func(s *Service) error {
			_, err := s.EnsureTenant(ctx, domain.ProvisioningActor{URI: "spiffe://control.example/provisioner", RequestID: "0123456789abcdef0123456789abcdef"}, domain.Tenant{ID: "not-a-uuid", Slug: "demo", Name: "Demo", Status: domain.StatusActive}, nil)
			return err
		}},
		{name: "uppercase tenant id", field: "tenant_id", call: func(s *Service) error {
			_, err := s.EnsureTenant(ctx, domain.ProvisioningActor{URI: "spiffe://control.example/provisioner", RequestID: "0123456789abcdef0123456789abcdef"}, domain.Tenant{ID: "00000000-0000-0000-0000-00000000010A", Slug: "demo", Name: "Demo", Status: domain.StatusActive}, nil)
			return err
		}},
		{name: "tenant slug", field: "slug", call: func(s *Service) error {
			_, err := s.EnsureTenant(ctx, domain.ProvisioningActor{URI: "spiffe://control.example/provisioner", RequestID: "0123456789abcdef0123456789abcdef"}, domain.Tenant{ID: testTenant, Slug: "-bad-", Name: "Demo", Status: domain.StatusActive}, nil)
			return err
		}},
		{name: "tenant status", field: "status", call: func(s *Service) error {
			_, err := s.EnsureTenant(ctx, domain.ProvisioningActor{URI: "spiffe://control.example/provisioner", RequestID: "0123456789abcdef0123456789abcdef"}, domain.Tenant{ID: testTenant, Slug: "demo", Name: "Demo", Status: "deleted"}, nil)
			return err
		}},
		{name: "domain hostname", field: "hostname", call: func(s *Service) error {
			_, err := s.EnsureTenantDomain(ctx, domain.ProvisioningActor{URI: "spiffe://control.example/provisioner", RequestID: "0123456789abcdef0123456789abcdef"}, domain.TenantDomain{TenantID: testTenant, Hostname: "https://demo.localhost/x", Status: domain.StatusActive}, nil)
			return err
		}},
		{name: "organization id", field: "organization_id", call: func(s *Service) error {
			_, err := s.EnsureOrganization(ctx, domain.ProvisioningActor{URI: "spiffe://control.example/provisioner", RequestID: "0123456789abcdef0123456789abcdef"}, domain.Organization{ID: "1", TenantID: testTenant, Slug: "main", Name: "Main", Status: domain.StatusActive}, nil)
			return err
		}},
		{name: "membership user id", field: "user_id", call: func(s *Service) error {
			_, err := s.EnsureOrganizationMembership(ctx, domain.ProvisioningActor{URI: "spiffe://control.example/provisioner", RequestID: "0123456789abcdef0123456789abcdef"}, domain.OrganizationMembership{TenantID: testTenant, OrganizationID: testOrganization, UserID: "", Role: domain.OrganizationRoleMember, Status: domain.StatusActive}, nil)
			return err
		}},
		{name: "membership role", field: "role", call: func(s *Service) error {
			_, err := s.EnsureOrganizationMembership(ctx, domain.ProvisioningActor{URI: "spiffe://control.example/provisioner", RequestID: "0123456789abcdef0123456789abcdef"}, domain.OrganizationMembership{TenantID: testTenant, OrganizationID: testOrganization, UserID: testUser, Role: "superuser", Status: domain.StatusActive}, nil)
			return err
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := &recordingStore{}
			err := tt.call(New(store))
			var validation *domain.ValidationError
			if !errors.As(err, &validation) {
				t.Fatalf("error=%v, want a validation error", err)
			}
			if validation.Field != tt.field {
				t.Fatalf("field=%q, want %q", validation.Field, tt.field)
			}
			if store.calls != 0 {
				t.Fatalf("store was called %d times", store.calls)
			}
		})
	}
}

// Wrapping must not hide the sentinels the adapters map to status codes.
func TestStoreSentinelsSurviveWrapping(t *testing.T) {
	ctx := context.Background()
	for _, sentinel := range []error{domain.ErrNotFound, domain.ErrConflict} {
		service := New(&recordingStore{err: sentinel})
		if _, err := service.EnsureTenant(ctx, domain.ProvisioningActor{URI: "spiffe://control.example/provisioner", RequestID: "0123456789abcdef0123456789abcdef"}, domain.Tenant{ID: testTenant, Slug: "demo", Name: "Demo", Status: domain.StatusActive}, nil); !errors.Is(err, sentinel) {
			t.Fatalf("ensure tenant error=%v", err)
		}
		if _, err := service.ListAccessibleOrganizations(ctx, testTenant, testUser); !errors.Is(err, sentinel) {
			t.Fatalf("list error=%v", err)
		}
	}
}

// Host dispatch and route slugs come from the request, so a malformed value is
// a miss rather than an error the caller has to classify.
func TestUnusableLookupInputsReportNotFoundWithoutQuerying(t *testing.T) {
	ctx := context.Background()
	store := &recordingStore{}
	service := New(store)

	if _, err := service.ResolveActiveTenantByHostname(ctx, "not a hostname"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("hostname error=%v", err)
	}
	if _, err := service.ResolveAccessibleOrganization(ctx, testTenant, testUser, "Not A Slug"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("slug error=%v", err)
	}
	if store.calls != 0 {
		t.Fatalf("store was called %d times", store.calls)
	}

	if _, err := service.ResolveActiveTenantByHostname(ctx, " Demo.LocalHost "); err != nil {
		t.Fatal(err)
	}
	if store.hostname != "demo.localhost" {
		t.Fatalf("hostname=%q", store.hostname)
	}
	if _, err := service.ResolveAccessibleOrganization(ctx, testTenant, testUser, "MAIN"); err != nil {
		t.Fatal(err)
	}
	if store.resolveSlug != "main" || store.listTenant != testTenant || store.listUser != testUser {
		t.Fatalf("tenant=%q user=%q slug=%q", store.listTenant, store.listUser, store.resolveSlug)
	}
}

// The tenant identifier becomes the row-security context, so a malformed one
// must never reach set_config.
func TestUnusableSubjectIdentifiersNeverReachTheStore(t *testing.T) {
	ctx := context.Background()
	store := &recordingStore{}
	service := New(store)

	if _, err := service.ListAccessibleOrganizations(ctx, "not-a-uuid", testUser); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("list tenant error=%v", err)
	}
	if _, err := service.ResolveAccessibleOrganization(ctx, testTenant, "", "main"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("resolve user error=%v", err)
	}
	if store.calls != 0 {
		t.Fatalf("store was called %d times", store.calls)
	}
}
