package provisioning

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/kvitrvn/go-saas/internal/core/tenancy/domain"
	"github.com/kvitrvn/go-saas/internal/core/tenancy/service"
)

type lifecycleStub struct {
	calls int
	err   error
}

func (s *lifecycleStub) ReadDeletion(context.Context, string, string, string) (service.Deletion, error) {
	s.calls++
	return service.Deletion{DeletedAt: time.Unix(1, 0)}, s.err
}
func (s *lifecycleStub) ScheduleDeletion(context.Context, domain.ProvisioningActor, string, string, string, *domain.WriteCondition) (service.Deletion, error) {
	return s.ReadDeletion(context.Background(), "", "", "")
}
func (s *lifecycleStub) ConfirmExport(context.Context, domain.ProvisioningActor, string, string, string, *domain.WriteCondition, string) (service.Deletion, error) {
	return s.ReadDeletion(context.Background(), "", "", "")
}
func TestLifecycleRoutesRetainOwnershipAndInputGuards(t *testing.T) {
	stub := &lifecycleStub{}
	h := NewHandler(Options{AllowedClientURIs: []string{allowedURI}, Lifecycle: stub})
	path := "/v1/tenants/" + provisionTenant
	for _, tc := range []struct {
		method, path, body, condition string
		status                        int
	}{
		{"DELETE", path, "", "", 202}, {"GET", path + "/deletion", "", "", 200},
		{"DELETE", path, "{}", "", 400}, {"DELETE", path + "?unexpected=1", "", "", 400},
		{"POST", path + "/purge-confirmation", `{"export_sha256":"` + strings.Repeat("a", 64) + `"}`, "", 428},
		{"POST", path + "/purge-confirmation", `{}`, "*", 428},
		{"POST", path + "/purge-confirmation", `{"export_sha256":"` + strings.Repeat("a", 64) + `"}`, `W/"u-1000000"`, 200},
	} {
		wrapper := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.Header.Set("Content-Type", "application/json")
			if tc.condition != "" {
				r.Header.Set("If-Match", tc.condition)
			}
			h.ServeHTTP(w, r)
		})
		res := authorizedRequest(t, wrapper, tc.method, tc.path, tc.body, "", allowedURI)
		if res.Code != tc.status || res.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s %s: %d %s", tc.method, tc.path, res.Code, res.Body)
		}
	}
	local := NewHandler(Options{AllowedClientURIs: []string{allowedURI}, Lifecycle: stub, Ownership: map[string]string{"tenant": "local"}})
	for _, method := range []string{"DELETE", "POST"} {
		target := path
		if method == "POST" {
			target += "/purge-confirmation"
		}
		before := stub.calls
		res := authorizedRequest(t, local, method, target, "invalid JSON", "", allowedURI)
		if res.Code != 409 || stub.calls != before {
			t.Fatal("local ownership bypass")
		}
	}
	for _, tc := range []struct {
		err    error
		status int
	}{{domain.ErrLastOwner, 409}, {domain.ErrPreconditionFailed, 412}, {domain.ErrDeleted, 410}, {domain.ErrNotFound, 404}, {errors.New("database error"), 500}} {
		stub.err = tc.err
		res := authorizedRequest(t, h, "DELETE", path, "", "", allowedURI)
		if res.Code != tc.status {
			t.Fatal("lifecycle error mapping", res.Code)
		}
	}
}
