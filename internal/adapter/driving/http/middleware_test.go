package httpadapter

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"testing"
)

func TestRequestIDUsesServerGeneratedAuditFormat(t *testing.T) {
	for _, tt := range []struct {
		name, incoming string
	}{
		{name: "absent"},
		{name: "valid client ID", incoming: "0123456789abcdef0123456789abcdef"},
		{name: "invalid client ID", incoming: "client-request"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var contextID string
			handler := requestID(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				contextID, _ = r.Context().Value(requestIDKey).(string)
				w.WriteHeader(http.StatusNoContent)
			}))
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			if tt.incoming != "" {
				req.Header.Set("X-Request-ID", tt.incoming)
			}
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, req)
			id := response.Header().Get("X-Request-ID")
			if !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(id) {
				t.Fatalf("request ID=%q, want 32 lowercase hexadecimal characters", id)
			}
			if contextID != id {
				t.Errorf("context ID=%q, header ID=%q", contextID, id)
			}
			if id == tt.incoming {
				t.Error("the client request ID was reused")
			}
		})
	}
}
