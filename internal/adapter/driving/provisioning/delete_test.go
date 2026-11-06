package provisioning

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/kvitrvn/go-saas/internal/core/tenancy/domain"
)

type deletionStub struct {
	calls     int
	actor     domain.ProvisioningActor
	condition *domain.WriteCondition
	err       error
}

func (s *deletionStub) DeleteDomain(_ context.Context, a domain.ProvisioningActor, _, _ string, c *domain.WriteCondition) error {
	s.calls++
	s.actor = a
	s.condition = c
	return s.err
}
func (s *deletionStub) DeleteMembership(_ context.Context, a domain.ProvisioningActor, _, _, _ string, c *domain.WriteCondition) error {
	s.calls++
	s.actor = a
	s.condition = c
	return s.err
}

func TestLeafDeleteTransport(t *testing.T) {
	stub := &deletionStub{}
	h := NewHandler(Options{AllowedClientURIs: []string{allowedURI}, Deletions: stub, BaseHostname: "reserved.test"})
	path := "/v1/tenants/" + provisionTenant + "/domains/delete.test"
	res := authorizedRequest(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { r.Header.Set("If-Match", "*"); h.ServeHTTP(w, r) }), "DELETE", path, "", "", allowedURI)
	if res.Code != 204 || res.Body.Len() != 0 || stub.calls != 1 || stub.actor.URI != allowedURI || stub.condition == nil || !stub.condition.Any {
		t.Fatalf("delete: %d %+v", res.Code, stub)
	}
	for _, tc := range []struct{ path, body string }{{path, "{}"}, {path + "?x=1", ""}, {"/v1/tenants/" + provisionTenant + "/domains/reserved.test", ""}} {
		if res := authorizedRequest(t, h, "DELETE", tc.path, tc.body, "", allowedURI); res.Code != 400 {
			t.Fatalf("invalid delete=%d", res.Code)
		}
	}
	if stub.calls != 1 {
		t.Fatal("invalid request reached store")
	}
	for _, tc := range []struct {
		err    error
		status int
	}{{domain.ErrLastOwner, 409}, {domain.ErrPreconditionFailed, 412}, {errors.New("private"), 500}} {
		stub.err = tc.err
		if res := authorizedRequest(t, h, "DELETE", path, "", "", allowedURI); res.Code != tc.status {
			t.Fatalf("mapping=%d", res.Code)
		}
	}
	if res := authorizedRequest(t, h, "DELETE", "/v1/tenants/"+provisionTenant, "", "", allowedURI); res.Code != 500 {
		t.Fatal("unconfigured parent lifecycle accepted")
	}
}
