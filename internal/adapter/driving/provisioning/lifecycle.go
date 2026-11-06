package provisioning

import (
	"context"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/kvitrvn/go-saas/internal/core/tenancy/domain"
	"github.com/kvitrvn/go-saas/internal/core/tenancy/service"
)

type lifecycleManager interface {
	ReadDeletion(context.Context, string, string, string) (service.Deletion, error)
	ScheduleDeletion(context.Context, domain.ProvisioningActor, string, string, string, *domain.WriteCondition) (service.Deletion, error)
	ConfirmExport(context.Context, domain.ProvisioningActor, string, string, string, *domain.WriteCondition, string) (service.Deletion, error)
}
type deletionResponse struct {
	ResourceType string     `json:"resource_type"`
	TenantID     string     `json:"tenant_id"`
	ResourceID   string     `json:"resource_id"`
	DeletedAt    time.Time  `json:"deleted_at"`
	PurgeAfter   time.Time  `json:"purge_after"`
	ExportSHA256 string     `json:"export_sha256,omitempty"`
	ConfirmedAt  *time.Time `json:"confirmed_at,omitempty"`
}

func (h *handler) registerLifecycle(mux *http.ServeMux) {
	for _, resource := range []struct{ kind, path, key string }{
		{"tenant", "/v1/tenants/{tenantID}", "tenantID"},
		{"organization", "/v1/tenants/{tenantID}/organizations/{organizationID}", "organizationID"},
		{"member", "/v1/tenants/{tenantID}/members/{memberID}", "memberID"},
	} {
		handle := func(w http.ResponseWriter, r *http.Request) {
			h.resourceLifecycle(w, r, resource.kind, r.PathValue(resource.key))
		}
		mux.HandleFunc("DELETE "+resource.path, h.requireResourceOwner(resource.kind, handle))
		mux.HandleFunc("GET "+resource.path+"/deletion", handle)
		mux.HandleFunc("POST "+resource.path+"/purge-confirmation", h.requireResourceOwner(resource.kind, handle))
	}
}
func (h *handler) resourceLifecycle(w http.ResponseWriter, r *http.Request, kind, id string) {
	w.Header().Set("Cache-Control", "no-store")
	if audit, ok := r.Context().Value(auditKey).(*auditContext); ok {
		audit.operation = r.Pattern
	}
	if r.URL.RawQuery != "" {
		writeError(w, 400, "invalid_parameter", "Query parameters are not supported.")
		return
	}
	if h.lifecycle == nil {
		writeError(w, 500, "internal_error", "Lifecycle is unavailable.")
		return
	}
	var d service.Deletion
	var err error
	tenant := r.PathValue("tenantID")
	if r.Method == http.MethodGet {
		if !h.validateRead(w, r) {
			return
		}
		d, err = h.lifecycle.ReadDeletion(r.Context(), kind, tenant, id)
	} else {
		condition, ok := readWriteCondition(w, r)
		if !ok {
			return
		}
		if r.Method == http.MethodDelete {
			body, readErr := io.ReadAll(io.LimitReader(r.Body, 1))
			if readErr != nil || len(body) != 0 {
				writeError(w, 400, "invalid_parameter", "DELETE requires an empty body.")
				return
			}
			d, err = h.lifecycle.ScheduleDeletion(r.Context(), provisioningActor(r), kind, tenant, id, condition)
		} else {
			if condition == nil || condition.Any || len(condition.UpdatedAtMicros) == 0 {
				writeError(w, 428, "precondition_required", "An explicit If-Match version is required.")
				return
			}
			var input struct {
				ExportSHA256 string `json:"export_sha256"`
			}
			if !decode(w, r, &input) {
				return
			}
			d, err = h.lifecycle.ConfirmExport(r.Context(), provisioningActor(r), kind, tenant, id, condition, input.ExportSHA256)
		}
	}
	if errors.Is(err, domain.ErrNotFound) {
		err = ErrNotFound
	}
	if !h.handleError(w, r, r.Pattern, tenant, id, err) {
		return
	}
	w.Header().Set("ETag", resourceETag(d.DeletedAt))
	status := http.StatusOK
	if r.Method == http.MethodDelete {
		status = http.StatusAccepted
	}
	writeJSON(w, status, deletionResponse{d.ResourceType, d.TenantID, d.ResourceID, d.DeletedAt, d.PurgeAfter, d.ExportSHA256, d.ConfirmedAt})
}
