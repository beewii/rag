package httpadapter

import (
	"net/http"
	"strings"
	"testing"
)

func TestProviderRefusalUsesStoredTrustedTenantHostname(t *testing.T) {
	auth, tenancy := defaultFakes()
	handler := newTestHandler(auth, tenancy, true)
	rec := request(t, handler, http.MethodGet, "http://app.localhost:8080/oidc/callback?state=state&error=access_denied", nil, &http.Cookie{Name: developmentAuthRequestCookieName, Value: "oidc-browser"})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "http://demo.localhost:8080/sign-in") {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body)
	}
}

func TestSharedOriginAndTenantRoutesDoNotBleedAcrossHosts(t *testing.T) {
	auth, tenancy := defaultFakes()
	handler := newTestHandler(auth, tenancy, true)
	for _, rawURL := range []string{"http://demo.localhost/oidc/continue?start=start-token", "http://demo.localhost/oidc/callback?state=state"} {
		rec := request(t, handler, http.MethodGet, rawURL, nil)
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s status=%d", rawURL, rec.Code)
		}
	}
}
