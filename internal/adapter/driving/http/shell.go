package httpadapter

import (
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/axadrn/shadcn-templ/v2/components/icon"

	"github.com/beewii/rag/internal/adapter/driving/http/components/appshell"
	tenantdomain "github.com/beewii/rag/internal/core/tenancy/domain"
	"github.com/beewii/rag/pkg/pluginsdk"
)

// sidebarCookieName is the cookie the shadcn-templ sidebar script writes when
// the sidebar is toggled: "false" means collapsed to icons.
const sidebarCookieName = "sidebar_state"

// The organization cookie names the organization the viewer last opened.
const (
	developmentOrganizationCookieName = "organization"
	productionOrganizationCookieName  = "__Host-organization"
	organizationCookieTTL             = 365 * 24 * time.Hour
)

func organizationCookieName(development bool) string {
	if development {
		return developmentOrganizationCookieName
	}
	return productionOrganizationCookieName
}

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
	sectionPlugins       = "plugins"
)

// organizationShell gathers the chrome of a page of one organization.
func (h *handler) organizationShell(r *http.Request, access tenantdomain.OrganizationAccess, section string, crumbs ...appshell.Crumb) appshell.Props {
	organization := access.Organization
	organizations := h.accessibleOrganizations(r, &organization)
	shell := h.shell(r, organization.Name, &organization, organizations, append([]appshell.Crumb{{Label: organization.Name, Href: "/o/" + organization.Slug + "/"}}, crumbs...))
	shell.Groups, shell.SearchHref = h.organizationNavigation(r, access, section)
	return shell
}

// tenantShell is the chrome of the tenant console. Supervising the tenant
// opens no organization, yet the navigation stays the one of the
// organization the viewer works in, so moving to the console changes no
// link: the last organization opened, else the first one accessible. A
// tenant owner without any membership gets the tenant group alone.
func (h *handler) tenantShell(r *http.Request, section string, crumbs ...appshell.Crumb) appshell.Props {
	ctx := r.Context()
	tenant := tenantFromRequest(r)
	crumbs = append([]appshell.Crumb{{Label: tenant.Name, Href: "/admin"}}, crumbs...)
	organizations := h.accessibleOrganizations(r, nil)
	if access, ok := h.workingOrganization(r, organizations); ok {
		organization := access.Organization
		if organizations == nil {
			organizations = []tenantdomain.Organization{organization}
		}
		shell := h.shell(r, organization.Name, &organization, organizations, crumbs)
		shell.Groups, shell.SearchHref = h.organizationNavigation(r, access, section)
		return shell
	}
	shell := h.shell(r, tenant.Name, nil, organizations, crumbs)
	start := appshell.Group{Items: []appshell.Item{{Href: h.landingPath(r), Label: t(ctx, "home.title"), Icon: icon.House}}}
	shell.Groups = []appshell.Group{start, h.tenantGroup(r, section)}
	return shell
}

// organizationNavigation lists the routes of one organization the viewer may
// open, with the permissions their wrappers check, marks those the control
// plane owns, and ends with the tenant group. It returns the search page too,
// for the top bar, empty without one.
func (h *handler) organizationNavigation(r *http.Request, access tenantdomain.OrganizationAccess, section string) ([]appshell.Group, string) {
	ctx := r.Context()
	base := "/o/" + access.Organization.Slug
	var searchHref string
	start := appshell.Group{Items: []appshell.Item{{Href: base + "/", Label: t(ctx, "home.title"), Icon: icon.House, Current: section == sectionHome}}}
	// Every member searches: the screen shows only what they may read.
	if h.searchConsole != nil {
		start.Items = append(start.Items, appshell.Item{Href: base + "/search", Label: t(ctx, "search.title"), Icon: icon.Search, Current: section == sectionSearch})
		searchHref = base + "/search"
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
	// Member pages of tenant plugins, for the roles of the viewer there.
	plugins := appshell.Group{Label: t(ctx, "nav.group.plugins"), Items: h.pluginNavigation(r, pluginsdk.ScopeTenant, pluginsdk.RouteAccessMember, organizationPluginRoles(r, access), organizationPluginBase(access.Organization.Slug))}
	return []appshell.Group{start, knowledge, members, plugins, h.tenantGroup(r, section)}, searchHref
}

// workingOrganization is the organization the viewer works in: the one the
// organization cookie names when it is still accessible, else the first
// accessible one, from organizations as accessibleOrganizations listed them.
// Each is resolved through the membership-scoped lookup, so the cookie opens
// nothing by itself.
func (h *handler) workingOrganization(r *http.Request, organizations []tenantdomain.Organization) (tenantdomain.OrganizationAccess, bool) {
	ctx := r.Context()
	tenant, identity := tenantFromRequest(r), identityFromRequest(r)
	resolve := func(slug string) (tenantdomain.OrganizationAccess, bool) {
		access, err := h.tenancy.ResolveAccessibleOrganization(ctx, tenant.ID, identity.ID, slug)
		if err != nil {
			if !errors.Is(err, tenantdomain.ErrNotFound) {
				h.logger.ErrorContext(ctx, "resolve working organization", "error", err)
			}
			return tenantdomain.OrganizationAccess{}, false
		}
		return access, true
	}
	if cookie, err := r.Cookie(h.organizationCookieName); err == nil && cookie.Value != "" {
		if access, ok := resolve(cookie.Value); ok {
			return access, true
		}
	}
	if len(organizations) == 0 {
		return tenantdomain.OrganizationAccess{}, false
	}
	return resolve(organizations[0].Slug)
}

// rememberOrganization keeps the organization a page belongs to, so the
// tenant console keeps its navigation. The cookie holds a slug, which names
// no secret, and is written only when it changes.
func (h *handler) rememberOrganization(w http.ResponseWriter, r *http.Request, slug string) {
	if cookie, err := r.Cookie(h.organizationCookieName); err == nil && cookie.Value == slug {
		return
	}
	h.setCookie(w, h.organizationCookieName, slug, organizationCookieTTL)
}

// shell fills what every page of the shell shares: the switcher with the
// applications and the organizations, the account menu, and the labels.
// current is the organization the page belongs to, if any; organizations
// are the ones the switcher lists.
func (h *handler) shell(r *http.Request, scope string, current *tenantdomain.Organization, organizations []tenantdomain.Organization, crumbs []appshell.Crumb) appshell.Props {
	ctx := r.Context()
	identity := identityFromRequest(r)
	shell := appshell.Props{
		SidebarID:      "app-sidebar",
		Collapsed:      sidebarCollapsed(r),
		Product:        "RAG",
		Switcher:       appshell.Switcher{Current: scope, AllHref: "/organizations"},
		Crumbs:         crumbs,
		Account:        appshell.Account{Name: identity.DisplayName, Email: identity.Email, OrganizationsHref: "/organizations", ConsoleHref: h.consoleURL},
		SourceCodeHref: h.sourceCodeURL,
		Theme:          themeSwitch(ctx),
		Locale:         localeSwitch(ctx),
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
			SourceCode:          t(ctx, "layout.source_code"),
			ToggleSidebar:       t(ctx, "shell.toggle_sidebar"),
			Breadcrumb:          t(ctx, "shell.breadcrumb"),
			Fallback:            t(ctx, "shell.fallback"),
			MobileTitle:         t(ctx, "shell.navigation"),
			MobileDescription:   t(ctx, "shell.mobile_description"),
		},
	}
	shell.Switcher.Apps = []appshell.App{{Kind: appshell.AppRAG, Name: "RAG", Href: h.landingPath(r), Current: true}}
	if h.chatURL != "" {
		shell.Switcher.Apps = append(shell.Switcher.Apps, appshell.App{Kind: appshell.AppChat, Name: "Chat", Href: h.chatURL})
	}
	if h.consoleURL != "" {
		shell.Switcher.Apps = append(shell.Switcher.Apps, appshell.App{Kind: appshell.AppConsole, Name: "Console", Href: h.consoleURL})
	}
	for _, accessible := range organizations {
		shell.Switcher.Organizations = append(shell.Switcher.Organizations, appshell.Organization{Name: accessible.Name, Href: "/o/" + accessible.Slug + "/", Current: current != nil && accessible.Slug == current.Slug})
	}
	return shell
}

// accessibleOrganizations lists the organizations the viewer can open, once
// per page. A failed read leaves the switcher with the current organization,
// or nothing outside one, rather than failing the page.
func (h *handler) accessibleOrganizations(r *http.Request, current *tenantdomain.Organization) []tenantdomain.Organization {
	ctx := r.Context()
	tenant, identity := tenantFromRequest(r), identityFromRequest(r)
	organizations, err := h.tenancy.ListAccessibleOrganizations(ctx, tenant.ID, identity.ID)
	if err != nil {
		h.logger.ErrorContext(ctx, "list organizations for shell", "error", err)
		if current != nil {
			return []tenantdomain.Organization{*current}
		}
		return nil
	}
	return organizations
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
	if role.Permits(tenantdomain.PermissionManagePlugins) {
		// The console pages of tenant plugins follow, behind the same
		// permission as their mount; the one open is current in place of the
		// list.
		pages := h.pluginNavigation(r, pluginsdk.ScopeTenant, pluginsdk.RouteAccessAdmin, tenantPluginRoles(r), consolePluginBase)
		open := slices.ContainsFunc(pages, func(item appshell.Item) bool { return item.Current })
		group.Items = append(group.Items, appshell.Item{Href: "/admin/plugins", Label: t(ctx, "console.plugins"), Icon: icon.Puzzle, Current: section == sectionPlugins && !open})
		group.Items = append(group.Items, pages...)
	}
	return group
}

func sidebarCollapsed(r *http.Request) bool {
	cookie, err := r.Cookie(sidebarCookieName)
	return err == nil && cookie.Value == "false"
}
