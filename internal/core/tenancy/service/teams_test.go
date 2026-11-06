package service

import (
	"context"
	"errors"
	"testing"

	"github.com/kvitrvn/go-saas/internal/core/tenancy/domain"
)

const testTeam = "00000000-0000-0000-0000-000000000104"

type teamStoreStub struct {
	TeamStore
	calls      int
	team       domain.Team
	membership domain.TeamMembership
	resolved   string
}

func (s *teamStoreStub) EnsureTeam(_ context.Context, _ domain.ProvisioningActor, item domain.Team, _ *domain.WriteCondition) (domain.Team, error) {
	s.calls++
	s.team = item
	return item, nil
}
func (s *teamStoreStub) EnsureTeamMembership(_ context.Context, _ domain.ProvisioningActor, item domain.TeamMembership, _ *domain.WriteCondition) (domain.TeamMembership, error) {
	s.calls++
	s.membership = item
	return item, nil
}
func (s *teamStoreStub) ResolveTeam(_ context.Context, _, _, slug string) (domain.Team, error) {
	s.calls++
	s.resolved = slug
	return domain.Team{TenantID: testTenant, OrganizationID: testOrganization, ID: testTeam, Slug: slug, Name: "Platform", Status: domain.StatusActive}, nil
}
func (s *teamStoreStub) SaveTeam(_ context.Context, _ domain.Actor, item domain.Team) (domain.Team, error) {
	s.calls++
	s.team = item
	return item, nil
}
func (s *teamStoreStub) CreateTeam(_ context.Context, _ domain.Actor, item domain.Team) (domain.Team, error) {
	s.calls++
	s.team = item
	return item, nil
}
func (s *teamStoreStub) SetTeamMembership(_ context.Context, _ domain.Actor, item domain.TeamMembership) (domain.TeamMembership, error) {
	s.calls++
	s.membership = item
	return item, nil
}

var teamProvisioner = domain.ProvisioningActor{URI: "spiffe://control.example/provisioner", RequestID: "0123456789abcdef0123456789abcdef"}

func teamAccess(role domain.OrganizationRole) domain.OrganizationAccess {
	return domain.OrganizationAccess{Organization: domain.Organization{ID: testOrganization, TenantID: testTenant, Slug: "main", Name: "Main", Status: domain.StatusActive}, Role: role}
}

func TestEnsureTeamNormalizesBeforeTheStore(t *testing.T) {
	store := &teamStoreStub{}
	teams := NewTeams(store)
	item, err := teams.EnsureTeam(context.Background(), teamProvisioner, domain.Team{TenantID: testTenant, OrganizationID: testOrganization, ID: testTeam, Slug: " PLATFORM ", Name: " Platform team ", Status: " suspended "}, nil)
	if err != nil || item.Slug != "platform" || item.Name != "Platform team" || item.Status != domain.StatusSuspended {
		t.Fatalf("normalized team = %+v, %v", item, err)
	}
	membership, err := teams.EnsureTeamMembership(context.Background(), teamProvisioner, domain.TeamMembership{TenantID: testTenant, OrganizationID: testOrganization, TeamID: testTeam, UserID: testUser, Status: " active "}, nil)
	if err != nil || membership.Status != domain.StatusActive {
		t.Fatalf("normalized membership = %+v, %v", membership, err)
	}
	calls := store.calls
	for _, invalid := range []error{
		func() error {
			_, err := teams.EnsureTeam(context.Background(), domain.ProvisioningActor{}, domain.Team{TenantID: testTenant, OrganizationID: testOrganization, ID: testTeam, Slug: "a", Name: "A", Status: domain.StatusActive}, nil)
			return err
		}(),
		func() error {
			_, err := teams.EnsureTeam(context.Background(), teamProvisioner, domain.Team{TenantID: testTenant, OrganizationID: testOrganization, ID: "TEAM", Slug: "a", Name: "A", Status: domain.StatusActive}, nil)
			return err
		}(),
		func() error {
			_, err := teams.EnsureTeamMembership(context.Background(), teamProvisioner, domain.TeamMembership{TenantID: testTenant, OrganizationID: testOrganization, TeamID: testTeam, UserID: testUser, Status: "ACTIVE"}, nil)
			return err
		}(),
		teams.DeleteTeamMembership(context.Background(), teamProvisioner, testTenant, testOrganization, testTeam, "invalid", nil),
		func() error {
			_, err := teams.ListProvisioningTeams(context.Background(), testTenant, testOrganization, domain.ReadPage{Limit: 1001})
			return err
		}(),
	} {
		if invalid == nil {
			t.Fatal("invalid team input accepted")
		}
	}
	if store.calls != calls {
		t.Fatal("invalid team input reached the store")
	}
}

// Teams carry no roles: only an organization permission authorizes the console.
func TestTeamConsoleRequiresManageTeams(t *testing.T) {
	ctx := context.Background()
	actor := domain.Actor{TenantID: testTenant, UserID: testUser, TenantRole: domain.TenantRoleOwner}
	for _, role := range []domain.OrganizationRole{domain.OrganizationRoleMember, "root"} {
		store := &teamStoreStub{}
		teams := NewTeams(store)
		access := teamAccess(role)
		for _, err := range []error{
			func() error { _, err := teams.ListTeams(ctx, actor, access); return err }(),
			func() error { _, err := teams.CreateTeam(ctx, actor, access, "platform", "Platform"); return err }(),
			func() error { _, _, err := teams.Team(ctx, actor, access, "platform"); return err }(),
			func() error { _, err := teams.TeamCandidates(ctx, actor, access, "platform"); return err }(),
			func() error { _, err := teams.RenameTeam(ctx, actor, access, "platform", "core", "Core"); return err }(),
			func() error {
				_, err := teams.SetTeamStatus(ctx, actor, access, "platform", domain.StatusSuspended)
				return err
			}(),
			teams.RemoveTeam(ctx, actor, access, "platform"),
			func() error {
				_, err := teams.SetTeamMembership(ctx, actor, access, "platform", testUser, domain.StatusActive)
				return err
			}(),
			teams.RemoveTeamMembership(ctx, actor, access, "platform", testUser),
		} {
			if !errors.Is(err, domain.ErrForbidden) {
				t.Fatalf("role %q: err=%v", role, err)
			}
		}
		if store.calls != 0 {
			t.Fatalf("role %q reached the store", role)
		}
	}
	foreign := teamAccess(domain.OrganizationRoleOwner)
	foreign.Organization.TenantID = "00000000-0000-0000-0000-000000000999"
	if _, err := NewTeams(&teamStoreStub{}).ListTeams(ctx, actor, foreign); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("foreign organization access: %v", err)
	}
}

func TestTeamConsoleResolvesBySlugAndNormalizes(t *testing.T) {
	ctx := context.Background()
	actor := domain.Actor{TenantID: testTenant, UserID: testUser, TenantRole: domain.TenantRoleMember}
	store := &teamStoreStub{}
	teams := NewTeams(store)
	access := teamAccess(domain.OrganizationRoleAdmin)
	created, err := teams.CreateTeam(ctx, actor, access, " CORE ", " Core ")
	if err != nil || created.Slug != "core" || created.Name != "Core" || created.Status != domain.StatusActive || created.OrganizationID != testOrganization {
		t.Fatalf("created = %+v, %v", created, err)
	}
	renamed, err := teams.RenameTeam(ctx, actor, access, " Platform ", "Infra", "Infrastructure")
	if err != nil || store.resolved != "platform" || renamed.ID != testTeam || renamed.Slug != "infra" || renamed.Status != domain.StatusActive {
		t.Fatalf("renamed = %+v, resolved %q, %v", renamed, store.resolved, err)
	}
	suspended, err := teams.SetTeamStatus(ctx, actor, access, "platform", domain.StatusSuspended)
	if err != nil || suspended.Status != domain.StatusSuspended || suspended.Name != "Platform" {
		t.Fatalf("suspended = %+v, %v", suspended, err)
	}
	membership, err := teams.SetTeamMembership(ctx, actor, access, "platform", testUser, domain.StatusActive)
	if err != nil || membership.TeamID != testTeam || membership.OrganizationID != testOrganization || membership.TenantID != testTenant {
		t.Fatalf("membership = %+v, %v", membership, err)
	}
	calls := store.calls
	if _, _, err := teams.Team(ctx, actor, access, "not a slug"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("invalid slug: %v", err)
	}
	if _, err := teams.SetTeamMembership(ctx, actor, access, "platform", "invalid", domain.StatusActive); err == nil {
		t.Fatal("invalid user accepted")
	}
	if store.calls != calls+1 {
		t.Fatalf("invalid console input reached a write: %d", store.calls-calls)
	}
}
