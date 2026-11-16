package httpadapter

import (
	"context"
	"net/http"

	"github.com/beewii/rag/internal/adapter/driving/http/components/appshell"
	tenantdomain "github.com/beewii/rag/internal/core/tenancy/domain"
)

type teamManager interface {
	ListTeams(context.Context, tenantdomain.Actor, tenantdomain.OrganizationAccess) ([]tenantdomain.Team, error)
	CreateTeam(context.Context, tenantdomain.Actor, tenantdomain.OrganizationAccess, string, string) (tenantdomain.Team, error)
	Team(context.Context, tenantdomain.Actor, tenantdomain.OrganizationAccess, string) (tenantdomain.Team, []tenantdomain.TeamMember, error)
	TeamCandidates(context.Context, tenantdomain.Actor, tenantdomain.OrganizationAccess, string) ([]tenantdomain.OrganizationMember, error)
	RenameTeam(context.Context, tenantdomain.Actor, tenantdomain.OrganizationAccess, string, string, string) (tenantdomain.Team, error)
	SetTeamStatus(context.Context, tenantdomain.Actor, tenantdomain.OrganizationAccess, string, tenantdomain.Status) (tenantdomain.Team, error)
	RemoveTeam(context.Context, tenantdomain.Actor, tenantdomain.OrganizationAccess, string) error
	SetTeamMembership(context.Context, tenantdomain.Actor, tenantdomain.OrganizationAccess, string, string, tenantdomain.Status) (tenantdomain.TeamMembership, error)
	RemoveTeamMembership(context.Context, tenantdomain.Actor, tenantdomain.OrganizationAccess, string, string) error
}

func (h *handler) registerTeamRoutes(mux *http.ServeMux) {
	manage := func(next http.HandlerFunc) http.HandlerFunc {
		return h.requireOrganizationPermission(tenantdomain.PermissionManageTeams, next)
	}
	mux.HandleFunc("GET /o/{organizationSlug}/teams", manage(h.teams))
	mux.HandleFunc("POST /o/{organizationSlug}/teams", h.requireConsoleWrites("team", manage(h.createTeam)))
	mux.HandleFunc("GET /o/{organizationSlug}/teams/{teamSlug}", manage(h.team))
	mux.HandleFunc("POST /o/{organizationSlug}/teams/{teamSlug}", h.requireConsoleWrites("team", manage(h.renameTeam)))
	mux.HandleFunc("POST /o/{organizationSlug}/teams/{teamSlug}/status", h.requireConsoleWrites("team", manage(h.setTeamStatus)))
	mux.HandleFunc("POST /o/{organizationSlug}/teams/{teamSlug}/delete", h.requireConsoleWrites("team", manage(h.removeTeam)))
	mux.HandleFunc("POST /o/{organizationSlug}/teams/{teamSlug}/members", h.requireConsoleWrites("team_membership", manage(h.setTeamMembership)))
	mux.HandleFunc("POST /o/{organizationSlug}/teams/{teamSlug}/members/{userID}/delete", h.requireConsoleWrites("team_membership", manage(h.removeTeamMembership)))
}

func (h *handler) teams(w http.ResponseWriter, r *http.Request) {
	access := organizationAccessFromRequest(r)
	teams, err := h.teamConsole.ListTeams(r.Context(), actorFromRequest(r), access)
	if err != nil {
		h.tenancyFailure(w, r, "list teams", err)
		return
	}
	state := teamsState{Organization: access.Organization, Teams: teams, Writable: h.localResource("team"), ConsoleURL: h.consoleURL}
	state.Shell = h.organizationShell(r, access, sectionTeams, appshell.Crumb{Label: t(r.Context(), "teams.title")})
	h.renderPageOrFragment(w, r, http.StatusOK, teamsPage(state), teamsMain(state))
}

func (h *handler) team(w http.ResponseWriter, r *http.Request) {
	access := organizationAccessFromRequest(r)
	team, members, err := h.teamConsole.Team(r.Context(), actorFromRequest(r), access, r.PathValue("teamSlug"))
	if err != nil {
		h.tenancyFailure(w, r, "read team", err)
		return
	}
	state := teamState{Organization: access.Organization, Team: team, Members: members, TeamWritable: h.localResource("team"), MembersWritable: h.localResource("team_membership"), ConsoleURL: h.consoleURL}
	state.Shell = h.organizationShell(r, access, sectionTeams, appshell.Crumb{Label: t(r.Context(), "teams.title"), Href: "/o/" + access.Organization.Slug + "/teams"}, appshell.Crumb{Label: team.Name})
	if state.MembersWritable {
		if state.Candidates, err = h.teamConsole.TeamCandidates(r.Context(), actorFromRequest(r), access, team.Slug); err != nil {
			h.tenancyFailure(w, r, "list team candidates", err)
			return
		}
	}
	h.renderPageOrFragment(w, r, http.StatusOK, teamPage(state), teamMain(state))
}

// parseTeamForm reports a malformed body with the console's invalid request page.
func (h *handler) parseTeamForm(w http.ResponseWriter, r *http.Request) bool {
	if err := r.ParseForm(); err != nil {
		h.tenancyFailure(w, r, "parse team form", &tenantdomain.ValidationError{Field: "form", Message: "must be a valid form submission"})
		return false
	}
	return true
}

func (h *handler) createTeam(w http.ResponseWriter, r *http.Request) {
	if !h.parseTeamForm(w, r) {
		return
	}
	access := organizationAccessFromRequest(r)
	team, err := h.teamConsole.CreateTeam(r.Context(), actorFromRequest(r), access, r.PostFormValue("slug"), r.PostFormValue("name"))
	if err != nil {
		h.tenancyFailure(w, r, "create team", err)
		return
	}
	http.Redirect(w, r, teamPath(access.Organization, team.Slug), http.StatusSeeOther)
}

func (h *handler) renameTeam(w http.ResponseWriter, r *http.Request) {
	if !h.parseTeamForm(w, r) {
		return
	}
	access := organizationAccessFromRequest(r)
	team, err := h.teamConsole.RenameTeam(r.Context(), actorFromRequest(r), access, r.PathValue("teamSlug"), r.PostFormValue("slug"), r.PostFormValue("name"))
	if err != nil {
		h.tenancyFailure(w, r, "rename team", err)
		return
	}
	http.Redirect(w, r, teamPath(access.Organization, team.Slug), http.StatusSeeOther)
}

func (h *handler) setTeamStatus(w http.ResponseWriter, r *http.Request) {
	if !h.parseTeamForm(w, r) {
		return
	}
	access := organizationAccessFromRequest(r)
	team, err := h.teamConsole.SetTeamStatus(r.Context(), actorFromRequest(r), access, r.PathValue("teamSlug"), tenantdomain.Status(r.PostFormValue("status")))
	if err != nil {
		h.tenancyFailure(w, r, "set team status", err)
		return
	}
	http.Redirect(w, r, teamPath(access.Organization, team.Slug), http.StatusSeeOther)
}

func (h *handler) removeTeam(w http.ResponseWriter, r *http.Request) {
	access := organizationAccessFromRequest(r)
	if err := h.teamConsole.RemoveTeam(r.Context(), actorFromRequest(r), access, r.PathValue("teamSlug")); err != nil {
		h.tenancyFailure(w, r, "remove team", err)
		return
	}
	http.Redirect(w, r, "/o/"+access.Organization.Slug+"/teams", http.StatusSeeOther)
}

func (h *handler) setTeamMembership(w http.ResponseWriter, r *http.Request) {
	if !h.parseTeamForm(w, r) {
		return
	}
	access := organizationAccessFromRequest(r)
	slug := r.PathValue("teamSlug")
	if _, err := h.teamConsole.SetTeamMembership(r.Context(), actorFromRequest(r), access, slug, r.PostFormValue("user_id"), tenantdomain.Status(r.PostFormValue("status"))); err != nil {
		h.tenancyFailure(w, r, "set team membership", err)
		return
	}
	http.Redirect(w, r, teamPath(access.Organization, slug), http.StatusSeeOther)
}

func (h *handler) removeTeamMembership(w http.ResponseWriter, r *http.Request) {
	access := organizationAccessFromRequest(r)
	slug := r.PathValue("teamSlug")
	if err := h.teamConsole.RemoveTeamMembership(r.Context(), actorFromRequest(r), access, slug, r.PathValue("userID")); err != nil {
		h.tenancyFailure(w, r, "remove team membership", err)
		return
	}
	http.Redirect(w, r, teamPath(access.Organization, slug), http.StatusSeeOther)
}

func teamPath(organization tenantdomain.Organization, teamSlug string) string {
	return "/o/" + organization.Slug + "/teams/" + teamSlug
}
