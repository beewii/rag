package domain

import "time"

// PermissionManageTeams creates, renames, suspends and deletes the teams of one
// organization and manages their members. Teams carry no roles of their own.
const PermissionManageTeams Permission = "manage_teams"

// Team groups members of one organization. Teams are flat: a team has no
// parent team, and an account may belong to several teams of the organization.
type Team struct {
	UpdatedAt      time.Time
	TenantID       string
	OrganizationID string
	ID             string
	Slug           string
	Name           string
	Status         Status
}

// TeamMembership places an organization member in a team. It requires the
// member's organization membership, whatever its status, and has no role.
// Suspending the team or the organization membership leaves it unchanged.
type TeamMembership struct {
	UpdatedAt      time.Time
	TenantID       string
	OrganizationID string
	TeamID         string
	UserID         string
	Status         Status
}

// TeamMember is a team membership joined with the account it names, for the
// console's team page.
type TeamMember struct {
	TeamMembership
	Email       string
	DisplayName string
}

const (
	SubjectTeam           EventSubject = "team"
	SubjectTeamMembership EventSubject = "team_membership"

	EventTeamCreated                 EventAction = "team.created"
	EventTeamUpdated                 EventAction = "team.updated"
	EventTeamStatusChanged           EventAction = "team.status_changed"
	EventTeamDeleted                 EventAction = "team.deleted"
	EventTeamMembershipCreated       EventAction = "team_membership.created"
	EventTeamMembershipUpdated       EventAction = "team_membership.updated"
	EventTeamMembershipGranted       EventAction = "team_membership.granted"
	EventTeamMembershipStatusChanged EventAction = "team_membership.status_changed"
	EventTeamMembershipDeleted       EventAction = "team_membership.deleted"
)
