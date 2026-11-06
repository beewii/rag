package provisioning

import (
	"encoding/json"
	"strings"
	"testing"

	authdomain "github.com/kvitrvn/go-saas/internal/core/auth/domain"
)

func TestMemberIdentityTransport(t *testing.T) {
	path := "/v1/tenants/" + provisionTenant + "/members/" + provisionMember
	for _, tc := range []struct {
		identity string
		status   int
	}{
		{`{"issuer":"https://issuer.example/","subject":"Case Sensitive"}`, 200},
		{`null`, 400},
		{`[]`, 400},
		{`"subject"`, 400},
		{`{"issuer":"https://issuer.example","subject":"sub","unknown":true}`, 400},
		{`{"issuer":12,"subject":"sub"}`, 400},
	} {
		t.Run(tc.identity, func(t *testing.T) {
			members := &fakeMembers{}
			h := provisioningHandler(&fakeTenancyStore{}, members)
			body := `{"email":"contact@example.test","tenant_role":"member","status":"active","identity":` + tc.identity + `}`
			response := authorizedRequest(t, h, "PUT", path, body, "application/json", allowedURI)
			if response.Code != tc.status {
				t.Fatalf("status=%d body=%s", response.Code, response.Body)
			}
			if tc.status != 200 {
				if members.user.ID != "" {
					t.Fatal("invalid identity reached service")
				}
				return
			}
			var got memberRepresentation
			if err := json.Unmarshal(response.Body.Bytes(), &got); err != nil || got.Identity == nil || got.Identity.Subject != "Case Sensitive" || got.Identity.Issuer != "https://issuer.example/" {
				t.Fatalf("identity response mismatch: %v %v", got, err)
			}
		})
	}
	for _, tc := range []struct {
		err  error
		code string
	}{{authdomain.ErrIdentityConflict, "identity_conflict"}, {authdomain.ErrPrincipalConflict, "principal_conflict"}} {
		response := authorizedRequest(t, provisioningHandler(&fakeTenancyStore{}, &fakeMembers{err: tc.err}), "PUT", path, `{"email":"contact@example.test","tenant_role":"member","status":"active"}`, "application/json", allowedURI)
		if response.Code != 409 || !strings.Contains(response.Body.String(), `"code":"`+tc.code+`"`) {
			t.Fatalf("conflict mapping: %d %s", response.Code, response.Body)
		}
	}
}
