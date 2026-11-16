package httpadapter

import (
	"net/http"

	"github.com/axadrn/shadcn-templ/v2/components/icon"

	"github.com/beewii/rag/internal/adapter/driving/http/components/appshell"
	tenantdomain "github.com/beewii/rag/internal/core/tenancy/domain"
)

// sidebarCookieName is the cookie the shadcn-templ sidebar script writes when
// the sidebar is toggled: "false" means collapsed to icons.
const sidebarCookieName = "sidebar_state"

// Sections name the navigation item of the current page.
const (
	sectionNone          = ""
	sectionHome          = "home"
	sectionMembers       = "members"
	sectionTeams         = "teams"
	sectionSources       = "sources"
	sectionIndexing      = "indexing"
	sectionCollections   = "collections"
	sectionSearch        = "search"
	sectionOrganizations = "organizations"
	sectionAccounts      = "accounts"
	sectionAudit         = "audit"
)

// organizationShell gathers the chrome of a page of one organization. The
// navigation shows only the routes the viewer may open, with the permissions
// their wrappers check, and marks those the control plane owns. A failed
// read of the organization list leaves the switcher with the current
// organization rather than failing the page.
func (h *handler) organizationShell(r *http.Request, access tenantdomain.OrganizationAccess, section string, crumbs ...appshell.Crumb) appshell.Props {
	ctx := r.Context()
	organization := access.Organization
	base := "/o/" + organization.Slug
	shell := h.shell(r, organization.Name, &organization, append([]appshell.Crumb{{Label: organization.Name, Href: base + "/"}}, crumbs...))

	start := appshell.Group{Items: []appshell.Item{{Href: base + "/", Label: t(ctx, "home.title"), Icon: icon.House, Current: section == sectionHome}}}
	// Every member searches: the screen shows only what they may read.
	if h.searchConsole != nil {
		start.Items = append(start.Items, appshell.Item{Href: base + "/search", Label: t(ctx, "search.title"), Icon: icon.Search, Current: section == sectionSearch})
		shell.SearchHref = base + "/search"
	}

	knowledge := appshell.Group{Label: t(ctx, "nav.group.knowledge")}
	if h.sourceConsole != nil && access.Role.Permits(tenantdomain.PermissionManageSources) {
		knowledge.Items = append(knowledge.Items, appshell.Item{Href: base + "/sources", Label: t(ctx, "sources.title"), Icon: icon.Database, Current: section == sectionSources})
		if h.indexConsole != nil {
			knowledge.Items = append(knowledge.Items, appshell.Item{Href: base + "/indexing", Label: t(ctx, "indexing.title"), Icon: icon.ScanText, Current: section == sectionIndexing})
		}
	}
	if h.collectionConsole != nil && access.Role.Permits(tenantdomain.PermissionManageCollections) {
		knowledge.Items = append(knowledge.Items, appshell.Item{Href: base + "/collections", Label: t(ctx, "collections.title"), Icon: icon.Library, Current: section == sectionCollections})
	}

	members := appshell.Group{Label: t(ctx, "nav.group.organization")}
	if access.Role.Permits(tenantdomain.PermissionManageOrganizationMembers) {
		members.Items = append(members.Items, appshell.Item{Href: base + "/members", Label: t(ctx, "members.title"), Icon: icon.Users, Current: section == sectionMembers, Managed: !h.localResource("organization_membership")})
	}
	if h.teamConsole != nil && access.Role.Permits(tenantdomain.PermissionManageTeams) {
		members.Items = append(members.Items, appshell.Item{Href: base + "/teams", Label: t(ctx, "teams.title"), Icon: icon.UsersRound, Current: section == sectionTeams, Managed: !h.localResource("team")})
	}

	shell.Groups = []appshell.Group{start, knowledge, members, h.tenantGroup(r, section)}
	return shell
}

// tenantShell is the chrome of the tenant console, which supervises the
// tenant without opening an organization: its navigation is the tenant
// group alone.
func (h *handler) tenantShell(r *http.Request, section string, crumbs ...appshell.Crumb) appshell.Props {
	ctx := r.Context()
	tenant := tenantFromRequest(r)
	shell := h.shell(r, tenant.Name, nil, append([]appshell.Crumb{{Label: tenant.Name, Href: "/admin"}}, crumbs...))
	start := appshell.Group{Items: []appshell.Item{{Href: "/", Label: t(ctx, "home.title"), Icon: icon.House}}}
	shell.Groups = []appshell.Group{start, h.tenantGroup(r, section)}
	return shell
}

// shell fills what every page of the shell shares: the switcher with the
// applications and the organizations, the account menu, and the labels.
// current is the organization the page belongs to, if any.
func (h *handler) shell(r *http.Request, scope string, current *tenantdomain.Organization, crumbs []appshell.Crumb) appshell.Props {
	ctx := r.Context()
	tenant, identity := tenantFromRequest(r), identityFromRequest(r)
	shell := appshell.Props{
		SidebarID: "app-sidebar",
		Collapsed: sidebarCollapsed(r),
		Product:   "RAG",
		Switcher:  appshell.Switcher{Current: scope, AllHref: "/organizations"},
		Crumbs:    crumbs,
		Account:   appshell.Account{Name: identity.DisplayName, Email: identity.Email, OrganizationsHref: "/organizations", ConsoleHref: h.consoleURL},
		Theme:     themeSwitch(ctx),
		Locale:    localeSwitch(ctx),
		Labels: appshell.Labels{
			Navigation:          t(ctx, "shell.navigation"),
			Switcher:            t(ctx, "shell.switcher"),
			Applications:        t(ctx, "shell.applications"),
			NewTab:              t(ctx, "shell.new_tab"),
			SwitcherHeading:     t(ctx, "nav.organizations"),
			AllOrganizations:    t(ctx, "shell.all_organizations"),
			CurrentOrganization: t(ctx, "shell.current_organization"),
			Account:             t(ctx, "shell.account"),
			Organizations:       t(ctx, "nav.organizations"),
			TenantConsole:       t(ctx, "nav.tenant_console"),
			SignOut:             t(ctx, "action.sign_out"),
			Managed:             t(ctx, "shell.managed"),
			Search:              t(ctx, "search.title"),
			ToggleSidebar:       t(ctx, "shell.toggle_sidebar"),
			Breadcrumb:          t(ctx, "shell.breadcrumb"),
			Fallback:            t(ctx, "shell.fallback"),
			MobileTitle:         t(ctx, "shell.navigation"),
			MobileDescription:   t(ctx, "shell.mobile_description"),
		},
	}
	shell.Switcher.Apps = []appshell.App{{Kind: appshell.AppRAG, Name: "RAG", Href: "/", Current: true}}
	if h.chatURL != "" {
		shell.Switcher.Apps = append(shell.Switcher.Apps, appshell.App{Kind: appshell.AppChat, Name: "Chat", Href: h.chatURL})
	}
	if h.consoleURL != "" {
		shell.Switcher.Apps = append(shell.Switcher.Apps, appshell.App{Kind: appshell.AppConsole, Name: "Console", Href: h.consoleURL})
	}
	organizations, err := h.tenancy.ListAccessibleOrganizations(ctx, tenant.ID, identity.ID)
	if err != nil {
		h.logger.ErrorContext(ctx, "list organizations for shell", "error", err)
		organizations = nil
		if current != nil {
			organizations = []tenantdomain.Organization{*current}
		}
	}
	for _, accessible := range organizations {
		shell.Switcher.Organizations = append(shell.Switcher.Organizations, appshell.Organization{Name: accessible.Name, Href: "/o/" + accessible.Slug + "/", Current: current != nil && accessible.Slug == current.Slug})
	}
	return shell
}

// tenantGroup is the tenant console navigation, for the tenant roles that
// open it, with the destinations the control plane owns marked.
func (h *handler) tenantGroup(r *http.Request, section string) appshell.Group {
	ctx := r.Context()
	role := actorFromRequest(r).TenantRole
	group := appshell.Group{Label: t(ctx, "nav.group.tenant")}
	if role.Permits(tenantdomain.PermissionManageOrganizations) {
		group.Items = append(group.Items, appshell.Item{Href: "/admin", Label: t(ctx, "nav.organizations"), Icon: icon.Building2, Current: section == sectionOrganizations, Managed: !h.localResource("organization")})
	}
	if role.Permits(tenantdomain.PermissionManageAccounts) {
		group.Items = append(group.Items, appshell.Item{Href: "/admin/accounts", Label: t(ctx, "console.accounts"), Icon: icon.UserCog, Current: section == sectionAccounts, Managed: !h.localResource("member")})
	}
	if role.Permits(tenantdomain.PermissionViewAuditLog) {
		group.Items = append(group.Items, appshell.Item{Href: "/admin/audit", Label: t(ctx, "console.audit"), Icon: icon.ScrollText, Current: section == sectionAudit})
	}
	return group
}

func sidebarCollapsed(r *http.Request) bool {
	cookie, err := r.Cookie(sidebarCookieName)
	return err == nil && cookie.Value == "false"
}
