package provisioning

import (
	"encoding/json"
	"fmt"
	"testing"

	tenantdomain "github.com/beewii/rag/internal/core/tenancy/domain"
)

func TestProvisioningLastOwnerErrorsSurviveWrapping(t *testing.T) {
	sentinel := fmt.Errorf("persistence: %w", tenantdomain.ErrLastOwner)
	h := provisioningHandler(&fakeTenancyStore{err: sentinel}, &fakeMembers{err: sentinel})
	for _, tc := range []struct{ path, body string }{
		{"/v1/tenants/" + provisionTenant + "/members/" + provisionMember, `{"email":"fixture@example.test","tenant_role":"member","status":"active"}`},
		{"/v1/tenants/" + provisionTenant + "/organizations/" + provisionOrganization + "/members/" + provisionMember, `{"role":"member","status":"active"}`},
	} {
		response := authorizedRequest(t, h, "PUT", tc.path, tc.body, "application/json", allowedURI)
		var envelope struct{ Error struct{ Code string } }
		if response.Code != 409 || json.Unmarshal(response.Body.Bytes(), &envelope) != nil || envelope.Error.Code != "last_owner" || !validRequestID(response.Header().Get("X-Request-ID")) {
			t.Fatalf("invalid last-owner response: status=%d", response.Code)
		}
	}
}

func TestProvisioningReportsTheMemberLimit(t *testing.T) {
	sentinel := fmt.Errorf("upsert user: %w", tenantdomain.ErrMemberLimit)
	h := provisioningHandler(&fakeTenancyStore{}, &fakeMembers{err: sentinel})
	response := authorizedRequest(t, h, "PUT", "/v1/tenants/"+provisionTenant+"/members/"+provisionMember, `{"email":"fixture@example.test","tenant_role":"member","status":"active"}`, "application/json", allowedURI)
	var envelope struct{ Error struct{ Code string } }
	if response.Code != 409 || json.Unmarshal(response.Body.Bytes(), &envelope) != nil || envelope.Error.Code != "member_limit" {
		t.Fatalf("invalid member-limit response: status=%d body=%s", response.Code, response.Body.String())
	}
}
