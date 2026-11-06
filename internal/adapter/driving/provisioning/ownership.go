package provisioning

import "net/http"

func (h *handler) requireResourceOwner(resource string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		for _, descriptor := range h.resources {
			if descriptor.Type == resource && descriptor.Ownership == "local" {
				w.Header().Set("Cache-Control", "no-store")
				writeError(w, 409, "resource_owned_locally", "The resource is owned locally.")
				return
			}
		}
		next(w, r)
	}
}
