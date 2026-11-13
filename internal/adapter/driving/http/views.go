package httpadapter

import (
	"context"
	"time"

	"github.com/a-h/templ"

	"github.com/beewii/rag/internal/adapter/driving/http/components/appshell"
	authdomain "github.com/beewii/rag/internal/core/auth/domain"
	sourcedomain "github.com/beewii/rag/internal/core/sources/domain"
	tenantdomain "github.com/beewii/rag/internal/core/tenancy/domain"
)

type tenantsState struct {
	Tenants       []authdomain.TenantAccess
	PlatformAdmin bool
}

// View state is passed as one value per page so a template never has to decide
// what the viewer may do. The handler answers that once, from the permissions.

type organizationsState struct {
	Organizations []tenantdomain.Organization
	// Administrative shows the tenant console entry. It follows the tenant
	// role, which is why a tenant owner sees the link on pages that are
	// otherwise organization-scoped.
	Administrative bool
}

type organizationState struct {
	Shell          appshell.Props
	Access         tenantdomain.OrganizationAccess
	CanManage      bool
	CanManageTeams bool
}

type teamsState struct {
	Shell        appshell.Props
	Organization tenantdomain.Organization
	Teams        []tenantdomain.Team
	Writable     bool
}

// teamState splits writability because teams and their memberships can have
// different owners.
type teamState struct {
	Shell           appshell.Props
	Organization    tenantdomain.Organization
	Team            tenantdomain.Team
	Members         []tenantdomain.TeamMember
	Candidates      []tenantdomain.OrganizationMember
	TeamWritable    bool
	MembersWritable bool
}

func (s teamState) Path() string { return teamPath(s.Organization, s.Team.Slug) }

type sourcesState struct {
	Shell        appshell.Props
	Organization tenantdomain.Organization
	Sources      []sourcedomain.Source
}

// newSourceState is the Add source page. An empty Provider shows the choice
// of the providers the deployment serves.
type newSourceState struct {
	Shell                appshell.Props
	Organization         tenantdomain.Organization
	Providers            []sourcedomain.Provider
	Provider             sourcedomain.Provider
	CredentialsAvailable bool
	Form                 sourceForm
	// Error is the message key of a refused submission, FieldErrors the keys
	// of the fields the adapter checks itself.
	Error       string
	FieldErrors map[string]string
}

// sourceState is the page of one source, and its removal confirmation.
// ErrorSection names the form a refused action came from.
type sourceState struct {
	Shell                appshell.Props
	Organization         tenantdomain.Organization
	Source               sourcedomain.Source
	CredentialsAvailable bool
	// Synchronization shows the catalog, the runs and the manual
	// synchronization of the source.
	Synchronization bool
	Form            sourceForm
	// FormVersion is the version a kept edit form was based on; zero means
	// the version of Source.
	FormVersion  time.Time
	Error        string
	ErrorSection string
	FieldErrors  map[string]string
}

func (s sourceState) Path() string { return sourcePath(s.Organization, s.Source.ID) }

// Version is the optimistic version a form of the page is based on, with the
// full precision of the stored timestamp.
func (s sourceState) Version() string { return s.Source.UpdatedAt.UTC().Format(time.RFC3339Nano) }

// EditVersion is the version of the edit form: the one its kept values were
// based on, so a stale form stays a conflict.
func (s sourceState) EditVersion() string {
	if s.FormVersion.IsZero() {
		return s.Version()
	}
	return s.FormVersion.UTC().Format(time.RFC3339Nano)
}

func (s sourceState) ErrorFor(section string) string {
	if s.ErrorSection == section {
		return s.Error
	}
	return ""
}

// candidateLabel names an organization member in the add-member list. A
// suspended organization membership can still join a team, so it is marked.
func candidateLabel(ctx context.Context, member tenantdomain.OrganizationMember) string {
	label := member.Email
	if member.DisplayName != "" {
		label = member.DisplayName + " (" + member.Email + ")"
	}
	if member.Status != tenantdomain.StatusActive {
		label += " - " + t(ctx, "status."+string(member.Status))
	}
	return label
}

type adminOrganizationsState struct {
	Organizations []tenantdomain.Organization
	Writable      bool
}

type adminAccountsState struct {
	Accounts []tenantdomain.Account
	Writable bool
}

type membersState struct {
	// Shell is unset on the tenant console, which supervises an organization
	// without opening it.
	Shell        appshell.Props
	Organization tenantdomain.Organization
	Members      []tenantdomain.OrganizationMember
	Writable     bool
	// Administrative selects the tenant console form action instead of the
	// organization one, because the two routes carry different authorization.
	Administrative bool
	ManageOwners   bool
}

func (s membersState) FormAction() string {
	if s.Administrative {
		return "/admin/organizations/" + s.Organization.Slug + "/members"
	}
	return "/o/" + s.Organization.Slug + "/members"
}

func forbiddenAdminPage() templ.Component {
	return noticePage("notice.forbidden.title", "notice.forbidden.title", "notice.forbidden.message")
}
func forbiddenAdminMain() templ.Component {
	return noticeMain("notice.forbidden.title", "notice.forbidden.title", "notice.forbidden.message")
}

func controlPlanePage() templ.Component {
	return noticePage("notice.control_plane.title", "notice.control_plane.heading", "notice.control_plane.message")
}
func controlPlaneMain() templ.Component {
	return noticeMain("notice.control_plane.title", "notice.control_plane.heading", "notice.control_plane.message")
}

func lastOwnerPage() templ.Component {
	return noticePage("notice.last_owner.title", "notice.last_owner.title", "notice.last_owner.message")
}
func lastOwnerMain() templ.Component {
	return noticeMain("notice.last_owner.title", "notice.last_owner.title", "notice.last_owner.message")
}

func conflictPage() templ.Component {
	return noticePage("notice.conflict.title", "notice.conflict.title", "notice.conflict.message")
}
func conflictMain() templ.Component {
	return noticeMain("notice.conflict.title", "notice.conflict.title", "notice.conflict.message")
}

func invalidRequestPage() templ.Component {
	return noticePage("notice.invalid_request.title", "notice.invalid_request.title", "notice.invalid_request.message")
}
func invalidRequestMain() templ.Component {
	return noticeMain("notice.invalid_request.title", "notice.invalid_request.title", "notice.invalid_request.message")
}

func invalidTenantPage() templ.Component {
	return noticePage("notice.invalid_tenant.title", "notice.invalid_tenant.title", "notice.invalid_tenant.message")
}
func invalidTenantMain() templ.Component {
	return noticeMain("notice.invalid_tenant.title", "notice.invalid_tenant.title", "notice.invalid_tenant.message")
}
