package provisioning

import (
	"encoding/json"
	"testing"
)

func TestLocallyOwnedResourcesRejectExternalWritesBeforeDecoding(t *testing.T) {
	ownership := map[string]string{"tenant": "local", "tenant_domain": "local", "organization": "local", "member": "local", "organization_membership": "local", "webhook_subscription": "local"}
	h := NewHandler(Options{Ownership: ownership, AllowedClientURIs: []string{allowedURI}})
	paths := []string{"/v1/tenants/" + provisionTenant, "/v1/tenants/" + provisionTenant + "/domains/example.test", "/v1/tenants/" + provisionTenant + "/organizations/" + provisionOrganization, "/v1/tenants/" + provisionTenant + "/members/" + provisionMember, "/v1/tenants/" + provisionTenant + "/organizations/" + provisionOrganization + "/members/" + provisionMember, "/v1/webhook-subscriptions/" + provisionTenant}
	for _, path := range paths {
		res := authorizedRequest(t, h, "PUT", path, "invalid", "text/plain", allowedURI)
		var got struct{ Error struct{ Code string } }
		if err := json.Unmarshal(res.Body.Bytes(), &got); err != nil || res.Code != 409 || got.Error.Code != "resource_owned_locally" {
			t.Fatalf("%s: %d %s", path, res.Code, res.Body)
		}
	}
	for _, path := range []string{paths[1], paths[4]} {
		if res := authorizedRequest(t, h, "DELETE", path, "", "", allowedURI); res.Code != 409 {
			t.Fatalf("DELETE %s: %d", path, res.Code)
		}
	}
	ownership["tenant"] = "control_plane"
	res := authorizedRequest(t, h, "GET", "/v1/manifest?profile="+ManifestProfile, "", "", allowedURI)
	var manifest fullManifest
	if err := json.Unmarshal(res.Body.Bytes(), &manifest); err != nil {
		t.Fatal(err)
	}
	for _, resource := range manifest.Resources {
		if resource.Ownership != "local" {
			t.Fatal("manifest policy changed")
		}
	}
}
