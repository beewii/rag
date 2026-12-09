package httpadapter

import (
	"context"
	"errors"
	"net/http"

	"github.com/beewii/rag/internal/adapter/driving/http/components/appshell"
	authdomain "github.com/beewii/rag/internal/core/auth/domain"
	tenantdomain "github.com/beewii/rag/internal/core/tenancy/domain"
	"github.com/beewii/rag/pkg/pluginsdk"
)

// auditPageSize is one screen of the audit trail. The service clamps anything
// larger.
const auditPageSize = 100

// actorFromRequest builds the tenancy actor from the tenant resolved by
// dispatch and the identity resolved by requireAuth. A tenant role the tenancy
// vocabulary does not recognize becomes a plain member, so a stored value that
// escaped the database check constraint grants nothing.
func actorFromRequest(r *http.Request) tenantdomain.Actor {
	tenant, identity := tenantFromRequest(r), identityFromRequest(r)
	role, err := tenantdomain.ParseTenantRole(identity.TenantRole)
	if err != nil {
		role = tenantdomain.TenantRoleMember
	}
	requestID, _ := r.Context().Value(requestIDKey).(string)
	return tenantdomain.Actor{RequestID: requestID, TenantID: tenant.ID, UserID: identity.ID, TenantRole: role}
}

func organizationAccessFromRequest(r *http.Request) tenantdomain.OrganizationAccess {
	access, _ := r.Context().Value(organizationAccessKey).(tenantdomain.OrganizationAccess)
	return access
}

// requirePermission gates a tenant-scoped route. The service checks the same
// permission again before it touches the store, so a route registered without
// this wrapper still cannot mutate anything.
func (h *handler) requirePermission(permission tenantdomain.Permission, next http.HandlerFunc) http.HandlerFunc {
	return h.requireAuth(func(w http.ResponseWriter, r *http.Request) {
		if !actorFromRequest(r).TenantRole.Permits(permission) {
			h.renderPageOrFragment(w, r, http.StatusForbidden, forbiddenAdminPage(), forbiddenAdminMain())
			return
		}
		next(w, r)
	})
}

// requireOrganizationPermission resolves the organization through the same
// membership-scoped lookup every organization route uses. A tenant owner
// without a membership therefore gets the ordinary 404, not an exception.
func (h *handler) requireOrganizationPermission(permission tenantdomain.Permission, next http.HandlerFunc) http.HandlerFunc {
	return h.requireOrganization(func(w http.ResponseWriter, r *http.Request, access tenantdomain.OrganizationAccess) bool {
		if !access.Role.Permits(permission) {
			h.renderPageOrFragment(w, r, http.StatusForbidden, forbiddenAdminPage(), forbiddenAdminMain())
			return false
		}
		return true
	}, next)
}

// requireOrganizationMember opens a route to every member of the
// organization, resolved as requireOrganizationPermission resolves it, with
// no permission: the route itself shows only what the member may read.
func (h *handler) requireOrganizationMember(next http.HandlerFunc) http.HandlerFunc {
	return h.requireOrganization(func(http.ResponseWriter, *http.Request, tenantdomain.OrganizationAccess) bool { return true }, next)
}

// requireOrganization authenticates the request, resolves the organization
// of its path among those of the member, and lets allow refuse it.
func (h *handler) requireOrganization(allow func(http.ResponseWriter, *http.Request, tenantdomain.OrganizationAccess) bool, next http.HandlerFunc) http.HandlerFunc {
	return h.requireAuth(func(w http.ResponseWriter, r *http.Request) {
		tenant, identity := tenantFromRequest(r), identityFromRequest(r)
		access, err := h.tenancy.ResolveAccessibleOrganization(r.Context(), tenant.ID, identity.ID, r.PathValue("organizationSlug"))
		if err != nil {
			h.tenancyFailure(w, r, "resolve organization", err)
			return
		}
		if !allow(w, r, access) {
			return
		}
		h.rememberOrganization(w, r, access.Organization.Slug)
		next(w, r.WithContext(context.WithValue(r.Context(), organizationAccessKey, access)))
	})
}

// requireConsoleWrites runs after authentication and before the permission
// check, so a read-only console reports who owns the resource instead of
// looking like a missing privilege.
func (h *handler) requireConsoleWrites(resource string, next http.HandlerFunc) http.HandlerFunc {
	return h.requireAuth(func(w http.ResponseWriter, r *http.Request) {
		if !h.localResource(resource) {
			h.renderPageOrFragment(w, r, http.StatusForbidden, controlPlanePage(), controlPlaneMain())
			return
		}
		next(w, r)
	})
}

func (h *handler) adminOverview(w http.ResponseWriter, r *http.Request) {
	organizations, err := h.tenancy.ListTenantOrganizations(r.Context(), actorFromRequest(r))
	if err != nil {
		h.tenancyFailure(w, r, "list tenant organizations", err)
		return
	}
	state := adminOrganizationsState{Organizations: organizations, Writable: h.localResource("organization"), ConsoleURL: h.consoleURL}
	state.Slots = h.pluginSlots(r, pluginsdk.SlotTenantConsoleOverview, tenantPluginRoles(r), "")
	state.Shell = h.tenantShell(r, sectionOrganizations, appshell.Crumb{Label: t(r.Context(), "nav.organizations")})
	h.renderPageOrFragment(w, r, http.StatusOK, adminOrganizationsPage(state), adminOrganizationsMain(state))
}

func (h *handler) adminAccounts(w http.ResponseWriter, r *http.Request) {
	accounts, err := h.tenancy.ListTenantAccounts(r.Context(), actorFromRequest(r))
	if err != nil {
		h.tenancyFailure(w, r, "list tenant accounts", err)
		return
	}
	state := adminAccountsState{Accounts: accounts, Writable: h.localResource("member"), ConsoleURL: h.consoleURL}
	state.Shell = h.tenantShell(r, sectionAccounts, appshell.Crumb{Label: t(r.Context(), "console.accounts")})
	h.renderPageOrFragment(w, r, http.StatusOK, adminAccountsPage(state), adminAccountsMain(state))
}

func (h *handler) adminCreateAccount(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		h.tenancyFailure(w, r, "parse account form", &tenantdomain.ValidationError{Field: "form", Message: "must be a valid form submission"})
		return
	}
	creator, ok := h.tenancy.(tenantAccountCreator)
	if !ok {
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	if _, err := creator.CreateAccount(r.Context(), actorFromRequest(r), r.PostFormValue("email"), tenantdomain.TenantRole(r.PostFormValue("tenant_role"))); err != nil {
		h.tenancyFailure(w, r, "create account", err)
		return
	}
	http.Redirect(w, r, "/admin/accounts", http.StatusSeeOther)
}

func (h *handler) adminAudit(w http.ResponseWriter, r *http.Request) {
	events, err := h.tenancy.ListAuditEvents(r.Context(), actorFromRequest(r), auditPageSize)
	if err != nil {
		h.tenancyFailure(w, r, "list audit events", err)
		return
	}
	state := adminAuditState{Events: events, Shell: h.tenantShell(r, sectionAudit, appshell.Crumb{Label: t(r.Context(), "console.audit")})}
	h.renderPageOrFragment(w, r, http.StatusOK, adminAuditPage(state), adminAuditMain(state))
}

func (h *handler) adminOrganizationMembers(w http.ResponseWriter, r *http.Request) {
	organization, members, err := h.tenancy.ListTenantOrganizationMembers(r.Context(), actorFromRequest(r), r.PathValue("organizationSlug"))
	if err != nil {
		h.tenancyFailure(w, r, "list tenant organization members", err)
		return
	}
	state := membersState{Organization: organization, Members: members, Writable: h.localResource("organization_membership"), Administrative: true, ConsoleURL: h.consoleURL}
	state.Shell = h.tenantShell(r, sectionOrganizations, appshell.Crumb{Label: t(r.Context(), "nav.organizations"), Href: "/admin"}, appshell.Crumb{Label: organization.Name})
	h.renderPageOrFragment(w, r, http.StatusOK, membersPage(state), membersMain(state))
}

func (h *handler) adminCreateOrganization(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		h.tenancyFailure(w, r, "parse organization form", &tenantdomain.ValidationError{Field: "form", Message: "must be a valid form submission"})
		return
	}
	if _, err := h.tenancy.CreateOrganization(r.Context(), actorFromRequest(r), r.PostFormValue("slug"), r.PostFormValue("name")); err != nil {
		h.tenancyFailure(w, r, "create organization", err)
		return
	}
	http.Redirect(w, r, "/admin", http.StatusSeeOther)
}

func (h *handler) adminSetOrganizationStatus(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		h.tenancyFailure(w, r, "parse organization status form", &tenantdomain.ValidationError{Field: "form", Message: "must be a valid form submission"})
		return
	}
	status := tenantdomain.Status(r.PostFormValue("status"))
	if _, err := h.tenancy.SetOrganizationStatus(r.Context(), actorFromRequest(r), r.PathValue("organizationSlug"), status); err != nil {
		h.tenancyFailure(w, r, "set organization status", err)
		return
	}
	http.Redirect(w, r, "/admin", http.StatusSeeOther)
}

// adminSetOrganizationMembership is the escalation path a tenant owner uses to
// reach an organization's contents. It is deliberately not a special case: it
// writes the same membership row and the same audit record as any other
// membership change.
func (h *handler) adminSetOrganizationMembership(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		h.tenancyFailure(w, r, "parse membership form", &tenantdomain.ValidationError{Field: "form", Message: "must be a valid form submission"})
		return
	}
	slug := r.PathValue("organizationSlug")
	role := tenantdomain.OrganizationRole(r.PostFormValue("role"))
	status := tenantdomain.Status(r.PostFormValue("status"))
	if _, err := h.tenancy.SetTenantOrganizationMembership(r.Context(), actorFromRequest(r), slug, r.PostFormValue("user_id"), role, status); err != nil {
		h.tenancyFailure(w, r, "set tenant organization membership", err)
		return
	}
	http.Redirect(w, r, "/admin/organizations/"+slug+"/members", http.StatusSeeOther)
}

func (h *handler) adminSetAccountStatus(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		h.tenancyFailure(w, r, "parse account status form", &tenantdomain.ValidationError{Field: "form", Message: "must be a valid form submission"})
		return
	}
	status := tenantdomain.Status(r.PostFormValue("status"))
	if _, err := h.tenancy.SetAccountStatus(r.Context(), actorFromRequest(r), r.PathValue("userID"), status); err != nil {
		h.tenancyFailure(w, r, "set account status", err)
		return
	}
	http.Redirect(w, r, "/admin/accounts", http.StatusSeeOther)
}

func (h *handler) adminSetAccountRole(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		h.tenancyFailure(w, r, "parse account role form", &tenantdomain.ValidationError{Field: "form", Message: "must be a valid form submission"})
		return
	}
	role := tenantdomain.TenantRole(r.PostFormValue("tenant_role"))
	if _, err := h.tenancy.SetAccountTenantRole(r.Context(), actorFromRequest(r), r.PathValue("userID"), role); err != nil {
		h.tenancyFailure(w, r, "set account tenant role", err)
		return
	}
	http.Redirect(w, r, "/admin/accounts", http.StatusSeeOther)
}

func (h *handler) organizationMembers(w http.ResponseWriter, r *http.Request) {
	access := organizationAccessFromRequest(r)
	members, err := h.tenancy.ListOrganizationMembers(r.Context(), actorFromRequest(r), access)
	if err != nil {
		h.tenancyFailure(w, r, "list organization members", err)
		return
	}
	state := membersState{
		Organization: access.Organization,
		Members:      members,
		Writable:     h.localResource("organization_membership"),
		ManageOwners: access.Role.Permits(tenantdomain.PermissionManageOrganizationOwners),
		ConsoleURL:   h.consoleURL,
	}
	state.Shell = h.organizationShell(r, access, sectionMembers, appshell.Crumb{Label: t(r.Context(), "members.title")})
	h.renderPageOrFragment(w, r, http.StatusOK, membersPage(state), membersMain(state))
}

func (h *handler) setOrganizationMembership(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		h.tenancyFailure(w, r, "parse membership form", &tenantdomain.ValidationError{Field: "form", Message: "must be a valid form submission"})
		return
	}
	access := organizationAccessFromRequest(r)
	role := tenantdomain.OrganizationRole(r.PostFormValue("role"))
	status := tenantdomain.Status(r.PostFormValue("status"))
	if _, err := h.tenancy.SetOrganizationMembership(r.Context(), actorFromRequest(r), access, r.PostFormValue("user_id"), role, status); err != nil {
		h.tenancyFailure(w, r, "set organization membership", err)
		return
	}
	http.Redirect(w, r, "/o/"+access.Organization.Slug+"/members", http.StatusSeeOther)
}

// tenancyFailure maps the tenancy sentinels to responses once, so every console
// route reports a refused permission, a missing record, and a refused last
// owner the same way.
func (h *handler) tenancyFailure(w http.ResponseWriter, r *http.Request, operation string, err error) {
	var validation *tenantdomain.ValidationError
	switch {
	case errors.Is(err, tenantdomain.ErrNotFound), errors.Is(err, authdomain.ErrNotFound):
		h.notFound(w, r)
	case errors.Is(err, tenantdomain.ErrForbidden):
		h.renderPageOrFragment(w, r, http.StatusForbidden, forbiddenAdminPage(), forbiddenAdminMain())
	case errors.Is(err, tenantdomain.ErrLastOwner):
		h.renderPageOrFragment(w, r, http.StatusConflict, lastOwnerPage(), lastOwnerMain())
	case errors.Is(err, tenantdomain.ErrMemberLimit):
		h.renderPageOrFragment(w, r, http.StatusConflict, memberLimitPage(), memberLimitMain())
	case errors.Is(err, tenantdomain.ErrConflict), errors.Is(err, tenantdomain.ErrDeleted):
		h.renderPageOrFragment(w, r, http.StatusConflict, conflictPage(), conflictMain())
	case errors.As(err, &validation):
		h.renderPageOrFragment(w, r, http.StatusBadRequest, invalidRequestPage(), invalidRequestMain())
	default:
		h.logger.ErrorContext(r.Context(), operation, "error", err)
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
	}
}
