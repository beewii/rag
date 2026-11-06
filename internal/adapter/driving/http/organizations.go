package httpadapter

import (
	"errors"
	"net/http"

	tenantdomain "github.com/kvitrvn/go-saas/internal/core/tenancy/domain"
)

func (h *handler) home(w http.ResponseWriter, r *http.Request) {
	tenant, identity := tenantFromRequest(r), identityFromRequest(r)
	if tenant.ID == "" {
		if h.standalone && identity.PlatformRole == "admin:platform" {
			http.Redirect(w, r, "/platform", http.StatusSeeOther)
			return
		}
		http.Redirect(w, r, "/tenants", http.StatusSeeOther)
		return
	}
	organizations, err := h.tenancy.ListAccessibleOrganizations(r.Context(), tenant.ID, identity.ID)
	if err != nil {
		h.logger.ErrorContext(r.Context(), "list organizations", "error", err)
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	switch len(organizations) {
	case 0:
		// A tenant owner with no membership lands here too. Supervising the
		// tenant is a separate surface and never opens an organization.
		if actorFromRequest(r).TenantRole.Permits(tenantdomain.PermissionManageOrganizations) {
			http.Redirect(w, r, "/admin", http.StatusSeeOther)
			return
		}
		h.renderPageOrFragment(w, r, http.StatusForbidden, forbiddenPage(), forbiddenMain())
	case 1:
		http.Redirect(w, r, "/o/"+organizations[0].Slug+"/", http.StatusSeeOther)
	default:
		http.Redirect(w, r, "/organizations", http.StatusSeeOther)
	}
}

func (h *handler) organizations(w http.ResponseWriter, r *http.Request) {
	tenant, identity := tenantFromRequest(r), identityFromRequest(r)
	organizations, err := h.tenancy.ListAccessibleOrganizations(r.Context(), tenant.ID, identity.ID)
	if err != nil {
		h.logger.ErrorContext(r.Context(), "list organizations", "error", err)
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	if len(organizations) == 0 {
		h.renderPageOrFragment(w, r, http.StatusForbidden, forbiddenPage(), forbiddenMain())
		return
	}
	state := organizationsState{Organizations: organizations, Administrative: actorFromRequest(r).TenantRole.Permits(tenantdomain.PermissionManageOrganizations)}
	h.renderPageOrFragment(w, r, http.StatusOK, organizationsPage(state), organizationsMain(state))
}

func (h *handler) organization(w http.ResponseWriter, r *http.Request) {
	tenant, identity := tenantFromRequest(r), identityFromRequest(r)
	access, err := h.tenancy.ResolveAccessibleOrganization(r.Context(), tenant.ID, identity.ID, r.PathValue("organizationSlug"))
	if errors.Is(err, tenantdomain.ErrNotFound) {
		h.notFound(w, r)
		return
	}
	if err != nil {
		h.logger.ErrorContext(r.Context(), "resolve organization", "error", err)
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	state := organizationState{
		Access:         access,
		Administrative: actorFromRequest(r).TenantRole.Permits(tenantdomain.PermissionManageOrganizations),
		CanManage:      access.Role.Permits(tenantdomain.PermissionManageOrganizationMembers),
		CanManageTeams: h.teamConsole != nil && access.Role.Permits(tenantdomain.PermissionManageTeams),
	}
	h.renderPageOrFragment(w, r, http.StatusOK, organizationPage(state), organizationMain(state))
}
