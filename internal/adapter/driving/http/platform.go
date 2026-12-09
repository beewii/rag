package httpadapter

import (
	"context"
	"errors"
	"net/http"

	"github.com/beewii/rag/internal/adapter/driving/http/components/appshell"
	platformdomain "github.com/beewii/rag/internal/core/platform/domain"
	"github.com/beewii/rag/pkg/pluginsdk"
)

type platformManager interface {
	ListTenants(context.Context, platformdomain.Actor) ([]platformdomain.Tenant, error)
	CreateTenant(context.Context, platformdomain.Actor, platformdomain.CreateTenant) (platformdomain.Tenant, error)
	SetTenantStatus(context.Context, platformdomain.Actor, string, platformdomain.Status) error
	SetDomainStatus(context.Context, platformdomain.Actor, string, string, platformdomain.Status) error
}

type platformState struct {
	Tenants                                  []platformdomain.Tenant
	Create, TenantsWritable, DomainsWritable bool
	// Plugins links the platform plugin console.
	Plugins bool
	// PluginNavigation lists the granted administration pages of platform
	// plugins.
	PluginNavigation []appshell.Item
}

func oppositePlatformStatus(status platformdomain.Status) string {
	if status == platformdomain.StatusActive {
		return string(platformdomain.StatusSuspended)
	}
	return string(platformdomain.StatusActive)
}

// platformStatusAction returns the message key of the status toggle.
func platformStatusAction(status platformdomain.Status) string {
	if status == platformdomain.StatusActive {
		return "platform.tenants.suspend"
	}
	return "platform.tenants.reactivate"
}

func platformActor(r *http.Request) platformdomain.Actor {
	identity := identityFromRequest(r)
	requestID, _ := r.Context().Value(requestIDKey).(string)
	return platformdomain.Actor{RequestID: requestID, PrincipalID: identity.PrincipalID, PlatformRole: identity.PlatformRole}
}

func (h *handler) requirePlatform(next http.HandlerFunc) http.HandlerFunc {
	return h.requireAuth(func(w http.ResponseWriter, r *http.Request) {
		if !h.standalone || identityFromRequest(r).PlatformRole != "admin:platform" {
			h.renderPageOrFragment(w, r, http.StatusForbidden, forbiddenAdminPage(), forbiddenAdminMain())
			return
		}
		next(w, r)
	})
}

func (h *handler) platformOverview(w http.ResponseWriter, r *http.Request) {
	items, err := h.platform.ListTenants(r.Context(), platformActor(r))
	if err != nil {
		h.platformFailure(w, r, "list platform tenants", err)
		return
	}
	state := platformState{Tenants: items, Create: h.localBootstrap(), TenantsWritable: h.localResource("tenant"), DomainsWritable: h.localResource("tenant_domain"), Plugins: h.platformPluginsConsole}
	if h.platformPluginsConsole {
		state.PluginNavigation = h.pluginNavigation(r, pluginsdk.ScopePlatform, pluginsdk.RouteAccessAdmin, h.platformPluginRoles(r), platformPluginBase)
	}
	h.renderPageOrFragment(w, r, http.StatusOK, platformPage(state), platformMain(state))
}

func (h *handler) platformCreateTenant(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		h.platformFailure(w, r, "parse platform tenant form", &platformdomain.ValidationError{Field: "form", Message: "must be a valid form submission"})
		return
	}
	_, err := h.platform.CreateTenant(r.Context(), platformActor(r), platformdomain.CreateTenant{Slug: r.PostFormValue("slug"), Name: r.PostFormValue("name"), Domain: r.PostFormValue("domain"), OwnerEmail: r.PostFormValue("owner_email")})
	if err != nil {
		h.platformFailure(w, r, "create platform tenant", err)
		return
	}
	http.Redirect(w, r, "/platform", http.StatusSeeOther)
}

func (h *handler) platformSetTenantStatus(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		h.platformFailure(w, r, "parse platform tenant status", err)
		return
	}
	if err := h.platform.SetTenantStatus(r.Context(), platformActor(r), r.PathValue("tenantID"), platformdomain.Status(r.PostFormValue("status"))); err != nil {
		h.platformFailure(w, r, "set platform tenant status", err)
		return
	}
	http.Redirect(w, r, "/platform", http.StatusSeeOther)
}

func (h *handler) platformSetDomainStatus(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		h.platformFailure(w, r, "parse platform domain status", err)
		return
	}
	if err := h.platform.SetDomainStatus(r.Context(), platformActor(r), r.PathValue("tenantID"), r.PathValue("hostname"), platformdomain.Status(r.PostFormValue("status"))); err != nil {
		h.platformFailure(w, r, "set platform domain status", err)
		return
	}
	http.Redirect(w, r, "/platform", http.StatusSeeOther)
}

func (h *handler) platformFailure(w http.ResponseWriter, r *http.Request, operation string, err error) {
	var validation *platformdomain.ValidationError
	switch {
	case errors.Is(err, platformdomain.ErrForbidden):
		h.renderPageOrFragment(w, r, http.StatusForbidden, forbiddenAdminPage(), forbiddenAdminMain())
	case errors.Is(err, platformdomain.ErrNotFound):
		h.notFound(w, r)
	case errors.Is(err, platformdomain.ErrConflict):
		h.renderPageOrFragment(w, r, http.StatusConflict, conflictPage(), conflictMain())
	case errors.As(err, &validation):
		h.renderPageOrFragment(w, r, http.StatusBadRequest, invalidRequestPage(), invalidRequestMain())
	default:
		h.logger.ErrorContext(r.Context(), operation, "error", err)
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
	}
}
