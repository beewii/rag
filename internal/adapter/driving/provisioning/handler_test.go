package provisioning

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	authdomain "github.com/kvitrvn/go-saas/internal/core/auth/domain"
	tenantdomain "github.com/kvitrvn/go-saas/internal/core/tenancy/domain"
	tenancyservice "github.com/kvitrvn/go-saas/internal/core/tenancy/service"
)

const (
	provisionTenant       = "00000000-0000-0000-0000-000000000101"
	provisionOrganization = "00000000-0000-0000-0000-000000000102"
	provisionMember       = "00000000-0000-0000-0000-000000000103"
	allowedURI            = "spiffe://control.example/provisioner"
)

// fakeTenancyStore stands in for PostgreSQL only. The tests wire it behind the
// real tenancy service so representation validation is exercised for real
// rather than reimplemented in the adapter.
type fakeTenancyStore struct {
	provisioningActor tenantdomain.ProvisioningActor
	tenant            tenantdomain.Tenant
	domain            tenantdomain.TenantDomain
	organization      tenantdomain.Organization
	membership        tenantdomain.OrganizationMembership
	err               error
}

func (f *fakeTenancyStore) EnsureTenant(_ context.Context, actor tenantdomain.ProvisioningActor, item tenantdomain.Tenant, condition *tenantdomain.WriteCondition) (tenantdomain.Tenant, error) {
	f.provisioningActor = actor
	f.tenant = item
	return item, f.err
}
func (f *fakeTenancyStore) EnsureTenantDomain(_ context.Context, actor tenantdomain.ProvisioningActor, item tenantdomain.TenantDomain, condition *tenantdomain.WriteCondition) (tenantdomain.TenantDomain, error) {
	f.provisioningActor = actor
	f.domain = item
	return item, f.err
}
func (f *fakeTenancyStore) EnsureOrganization(_ context.Context, actor tenantdomain.ProvisioningActor, item tenantdomain.Organization, condition *tenantdomain.WriteCondition) (tenantdomain.Organization, error) {
	f.provisioningActor = actor
	f.organization = item
	return item, f.err
}
func (f *fakeTenancyStore) EnsureOrganizationMembership(_ context.Context, actor tenantdomain.ProvisioningActor, item tenantdomain.OrganizationMembership, condition *tenantdomain.WriteCondition) (tenantdomain.OrganizationMembership, error) {
	f.provisioningActor = actor
	f.membership = item
	return item, f.err
}
func (f *fakeTenancyStore) ResolveActiveTenantByHostname(context.Context, string) (tenantdomain.Tenant, error) {
	return tenantdomain.Tenant{}, tenantdomain.ErrNotFound
}
func (f *fakeTenancyStore) ListAccessibleOrganizations(context.Context, string, string) ([]tenantdomain.Organization, error) {
	return nil, nil
}
func (f *fakeTenancyStore) ResolveAccessibleOrganization(context.Context, string, string, string) (tenantdomain.OrganizationAccess, error) {
	return tenantdomain.OrganizationAccess{}, tenantdomain.ErrNotFound
}

// The control plane never reaches the tenant console, so these exist only to
// satisfy the port.
func (f *fakeTenancyStore) ResolveTenantOrganization(context.Context, string, string) (tenantdomain.Organization, error) {
	return tenantdomain.Organization{}, tenantdomain.ErrNotFound
}
func (f *fakeTenancyStore) ListTenantOrganizations(context.Context, string) ([]tenantdomain.Organization, error) {
	return nil, nil
}
func (f *fakeTenancyStore) ListTenantAccounts(context.Context, string) ([]tenantdomain.Account, error) {
	return nil, nil
}
func (f *fakeTenancyStore) ListOrganizationMembers(context.Context, string, string) ([]tenantdomain.OrganizationMember, error) {
	return nil, nil
}
func (f *fakeTenancyStore) ListEvents(context.Context, string, int) ([]tenantdomain.Event, error) {
	return nil, nil
}
func (f *fakeTenancyStore) CreateOrganization(_ context.Context, _ tenantdomain.Actor, item tenantdomain.Organization) (tenantdomain.Organization, error) {
	return item, f.err
}
func (f *fakeTenancyStore) SetOrganizationStatus(context.Context, tenantdomain.Actor, string, tenantdomain.Status) (tenantdomain.Organization, error) {
	return tenantdomain.Organization{}, tenantdomain.ErrNotFound
}
func (f *fakeTenancyStore) SetOrganizationMembership(_ context.Context, _ tenantdomain.Actor, change tenantdomain.MembershipChange) (tenantdomain.OrganizationMembership, error) {
	return change.Membership, f.err
}
func (f *fakeTenancyStore) SetAccountStatus(context.Context, tenantdomain.Actor, string, tenantdomain.Status) (tenantdomain.Account, error) {
	return tenantdomain.Account{}, tenantdomain.ErrNotFound
}
func (f *fakeTenancyStore) SetAccountTenantRole(context.Context, tenantdomain.Actor, string, tenantdomain.TenantRole) (tenantdomain.Account, error) {
	return tenantdomain.Account{}, tenantdomain.ErrNotFound
}

type fakeMembers struct {
	actor authdomain.ProvisioningActor
	user  authdomain.User
	err   error
}

func (f *fakeMembers) EnsureUser(_ context.Context, actor authdomain.ProvisioningActor, account authdomain.AccountProvisioning, condition *authdomain.WriteCondition) (authdomain.User, error) {
	f.actor = actor
	f.user = authdomain.User{
		ProvisionedIdentity: account.Identity,
		ID:                  account.UserID,
		TenantID:            account.TenantID,
		Email:               strings.ToLower(strings.TrimSpace(account.Email)),
		DisplayName:         strings.TrimSpace(account.DisplayName),
		TenantRole:          account.TenantRole,
		Disabled:            account.Status == authdomain.AccountSuspended,
	}
	return f.user, f.err
}

type ready struct{ err error }

func (r ready) Ping(context.Context) error { return r.err }

func provisioningHandler(store *fakeTenancyStore, members *fakeMembers) http.Handler {
	return NewHandler(Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Readiness: ready{}, Tenancy: tenancyservice.New(store), Members: members, BaseHostname: "app.localhost", AllowedClientURIs: []string{allowedURI}})
}
func authorizedRequest(t *testing.T, handler http.Handler, method, path, body, contentType string, uris ...string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	request.Header.Set("Content-Type", contentType)
	certificate := &x509.Certificate{}
	for _, value := range uris {
		parsed, err := url.Parse(value)
		if err != nil {
			t.Fatal(err)
		}
		certificate.URIs = append(certificate.URIs, parsed)
	}
	request.TLS = &tls.ConnectionState{PeerCertificates: []*x509.Certificate{certificate}}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func TestProvisioningRepresentationsReturnNormalizedJSON(t *testing.T) {
	tenancy, members := &fakeTenancyStore{}, &fakeMembers{}
	handler := provisioningHandler(tenancy, members)
	tests := []struct{ name, path, body, contains string }{
		{name: "tenant", path: "/v1/tenants/" + provisionTenant, body: `{"slug":"demo","name":"Demo","status":"active"}`, contains: `"slug":"demo"`},
		{name: "domain", path: "/v1/tenants/" + provisionTenant + "/domains/demo.localhost", body: `{"status":"active"}`, contains: `"status":"active"`},
		{name: "organization", path: "/v1/tenants/" + provisionTenant + "/organizations/" + provisionOrganization, body: `{"slug":"main","name":"Main","status":"active"}`, contains: `"slug":"main"`},
		{name: "member", path: "/v1/tenants/" + provisionTenant + "/members/" + provisionMember, body: `{"email":"Ada@Example.com","display_name":"Ada","tenant_role":"owner","status":"active"}`, contains: `"email":"ada@example.com"`},
		{name: "member role", path: "/v1/tenants/" + provisionTenant + "/members/" + provisionMember, body: `{"email":"ada@example.com","tenant_role":"owner","status":"active"}`, contains: `"tenant_role":"owner"`},
		{name: "membership", path: "/v1/tenants/" + provisionTenant + "/organizations/" + provisionOrganization + "/members/" + provisionMember, body: `{"role":"admin","status":"active"}`, contains: `"role":"admin"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			response := authorizedRequest(t, handler, http.MethodPut, tt.path, tt.body, "application/json", allowedURI)
			if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), tt.contains) {
				t.Fatalf("status=%d body=%s", response.Code, response.Body)
			}

			actor := tenancy.provisioningActor
			if tt.name == "member" || tt.name == "member role" {
				actor = tenantdomain.ProvisioningActor(members.actor)
			}
			if actor.URI != allowedURI || actor.RequestID != response.Header().Get("X-Request-ID") {
				t.Fatalf("actor not propagated: %+v", actor)
			}
		})
	}
}

func TestProvisioningRejectsInvalidJSONAndMediaTypes(t *testing.T) {
	handler := provisioningHandler(&fakeTenancyStore{}, &fakeMembers{})
	path := "/v1/tenants/" + provisionTenant
	tests := []struct {
		name, body, contentType, code string
		status                        int
	}{{name: "media", body: `{}`, contentType: "text/plain", status: http.StatusUnsupportedMediaType, code: "unsupported_media_type"}, {name: "unknown", body: `{"slug":"demo","name":"Demo","status":"active","extra":true}`, contentType: "application/json", status: http.StatusBadRequest, code: "invalid_json"}, {name: "trailing", body: `{"slug":"demo","name":"Demo","status":"active"} {}`, contentType: "application/json", status: http.StatusBadRequest, code: "invalid_json"}}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			response := authorizedRequest(t, handler, http.MethodPut, path, tt.body, tt.contentType, allowedURI)
			if response.Code != tt.status || !strings.Contains(response.Body.String(), tt.code) {
				t.Fatalf("status=%d body=%s", response.Code, response.Body)
			}
		})
	}
}

func TestProvisioningRejectsInvalidIDsReservedHostsAndMapsDomainErrors(t *testing.T) {
	tenancy := &fakeTenancyStore{}
	handler := provisioningHandler(tenancy, &fakeMembers{})
	response := authorizedRequest(t, handler, http.MethodPut, "/v1/tenants/not-a-uuid", `{"slug":"demo","name":"Demo","status":"active"}`, "application/json", allowedURI)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("invalid ID status=%d", response.Code)
	}
	response = authorizedRequest(t, handler, http.MethodPut, "/v1/tenants/"+provisionTenant+"/domains/app.localhost", `{"status":"active"}`, "application/json", allowedURI)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("reserved host status=%d", response.Code)
	}
	// Roles are required, not defaulted: an idempotent PUT converges every
	// mutable field, so an omitted role would silently demote an owner.
	for name, body := range map[string]string{
		"missing tenant role": `{"email":"ada@example.com","status":"active"}`,
		"unknown tenant role": `{"email":"ada@example.com","tenant_role":"root","status":"active"}`,
	} {
		response = authorizedRequest(t, handler, http.MethodPut, "/v1/tenants/"+provisionTenant+"/members/"+provisionMember, body, "application/json", allowedURI)
		if response.Code != http.StatusBadRequest {
			t.Errorf("%s status=%d", name, response.Code)
		}
	}
	for name, body := range map[string]string{
		"missing organization role": `{"status":"active"}`,
		"unknown organization role": `{"role":"root","status":"active"}`,
	} {
		response = authorizedRequest(t, handler, http.MethodPut, "/v1/tenants/"+provisionTenant+"/organizations/"+provisionOrganization+"/members/"+provisionMember, body, "application/json", allowedURI)
		if response.Code != http.StatusBadRequest {
			t.Errorf("%s status=%d", name, response.Code)
		}
	}
	for _, tt := range []struct {
		err    error
		status int
	}{{tenantdomain.ErrNotFound, http.StatusNotFound}, {tenantdomain.ErrConflict, http.StatusConflict}, {errors.New("database"), http.StatusInternalServerError}} {
		tenancy.err = tt.err
		response = authorizedRequest(t, handler, http.MethodPut, "/v1/tenants/"+provisionTenant, `{"slug":"demo","name":"Demo","status":"active"}`, "application/json", allowedURI)
		if response.Code != tt.status {
			t.Errorf("error=%v status=%d", tt.err, response.Code)
		}
	}
}

func TestProvisioningRequiresExactlyOneAuthorizedURISAN(t *testing.T) {
	handler := provisioningHandler(&fakeTenancyStore{}, &fakeMembers{})
	for _, uris := range [][]string{nil, {"spiffe://other/workload"}, {allowedURI, "spiffe://other/workload"}} {
		response := authorizedRequest(t, handler, http.MethodGet, "/health/live", "", "", uris...)
		if response.Code != http.StatusForbidden {
			t.Errorf("URIs=%v status=%d", uris, response.Code)
		}
	}
	response := authorizedRequest(t, handler, http.MethodGet, "/health/live", "", "", allowedURI)
	if response.Code != http.StatusOK {
		t.Fatalf("authorized status=%d", response.Code)
	}
}

func TestProvisioningReadinessUsesItsOwnPool(t *testing.T) {
	uri, _ := url.Parse(allowedURI)
	request := httptest.NewRequest(http.MethodGet, "/health/ready", nil)
	request.TLS = &tls.ConnectionState{PeerCertificates: []*x509.Certificate{{URIs: []*url.URL{uri}}}}
	handler := NewHandler(Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Readiness: ready{err: errors.New("down")}, Tenancy: tenancyservice.New(&fakeTenancyStore{}), Members: &fakeMembers{}, AllowedClientURIs: []string{allowedURI}})
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("status=%d", response.Code)
	}
}

func TestProvisioningCertificateCannotImpersonateCLI(t *testing.T) {
	h := NewHandler(Options{AllowedClientURIs: []string{tenantdomain.ProvisioningCLIActor}})
	response := authorizedRequest(t, h, http.MethodGet, "/health/live", "", "", tenantdomain.ProvisioningCLIActor)
	if response.Code != http.StatusForbidden {
		t.Fatalf("reserved actor status=%d", response.Code)
	}
	cert, key, ca := writeServerPKI(t)
	cfg, err := LoadTLSConfig(cert, key, ca, []string{tenantdomain.ProvisioningCLIActor})
	if err != nil {
		t.Fatal(err)
	}
	uri, _ := url.Parse(tenantdomain.ProvisioningCLIActor)
	if err := cfg.VerifyConnection(tls.ConnectionState{PeerCertificates: []*x509.Certificate{{URIs: []*url.URL{uri}}}}); err == nil {
		t.Fatal("TLS accepted reserved CLI actor")
	}
}
