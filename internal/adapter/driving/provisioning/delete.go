package provisioning

import (
	"context"
	"io"
	"net/http"

	"github.com/kvitrvn/go-saas/internal/core/tenancy/domain"
)

type resourceDeleter interface {
	DeleteDomain(context.Context, domain.ProvisioningActor, string, string, *domain.WriteCondition) error
	DeleteMembership(context.Context, domain.ProvisioningActor, string, string, string, *domain.WriteCondition) error
}

func (h *handler) deleteResource(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if audit, ok := r.Context().Value(auditKey).(*auditContext); ok {
		audit.operation = r.Pattern
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 1))
	if err != nil || len(body) != 0 || r.URL.RawQuery != "" {
		writeError(w, 400, "invalid_parameter", "DELETE requires an empty body and no query parameters.")
		return
	}
	condition, ok := readWriteCondition(w, r)
	if !ok {
		return
	}
	if h.deletions == nil {
		writeError(w, 500, "internal_error", "An internal error occurred.")
		return
	}
	if hostname := r.PathValue("hostname"); hostname != "" {
		host, hostErr := domain.NormalizeHostname(hostname)
		if hostErr != nil || host == h.baseHostname {
			writeError(w, 400, "invalid_hostname", "The hostname is invalid or reserved.")
			return
		}
		err = h.deletions.DeleteDomain(r.Context(), provisioningActor(r), r.PathValue("tenantID"), host, condition)
	} else {
		err = h.deletions.DeleteMembership(r.Context(), provisioningActor(r), r.PathValue("tenantID"), r.PathValue("organizationID"), r.PathValue("memberID"), condition)
	}
	if !h.handleError(w, r, r.Pattern, r.PathValue("tenantID"), "", err) {
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
