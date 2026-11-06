package service

import (
	"context"
	"fmt"

	"github.com/kvitrvn/go-saas/internal/core/tenancy/domain"
)

// TeamStore persists teams and team memberships. Writes take the lifecycle
// guard, record their audit facts in the same transaction and treat identical
// state as a no-op. A team membership requires the team in its organization and
// the member's organization membership; either missing parent is ErrNotFound.
// Deleting a team that still has memberships is ErrConflict.
type TeamStore interface {
	EnsureTeam(context.Context, domain.ProvisioningActor, domain.Team, *domain.WriteCondition) (domain.Team, error)
	EnsureTeamMembership(context.Context, domain.ProvisioningActor, domain.TeamMembership, *domain.WriteCondition) (domain.TeamMembership, error)
	DeleteTeam(context.Context, domain.ProvisioningActor, string, string, string, *domain.WriteCondition) error
	DeleteTeamMembership(context.Context, domain.ProvisioningActor, string, string, string, string, *domain.WriteCondition) error
	ReadTeam(context.Context, string, string, string) (domain.Team, error)
	ListProvisioningTeams(context.Context, string, string, domain.ReadPage) ([]domain.Team, error)
	ReadTeamMembership(context.Context, string, string, string, string) (domain.TeamMembership, error)
	ListProvisioningTeamMemberships(context.Context, string, string, string, domain.ReadPage) ([]domain.TeamMembership, error)

	ListOrganizationTeams(context.Context, string, string) ([]domain.Team, error)
	ResolveTeam(context.Context, string, string, string) (domain.Team, error)
	ListTeamMembers(context.Context, string, string, string) ([]domain.TeamMember, error)
	ListTeamCandidates(context.Context, string, string, string) ([]domain.OrganizationMember, error)
	CreateTeam(context.Context, domain.Actor, domain.Team) (domain.Team, error)
	SaveTeam(context.Context, domain.Actor, domain.Team) (domain.Team, error)
	RemoveTeam(context.Context, domain.Actor, string, string, string) error
	SetTeamMembership(context.Context, domain.Actor, domain.TeamMembership) (domain.TeamMembership, error)
	RemoveTeamMembership(context.Context, domain.Actor, string, string, string, string) error
}

// Teams serves both the control plane and the organization console. Console
// methods require PermissionManageTeams on an access value that already proves
// an active organization membership.
type Teams struct{ store TeamStore }

func NewTeams(store TeamStore) *Teams { return &Teams{store: store} }

func normalizeTeamKey(tenantID, organizationID, teamID string) (string, string, string, error) {
	tenantID, err := domain.NormalizeID("tenant_id", tenantID)
	if err != nil {
		return "", "", "", err
	}
	if organizationID, err = domain.NormalizeID("organization_id", organizationID); err != nil {
		return "", "", "", err
	}
	if teamID, err = domain.NormalizeID("team_id", teamID); err != nil {
		return "", "", "", err
	}
	return tenantID, organizationID, teamID, nil
}

func normalizeTeam(item domain.Team) (domain.Team, error) {
	var err error
	if item.TenantID, item.OrganizationID, item.ID, err = normalizeTeamKey(item.TenantID, item.OrganizationID, item.ID); err != nil {
		return domain.Team{}, err
	}
	if item.Slug, err = domain.NormalizeSlug(item.Slug); err != nil {
		return domain.Team{}, err
	}
	if item.Name, err = domain.NormalizeName("name", item.Name); err != nil {
		return domain.Team{}, err
	}
	if item.Status, err = domain.ParseStatus(string(item.Status)); err != nil {
		return domain.Team{}, err
	}
	return item, nil
}

func normalizeTeamMembership(item domain.TeamMembership) (domain.TeamMembership, error) {
	var err error
	if item.TenantID, item.OrganizationID, item.TeamID, err = normalizeTeamKey(item.TenantID, item.OrganizationID, item.TeamID); err != nil {
		return domain.TeamMembership{}, err
	}
	if item.UserID, err = domain.NormalizeID("member_id", item.UserID); err != nil {
		return domain.TeamMembership{}, err
	}
	if item.Status, err = domain.ParseStatus(string(item.Status)); err != nil {
		return domain.TeamMembership{}, err
	}
	return item, nil
}

func validPage(page domain.ReadPage) error {
	if page.Limit < 1 || page.Limit > 1000 {
		return &domain.ValidationError{Field: "limit", Message: "must be between 1 and 1000"}
	}
	return nil
}

func (s *Teams) EnsureTeam(ctx context.Context, actor domain.ProvisioningActor, item domain.Team, condition *domain.WriteCondition) (domain.Team, error) {
	if err := actor.Validate(); err != nil {
		return domain.Team{}, err
	}
	item, err := normalizeTeam(item)
	if err != nil {
		return domain.Team{}, err
	}
	result, err := s.store.EnsureTeam(ctx, actor, item, condition)
	if err != nil {
		return domain.Team{}, fmt.Errorf("ensure team: %w", err)
	}
	return result, nil
}

func (s *Teams) EnsureTeamMembership(ctx context.Context, actor domain.ProvisioningActor, item domain.TeamMembership, condition *domain.WriteCondition) (domain.TeamMembership, error) {
	if err := actor.Validate(); err != nil {
		return domain.TeamMembership{}, err
	}
	item, err := normalizeTeamMembership(item)
	if err != nil {
		return domain.TeamMembership{}, err
	}
	result, err := s.store.EnsureTeamMembership(ctx, actor, item, condition)
	if err != nil {
		return domain.TeamMembership{}, fmt.Errorf("ensure team membership: %w", err)
	}
	return result, nil
}

func (s *Teams) DeleteTeam(ctx context.Context, actor domain.ProvisioningActor, tenantID, organizationID, teamID string, condition *domain.WriteCondition) error {
	if err := actor.Validate(); err != nil {
		return err
	}
	tenantID, organizationID, teamID, err := normalizeTeamKey(tenantID, organizationID, teamID)
	if err != nil {
		return err
	}
	if err := s.store.DeleteTeam(ctx, actor, tenantID, organizationID, teamID, condition); err != nil {
		return fmt.Errorf("delete team: %w", err)
	}
	return nil
}

func (s *Teams) DeleteTeamMembership(ctx context.Context, actor domain.ProvisioningActor, tenantID, organizationID, teamID, memberID string, condition *domain.WriteCondition) error {
	if err := actor.Validate(); err != nil {
		return err
	}
	tenantID, organizationID, teamID, err := normalizeTeamKey(tenantID, organizationID, teamID)
	if err != nil {
		return err
	}
	if memberID, err = domain.NormalizeID("member_id", memberID); err != nil {
		return err
	}
	if err := s.store.DeleteTeamMembership(ctx, actor, tenantID, organizationID, teamID, memberID, condition); err != nil {
		return fmt.Errorf("delete team membership: %w", err)
	}
	return nil
}

func (s *Teams) ReadTeam(ctx context.Context, tenantID, organizationID, teamID string) (domain.Team, error) {
	tenantID, organizationID, teamID, err := normalizeTeamKey(tenantID, organizationID, teamID)
	if err != nil {
		return domain.Team{}, err
	}
	item, err := s.store.ReadTeam(ctx, tenantID, organizationID, teamID)
	if err != nil {
		return domain.Team{}, fmt.Errorf("read team: %w", err)
	}
	return item, nil
}

func (s *Teams) ListProvisioningTeams(ctx context.Context, tenantID, organizationID string, page domain.ReadPage) ([]domain.Team, error) {
	tenantID, err := domain.NormalizeID("tenantID", tenantID)
	if err != nil {
		return nil, err
	}
	if organizationID, err = domain.NormalizeID("organizationID", organizationID); err != nil {
		return nil, err
	}
	if err := validPage(page); err != nil {
		return nil, err
	}
	items, err := s.store.ListProvisioningTeams(ctx, tenantID, organizationID, page)
	if err != nil {
		return nil, fmt.Errorf("list provisioning teams: %w", err)
	}
	return items, nil
}

func (s *Teams) ReadTeamMembership(ctx context.Context, tenantID, organizationID, teamID, memberID string) (domain.TeamMembership, error) {
	tenantID, organizationID, teamID, err := normalizeTeamKey(tenantID, organizationID, teamID)
	if err != nil {
		return domain.TeamMembership{}, err
	}
	if memberID, err = domain.NormalizeID("member_id", memberID); err != nil {
		return domain.TeamMembership{}, err
	}
	item, err := s.store.ReadTeamMembership(ctx, tenantID, organizationID, teamID, memberID)
	if err != nil {
		return domain.TeamMembership{}, fmt.Errorf("read team membership: %w", err)
	}
	return item, nil
}

func (s *Teams) ListProvisioningTeamMemberships(ctx context.Context, tenantID, organizationID, teamID string, page domain.ReadPage) ([]domain.TeamMembership, error) {
	tenantID, organizationID, teamID, err := normalizeTeamKey(tenantID, organizationID, teamID)
	if err != nil {
		return nil, err
	}
	if err := validPage(page); err != nil {
		return nil, err
	}
	items, err := s.store.ListProvisioningTeamMemberships(ctx, tenantID, organizationID, teamID, page)
	if err != nil {
		return nil, fmt.Errorf("list provisioning team memberships: %w", err)
	}
	return items, nil
}

func (s *Teams) ListTeams(ctx context.Context, actor domain.Actor, access domain.OrganizationAccess) ([]domain.Team, error) {
	actor, err := authorizeOrganization(actor, access, domain.PermissionManageTeams)
	if err != nil {
		return nil, err
	}
	items, err := s.store.ListOrganizationTeams(ctx, actor.TenantID, access.Organization.ID)
	if err != nil {
		return nil, fmt.Errorf("list organization teams: %w", err)
	}
	return items, nil
}

func (s *Teams) CreateTeam(ctx context.Context, actor domain.Actor, access domain.OrganizationAccess, slug, name string) (domain.Team, error) {
	actor, err := authorizeOrganization(actor, access, domain.PermissionManageTeams)
	if err != nil {
		return domain.Team{}, err
	}
	item := domain.Team{TenantID: actor.TenantID, OrganizationID: access.Organization.ID, Status: domain.StatusActive}
	if item.Slug, err = domain.NormalizeSlug(slug); err != nil {
		return domain.Team{}, err
	}
	if item.Name, err = domain.NormalizeName("name", name); err != nil {
		return domain.Team{}, err
	}
	result, err := s.store.CreateTeam(ctx, actor, item)
	if err != nil {
		return domain.Team{}, fmt.Errorf("create team: %w", err)
	}
	return result, nil
}

// Team returns one team of the organization with its members, for the team
// page. An unusable slug reports ErrNotFound like an unknown team.
func (s *Teams) Team(ctx context.Context, actor domain.Actor, access domain.OrganizationAccess, slug string) (domain.Team, []domain.TeamMember, error) {
	actor, team, err := s.resolve(ctx, actor, access, slug)
	if err != nil {
		return domain.Team{}, nil, err
	}
	members, err := s.store.ListTeamMembers(ctx, actor.TenantID, team.OrganizationID, team.ID)
	if err != nil {
		return domain.Team{}, nil, fmt.Errorf("list team members: %w", err)
	}
	return team, members, nil
}

// TeamCandidates lists the organization members a team can still receive:
// every non-deleted organization membership, whatever its status, that is not
// already in the team.
func (s *Teams) TeamCandidates(ctx context.Context, actor domain.Actor, access domain.OrganizationAccess, slug string) ([]domain.OrganizationMember, error) {
	actor, team, err := s.resolve(ctx, actor, access, slug)
	if err != nil {
		return nil, err
	}
	candidates, err := s.store.ListTeamCandidates(ctx, actor.TenantID, team.OrganizationID, team.ID)
	if err != nil {
		return nil, fmt.Errorf("list team candidates: %w", err)
	}
	return candidates, nil
}

func (s *Teams) RenameTeam(ctx context.Context, actor domain.Actor, access domain.OrganizationAccess, teamSlug, slug, name string) (domain.Team, error) {
	actor, team, err := s.resolve(ctx, actor, access, teamSlug)
	if err != nil {
		return domain.Team{}, err
	}
	if team.Slug, err = domain.NormalizeSlug(slug); err != nil {
		return domain.Team{}, err
	}
	if team.Name, err = domain.NormalizeName("name", name); err != nil {
		return domain.Team{}, err
	}
	return s.save(ctx, actor, team)
}

func (s *Teams) SetTeamStatus(ctx context.Context, actor domain.Actor, access domain.OrganizationAccess, teamSlug string, status domain.Status) (domain.Team, error) {
	actor, team, err := s.resolve(ctx, actor, access, teamSlug)
	if err != nil {
		return domain.Team{}, err
	}
	if team.Status, err = domain.ParseStatus(string(status)); err != nil {
		return domain.Team{}, err
	}
	return s.save(ctx, actor, team)
}

func (s *Teams) RemoveTeam(ctx context.Context, actor domain.Actor, access domain.OrganizationAccess, teamSlug string) error {
	actor, team, err := s.resolve(ctx, actor, access, teamSlug)
	if err != nil {
		return err
	}
	if err := s.store.RemoveTeam(ctx, actor, actor.TenantID, team.OrganizationID, team.ID); err != nil {
		return fmt.Errorf("remove team: %w", err)
	}
	return nil
}

func (s *Teams) SetTeamMembership(ctx context.Context, actor domain.Actor, access domain.OrganizationAccess, teamSlug, userID string, status domain.Status) (domain.TeamMembership, error) {
	actor, team, err := s.resolve(ctx, actor, access, teamSlug)
	if err != nil {
		return domain.TeamMembership{}, err
	}
	item := domain.TeamMembership{TenantID: actor.TenantID, OrganizationID: team.OrganizationID, TeamID: team.ID}
	if item.UserID, err = domain.NormalizeID("user_id", userID); err != nil {
		return domain.TeamMembership{}, err
	}
	if item.Status, err = domain.ParseStatus(string(status)); err != nil {
		return domain.TeamMembership{}, err
	}
	result, err := s.store.SetTeamMembership(ctx, actor, item)
	if err != nil {
		return domain.TeamMembership{}, fmt.Errorf("set team membership: %w", err)
	}
	return result, nil
}

func (s *Teams) RemoveTeamMembership(ctx context.Context, actor domain.Actor, access domain.OrganizationAccess, teamSlug, userID string) error {
	actor, team, err := s.resolve(ctx, actor, access, teamSlug)
	if err != nil {
		return err
	}
	if userID, err = domain.NormalizeID("user_id", userID); err != nil {
		return err
	}
	if err := s.store.RemoveTeamMembership(ctx, actor, actor.TenantID, team.OrganizationID, team.ID, userID); err != nil {
		return fmt.Errorf("remove team membership: %w", err)
	}
	return nil
}

func (s *Teams) resolve(ctx context.Context, actor domain.Actor, access domain.OrganizationAccess, slug string) (domain.Actor, domain.Team, error) {
	actor, err := authorizeOrganization(actor, access, domain.PermissionManageTeams)
	if err != nil {
		return domain.Actor{}, domain.Team{}, err
	}
	value, err := domain.NormalizeSlug(slug)
	if err != nil {
		return domain.Actor{}, domain.Team{}, domain.ErrNotFound
	}
	team, err := s.store.ResolveTeam(ctx, actor.TenantID, access.Organization.ID, value)
	if err != nil {
		return domain.Actor{}, domain.Team{}, fmt.Errorf("resolve team: %w", err)
	}
	return actor, team, nil
}

func (s *Teams) save(ctx context.Context, actor domain.Actor, team domain.Team) (domain.Team, error) {
	result, err := s.store.SaveTeam(ctx, actor, team)
	if err != nil {
		return domain.Team{}, fmt.Errorf("save team: %w", err)
	}
	return result, nil
}
