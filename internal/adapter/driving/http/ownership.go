package httpadapter

import "net/http"

func (h *handler) localResource(resource string) bool {
	if owner, ok := h.ownership[resource]; ok {
		return owner == "local"
	}
	return h.consoleWrites
}

func (h *handler) localBootstrap() bool {
	for _, resource := range []string{"tenant", "tenant_domain", "organization", "member", "organization_membership"} {
		if !h.localResource(resource) {
			return false
		}
	}
	return true
}

func (h *handler) requireLocalBootstrap(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !h.localBootstrap() {
			h.renderPageOrFragment(w, r, http.StatusForbidden, controlPlanePage(), controlPlaneMain())
			return
		}
		next(w, r)
	}
}
