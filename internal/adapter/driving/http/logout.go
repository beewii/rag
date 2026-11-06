package httpadapter

import (
	"errors"
	"mime"
	"net/http"

	"github.com/kvitrvn/go-saas/internal/core/auth/domain"
	authservice "github.com/kvitrvn/go-saas/internal/core/auth/service"
)

func (h *handler) backChannelLogout(providerID string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		contentType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || contentType != "application/x-www-form-urlencoded" {
			http.Error(w, "Invalid logout request", http.StatusBadRequest)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 32<<10)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Invalid logout request", http.StatusBadRequest)
			return
		}
		tokens := r.PostForm["logout_token"]
		if len(tokens) != 1 || tokens[0] == "" || len(tokens[0]) > 16<<10 {
			http.Error(w, "Invalid logout request", http.StatusBadRequest)
			return
		}
		err = h.auth.BackChannelLogout(r.Context(), providerID, tokens[0])
		switch {
		case err == nil:
			w.WriteHeader(http.StatusOK)
		case errors.Is(err, authservice.ErrUnknownProvider):
			http.NotFound(w, r)
		case errors.Is(err, domain.ErrInvalidLogout):
			http.Error(w, "Invalid logout request", http.StatusBadRequest)
		default:
			// Neither JWTs nor provider subjects belong in logs.
			h.logger.ErrorContext(r.Context(), "back-channel logout failed", "provider", providerID)
			http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		}
	}
}
