package httpadapter

import (
	"context"
	"errors"
	"net/http"
	"strconv"

	plugindomain "github.com/beewii/rag/internal/core/plugins/domain"
	"github.com/beewii/rag/pkg/pluginsdk"
)

// PluginActivation offers tenant plugins and turns them on and off per
// tenant. A tenant plugin serves a tenant only while it is offered there and
// enabled by it.
type PluginActivation interface {
	Offers(ctx context.Context) (map[string]plugindomain.Offer, error)
	SetOffer(ctx context.Context, actor plugindomain.PlatformActor, offer plugindomain.Offer, expected int64) error
	Activations(ctx context.Context, tenantID string) ([]plugindomain.Activation, error)
	Enable(ctx context.Context, actor plugindomain.TenantActor, plugin string) error
	Disable(ctx context.Context, actor plugindomain.TenantActor, plugin string) error
}

// activePlugins returns the tenant plugins that serve tenantID, read on every
// request. Without an activation service, none does.
func (h *handler) activePlugins(ctx context.Context, tenantID string) (map[string]bool, error) {
	active := map[string]bool{}
	if h.activation == nil || tenantID == "" {
		return active, nil
	}
	activations, err := h.activation.Activations(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	for _, activation := range activations {
		if activation.Active() {
			active[activation.Plugin] = true
		}
	}
	return active, nil
}

// tenantPlugin returns the loaded tenant plugin name, if any.
func (h *handler) tenantPlugin(name string) (PluginInfo, bool) {
	if h.plugins == nil {
		return PluginInfo{}, false
	}
	for _, plugin := range h.plugins.List() {
		if plugin.Name == name && plugin.Manifest.Scope == pluginsdk.ScopeTenant {
			return plugin, true
		}
	}
	return PluginInfo{}, false
}

// changePluginActivation enables or disables a tenant plugin for the tenant
// of the owner asking. Only a plugin loaded here is enabled; any plugin is
// disabled, since another replica may serve one this replica failed to load.
func (h *handler) changePluginActivation(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		h.renderPageOrFragment(w, r, http.StatusBadRequest, invalidRequestPage(), invalidRequestMain())
		return
	}
	name, action := r.PostFormValue("plugin"), r.PostFormValue("action")
	if action != "enable" && action != "disable" {
		h.renderPageOrFragment(w, r, http.StatusBadRequest, invalidRequestPage(), invalidRequestMain())
		return
	}
	if _, ok := h.tenantPlugin(name); h.activation == nil || (!ok && action == "enable") {
		h.notFound(w, r)
		return
	}
	actor := actorFromRequest(r)
	tenantActor := plugindomain.TenantActor{TenantID: actor.TenantID, UserID: actor.UserID}
	var err error
	if action == "enable" {
		err = h.activation.Enable(r.Context(), tenantActor, name)
	} else {
		err = h.activation.Disable(r.Context(), tenantActor, name)
	}
	var validation *plugindomain.ValidationError
	switch {
	case err == nil:
		http.Redirect(w, r, "/admin/plugins", http.StatusSeeOther)
	case errors.Is(err, plugindomain.ErrNotOffered):
		h.renderAdminPlugins(w, r, http.StatusConflict, "plugins.error.not_offered")
	case errors.Is(err, plugindomain.ErrFrozen):
		h.renderAdminPlugins(w, r, http.StatusConflict, "plugins.error.frozen")
	case errors.Is(err, plugindomain.ErrHook):
		h.logger.WarnContext(r.Context(), "plugin refused its activation", "plugin", name, "error", err)
		h.renderAdminPlugins(w, r, http.StatusBadGateway, "plugins.error.hook")
	case errors.As(err, &validation):
		h.renderPageOrFragment(w, r, http.StatusBadRequest, invalidRequestPage(), invalidRequestMain())
	default:
		h.logger.ErrorContext(r.Context(), "change plugin activation", "plugin", name, "error", err)
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
	}
}

// offerPlugin replaces the offer of a tenant plugin, from the revision the
// form was rendered with.
func (h *handler) offerPlugin(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		h.renderPageOrFragment(w, r, http.StatusBadRequest, invalidRequestPage(), invalidRequestMain())
		return
	}
	name := r.PostFormValue("plugin")
	if _, ok := h.tenantPlugin(name); !ok || h.activation == nil {
		h.notFound(w, r)
		return
	}
	revision, err := strconv.ParseInt(r.PostFormValue("revision"), 10, 64)
	audience := r.PostFormValue("audience")
	if err != nil || (audience != "all" && audience != "listed") {
		h.renderPageOrFragment(w, r, http.StatusBadRequest, invalidRequestPage(), invalidRequestMain())
		return
	}
	offer := plugindomain.Offer{Plugin: name, AllTenants: audience == "all"}
	if !offer.AllTenants {
		offer.TenantIDs = r.PostForm["tenant"]
	}
	err = h.activation.SetOffer(r.Context(), plugindomain.PlatformActor{PrincipalID: identityFromRequest(r).PrincipalID}, offer, revision)
	var validation *plugindomain.ValidationError
	switch {
	case err == nil:
		http.Redirect(w, r, "/platform/plugins", http.StatusSeeOther)
	case errors.Is(err, plugindomain.ErrRevisionConflict):
		h.renderPlatformPlugins(w, r, http.StatusConflict, "platform.plugins.error.conflict")
	case errors.Is(err, plugindomain.ErrUnknownTenant), errors.As(err, &validation):
		h.renderPageOrFragment(w, r, http.StatusBadRequest, invalidRequestPage(), invalidRequestMain())
	default:
		h.logger.ErrorContext(r.Context(), "offer plugin", "plugin", name, "error", err)
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
	}
}

// pluginStateKey names the state of a tenant plugin for the tenant.
func pluginStateKey(activation plugindomain.Activation) string {
	switch {
	case activation.Active():
		return "plugins.state.on"
	case activation.Offered:
		return "plugins.state.off"
	}
	return "plugins.state.not_offered"
}
