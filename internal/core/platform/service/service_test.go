package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/beewii/rag/internal/core/platform/domain"
)

const platformPrincipal = "00000000-0000-0000-0000-000000000001"

type platformStore struct {
	creates   int
	input     domain.CreateTenant
	err       error
	calls     []string
	retention time.Duration
	limit     int64
}

func (s *platformStore) ListTenants(context.Context) ([]domain.Tenant, error) { return nil, s.err }
func (s *platformStore) CreateTenant(_ context.Context, _ domain.Actor, input domain.CreateTenant) (domain.Tenant, error) {
	s.creates++
	s.input = input
	return domain.Tenant{ID: "tenant"}, s.err
}
func (s *platformStore) SetTenantStatus(context.Context, domain.Actor, string, domain.Status) error {
	return s.err
}
func (s *platformStore) SetDomainStatus(context.Context, domain.Actor, string, string, domain.Status) error {
	return s.err
}
func (s *platformStore) ScheduleTenantDeletion(_ context.Context, _ domain.Actor, tenantID string, retention time.Duration) error {
	s.calls, s.retention = append(s.calls, "schedule:"+tenantID), retention
	return s.err
}
func (s *platformStore) CancelTenantDeletion(_ context.Context, _ domain.Actor, tenantID string) error {
	s.calls = append(s.calls, "cancel:"+tenantID)
	return s.err
}
func (s *platformStore) SetTenantLimits(_ context.Context, _ domain.Actor, tenantID string, limit int64) error {
	s.calls, s.limit = append(s.calls, "limits:"+tenantID), limit
	return s.err
}

const (
	platformTenant = "00000000-0000-0000-0000-0000000000aa"
	requestID      = "0123456789abcdef0123456789abcdef"
)

func TestPlatformRequiresCurrentOpaquePermission(t *testing.T) {
	service := New(&platformStore{}, "", 0)
	for _, actor := range []domain.Actor{{PrincipalID: platformPrincipal}, {PrincipalID: platformPrincipal, PlatformRole: "owner"}} {
		if _, err := service.ListTenants(context.Background(), actor); !errors.Is(err, domain.ErrForbidden) {
			t.Fatalf("actor=%+v error=%v", actor, err)
		}
	}
}

func TestCreateTenantNormalizesInput(t *testing.T) {
	store := &platformStore{}
	service := New(store, "", 0)
	actor := domain.Actor{PrincipalID: platformPrincipal, PlatformRole: "admin:platform"}
	_, err := service.CreateTenant(context.Background(), actor, domain.CreateTenant{Slug: " Demo ", Name: " Demo tenant ", Domain: "DEMO.Localhost", OwnerEmail: "OWNER@EXAMPLE.COM"})
	if err != nil {
		t.Fatal(err)
	}
	if store.input.Slug != "demo" || store.input.Domain != "demo.localhost" || store.input.OwnerEmail != "owner@example.com" {
		t.Fatalf("input=%+v", store.input)
	}
}

func TestCreateTenantRejectsSharedApplicationHostname(t *testing.T) {
	store := &platformStore{}
	service := New(store, "app.example.com", 0)
	actor := domain.Actor{PrincipalID: platformPrincipal, PlatformRole: "admin:platform"}
	_, err := service.CreateTenant(context.Background(), actor, domain.CreateTenant{Slug: "demo", Name: "Demo tenant", Domain: "APP.EXAMPLE.COM", OwnerEmail: "owner@example.com"})
	var validation *domain.ValidationError
	if !errors.As(err, &validation) || validation.Field != "domain" {
		t.Fatalf("error=%v", err)
	}
	if store.creates != 0 {
		t.Fatalf("store creates=%d", store.creates)
	}
}

func TestPluginActorIsAuthorizedByURI(t *testing.T) {
	for _, test := range []struct {
		name  string
		actor domain.Actor
		ok    bool
	}{
		{"plugin", domain.PluginActor("billing", requestID), true},
		{"hyphenated plugin", domain.PluginActor("my-billing", requestID), true},
		{"no request ID", domain.PluginActor("billing", ""), false},
		{"upper-case request ID", domain.PluginActor("billing", "0123456789ABCDEF0123456789ABCDEF"), false},
		{"invalid name", domain.PluginActor("Billing", requestID), false},
		{"other URI", domain.Actor{URI: "urn:rag:actor:erased", RequestID: requestID}, false},
		{"plugin with a principal", domain.Actor{URI: "urn:rag:actor:plugin:billing", PrincipalID: platformPrincipal, RequestID: requestID}, false},
		{"plugin with a platform role", domain.Actor{URI: "urn:rag:actor:plugin:billing", PlatformRole: "admin:platform", RequestID: requestID}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := domain.Authorize(test.actor); (err == nil) != test.ok {
				t.Fatalf("error=%v", err)
			}
		})
	}
}

func TestPluginCommandsReachTheStore(t *testing.T) {
	store := &platformStore{}
	service := New(store, "", time.Hour)
	actor := domain.PluginActor("billing", requestID)
	if err := service.ScheduleTenantDeletion(context.Background(), actor, platformTenant); err != nil {
		t.Fatal(err)
	}
	if err := service.CancelTenantDeletion(context.Background(), actor, platformTenant); err != nil {
		t.Fatal(err)
	}
	if err := service.SetTenantLimits(context.Background(), actor, platformTenant, 4294967295); err != nil {
		t.Fatal(err)
	}
	want := []string{"schedule:" + platformTenant, "cancel:" + platformTenant, "limits:" + platformTenant}
	if len(store.calls) != len(want) || store.calls[0] != want[0] || store.calls[1] != want[1] || store.calls[2] != want[2] {
		t.Fatalf("calls=%v", store.calls)
	}
	if store.retention != time.Hour || store.limit != 4294967295 {
		t.Fatalf("retention=%v limit=%d", store.retention, store.limit)
	}
}

func TestPluginCommandsRefuseOtherActorsAndInput(t *testing.T) {
	store := &platformStore{}
	service := New(store, "", time.Hour)
	administrator := domain.Actor{PrincipalID: platformPrincipal, PlatformRole: "admin:platform"}
	if err := service.SetTenantLimits(context.Background(), administrator, platformTenant, 1); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("administrator error=%v", err)
	}
	var validation *domain.ValidationError
	if err := service.CancelTenantDeletion(context.Background(), domain.PluginActor("billing", requestID), "TENANT"); !errors.As(err, &validation) {
		t.Fatalf("invalid tenant error=%v", err)
	}
	if err := New(store, "", 0).ScheduleTenantDeletion(context.Background(), domain.PluginActor("billing", requestID), platformTenant); err == nil {
		t.Fatal("schedule without retention succeeded")
	}
	if len(store.calls) != 0 {
		t.Fatalf("calls=%v", store.calls)
	}
}
