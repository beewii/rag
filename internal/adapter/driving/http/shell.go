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
	sectionNone        = ""
	sectionMembers     = "members"
	sectionTeams       = "teams"
	sectionSources     = "sources"
	sectionIndexing    = "indexing"
	sectionCollections = "collections"
	sectionSearch      = "search"
)

// organizationShell gathers the chrome of a page of one organization. The
// navigation shows only the routes the viewer may open, with the permissions
// their wrappers check. A failed read of the organization list leaves the
// switcher with the current organization rather than failing the page.
func (h *handler) organizationShell(r *http.Request, access tenantdomain.OrganizationAccess, section string, crumbs ...appshell.Crumb) appshell.Props {
	ctx := r.Context()
	tenant, identity := tenantFromRequest(r), identityFromRequest(r)
	organization := access.Organization
	base := "/o/" + organization.Slug
	shell := appshell.Props{
		SidebarID: "app-sidebar",
		Collapsed: sidebarCollapsed(r),
		Product:   "RAG",
		Switcher:  appshell.Switcher{Current: organization.Name, AllHref: "/organizations"},
		Crumbs:    append([]appshell.Crumb{{Label: organization.Name, Href: base + "/"}}, crumbs...),
		Account:   appshell.Account{Name: identity.DisplayName, Email: identity.Email},
		Locale:    localeSwitch(ctx),
		Labels: appshell.Labels{
			Navigation:          t(ctx, "shell.navigation"),
			Switcher:            t(ctx, "shell.switcher"),
			SwitcherHeading:     t(ctx, "nav.organizations"),
			AllOrganizations:    t(ctx, "shell.all_organizations"),
			CurrentOrganization: t(ctx, "shell.current_organization"),
			Account:             t(ctx, "shell.account"),
			SignOut:             t(ctx, "action.sign_out"),
			ToggleSidebar:       t(ctx, "shell.toggle_sidebar"),
			Breadcrumb:          t(ctx, "shell.breadcrumb"),
			Fallback:            t(ctx, "shell.fallback"),
			MobileTitle:         t(ctx, "shell.navigation"),
			MobileDescription:   t(ctx, "shell.mobile_description"),
		},
	}
	organizations, err := h.tenancy.ListAccessibleOrganizations(ctx, tenant.ID, identity.ID)
	if err != nil {
		h.logger.ErrorContext(ctx, "list organizations for shell", "error", err)
		organizations = []tenantdomain.Organization{organization}
	}
	for _, accessible := range organizations {
		shell.Switcher.Organizations = append(shell.Switcher.Organizations, appshell.Organization{Name: accessible.Name, Href: "/o/" + accessible.Slug + "/", Current: accessible.Slug == organization.Slug})
	}

	knowledge := appshell.Group{Label: t(ctx, "nav.group.knowledge")}
	// Every member searches: the screen shows only what they may read.
	if h.searchConsole != nil {
		knowledge.Items = append(knowledge.Items, appshell.Item{Href: base + "/search", Label: t(ctx, "search.title"), Icon: icon.Search, Current: section == sectionSearch})
	}
	if h.sourceConsole != nil && access.Role.Permits(tenantdomain.PermissionManageSources) {
		knowledge.Items = append(knowledge.Items, appshell.Item{Href: base + "/sources", Label: t(ctx, "sources.title"), Icon: icon.Database, Current: section == sectionSources})
		if h.indexConsole != nil {
			knowledge.Items = append(knowledge.Items, appshell.Item{Href: base + "/indexing", Label: t(ctx, "indexing.title"), Icon: icon.ScanText, Current: section == sectionIndexing})
		}
	}
	if h.collectionConsole != nil && access.Role.Permits(tenantdomain.PermissionManageCollections) {
		knowledge.Items = append(knowledge.Items, appshell.Item{Href: base + "/collections", Label: t(ctx, "collections.title"), Icon: icon.Library, Current: section == sectionCollections})
	}

	var members appshell.Group
	members.Label = t(ctx, "nav.group.organization")
	if access.Role.Permits(tenantdomain.PermissionManageOrganizationMembers) {
		members.Items = append(members.Items, appshell.Item{Href: base + "/members", Label: t(ctx, "members.title"), Icon: icon.Users, Current: section == sectionMembers})
	}
	if h.teamConsole != nil && access.Role.Permits(tenantdomain.PermissionManageTeams) {
		members.Items = append(members.Items, appshell.Item{Href: base + "/teams", Label: t(ctx, "teams.title"), Icon: icon.Layers, Current: section == sectionTeams})
	}

	role := actorFromRequest(r).TenantRole
	console := appshell.Group{Label: t(ctx, "nav.group.tenant")}
	if role.Permits(tenantdomain.PermissionManageOrganizations) {
		console.Items = append(console.Items, appshell.Item{Href: "/admin", Label: t(ctx, "nav.organizations"), Icon: icon.Building2})
	}
	if role.Permits(tenantdomain.PermissionManageAccounts) {
		console.Items = append(console.Items, appshell.Item{Href: "/admin/accounts", Label: t(ctx, "console.accounts"), Icon: icon.UserCog})
	}
	if role.Permits(tenantdomain.PermissionViewAuditLog) {
		console.Items = append(console.Items, appshell.Item{Href: "/admin/audit", Label: t(ctx, "console.audit"), Icon: icon.ScrollText})
	}
	shell.Groups = []appshell.Group{knowledge, members, console}
	return shell
}

func sidebarCollapsed(r *http.Request) bool {
	cookie, err := r.Cookie(sidebarCookieName)
	return err == nil && cookie.Value == "false"
}
