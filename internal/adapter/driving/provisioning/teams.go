package provisioning

import (
	"context"
	"io"
	"net/http"

	"github.com/kvitrvn/go-saas/internal/core/tenancy/domain"
)

type teamProvisioner interface {
	EnsureTeam(context.Context, domain.ProvisioningActor, domain.Team, *domain.WriteCondition) (domain.Team, error)
	EnsureTeamMembership(context.Context, domain.ProvisioningActor, domain.TeamMembership, *domain.WriteCondition) (domain.TeamMembership, error)
	DeleteTeam(context.Context, domain.ProvisioningActor, string, string, string, *domain.WriteCondition) error
	DeleteTeamMembership(context.Context, domain.ProvisioningActor, string, string, string, string, *domain.WriteCondition) error
	ReadTeam(context.Context, string, string, string) (domain.Team, error)
	ListProvisioningTeams(context.Context, string, string, domain.ReadPage) ([]domain.Team, error)
	ReadTeamMembership(context.Context, string, string, string, string) (domain.TeamMembership, error)
	ListProvisioningTeamMemberships(context.Context, string, string, string, domain.ReadPage) ([]domain.TeamMembership, error)
}

const (
	teamUnitPath             = "/v1/tenants/{tenantID}/organizations/{organizationID}/teams/{teamID}"
	teamCollectionPath       = "/v1/tenants/{tenantID}/organizations/{organizationID}/teams"
	teamMembershipUnitPath   = teamUnitPath + "/members/{memberID}"
	teamMembershipCollection = teamUnitPath + "/members"
)

// Teams and team memberships belong to the common contract. Physical DELETE is
// a go-saas extension: a team must have no memberships, and both deletions are
// idempotent when the resource is absent.
func (h *handler) registerTeams(mux *http.ServeMux, teams teamProvisioner) {
	registerWritableResource(h, mux, teamUnitPath, teamCollectionPath,
		func(r *http.Request, body organizationRepresentation, condition *domain.WriteCondition) (domain.Team, error) {
			return teams.EnsureTeam(r.Context(), provisioningActor(r), domain.Team{TenantID: r.PathValue("tenantID"), OrganizationID: r.PathValue("organizationID"), ID: r.PathValue("teamID"), Slug: body.Slug, Name: body.Name, Status: body.Status}, condition)
		},
		func(r *http.Request) (domain.Team, error) {
			return teams.ReadTeam(r.Context(), r.PathValue("tenantID"), r.PathValue("organizationID"), r.PathValue("teamID"))
		},
		func(r *http.Request, page domain.ReadPage) ([]domain.Team, error) {
			return teams.ListProvisioningTeams(r.Context(), r.PathValue("tenantID"), r.PathValue("organizationID"), page)
		},
		func(item domain.Team) (listItem, string) {
			return listItem{Key: map[string]string{"tenant_id": item.TenantID, "organization_id": item.OrganizationID, "team_id": item.ID}, Representation: organizationRepresentation{Slug: item.Slug, Name: item.Name, Status: item.Status}, ETag: resourceETag(item.UpdatedAt)}, item.ID
		},
	)
	registerWritableResource(h, mux, teamMembershipUnitPath, teamMembershipCollection,
		func(r *http.Request, body statusRepresentation, condition *domain.WriteCondition) (domain.TeamMembership, error) {
			return teams.EnsureTeamMembership(r.Context(), provisioningActor(r), domain.TeamMembership{TenantID: r.PathValue("tenantID"), OrganizationID: r.PathValue("organizationID"), TeamID: r.PathValue("teamID"), UserID: r.PathValue("memberID"), Status: body.Status}, condition)
		},
		func(r *http.Request) (domain.TeamMembership, error) {
			return teams.ReadTeamMembership(r.Context(), r.PathValue("tenantID"), r.PathValue("organizationID"), r.PathValue("teamID"), r.PathValue("memberID"))
		},
		func(r *http.Request, page domain.ReadPage) ([]domain.TeamMembership, error) {
			return teams.ListProvisioningTeamMemberships(r.Context(), r.PathValue("tenantID"), r.PathValue("organizationID"), r.PathValue("teamID"), page)
		},
		func(item domain.TeamMembership) (listItem, string) {
			return listItem{Key: map[string]string{"tenant_id": item.TenantID, "organization_id": item.OrganizationID, "team_id": item.TeamID, "member_id": item.UserID}, Representation: statusRepresentation{Status: item.Status}, ETag: resourceETag(item.UpdatedAt)}, item.UserID
		},
	)
	mux.HandleFunc("DELETE "+teamUnitPath, h.requireResourceOwner("team", h.deleteTeamResource(func(r *http.Request, condition *domain.WriteCondition) error {
		return teams.DeleteTeam(r.Context(), provisioningActor(r), r.PathValue("tenantID"), r.PathValue("organizationID"), r.PathValue("teamID"), condition)
	})))
	mux.HandleFunc("DELETE "+teamMembershipUnitPath, h.requireResourceOwner("team_membership", h.deleteTeamResource(func(r *http.Request, condition *domain.WriteCondition) error {
		return teams.DeleteTeamMembership(r.Context(), provisioningActor(r), r.PathValue("tenantID"), r.PathValue("organizationID"), r.PathValue("teamID"), r.PathValue("memberID"), condition)
	})))
}

func (h *handler) deleteTeamResource(remove func(*http.Request, *domain.WriteCondition) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if audit, ok := r.Context().Value(auditKey).(*auditContext); ok {
			audit.operation = r.Pattern
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, 1))
		if err != nil || len(body) != 0 || r.URL.RawQuery != "" {
			writeError(w, 400, "invalid_parameter", "DELETE requires an empty body and no query parameters.")
			return
		}
		condition, ok := readWriteCondition(w, r)
		if !ok {
			return
		}
		if !h.handleError(w, r, r.Pattern, r.PathValue("tenantID"), "", remove(r, condition)) {
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}
