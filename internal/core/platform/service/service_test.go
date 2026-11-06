package service

import (
	"context"
	"errors"
	"testing"

	"github.com/kvitrvn/go-saas/internal/core/platform/domain"
)

const platformPrincipal = "00000000-0000-0000-0000-000000000001"

type platformStore struct {
	creates int
	input   domain.CreateTenant
	err     error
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

func TestPlatformRequiresCurrentOpaquePermission(t *testing.T) {
	service := New(&platformStore{})
	for _, actor := range []domain.Actor{{PrincipalID: platformPrincipal}, {PrincipalID: platformPrincipal, PlatformRole: "owner"}} {
		if _, err := service.ListTenants(context.Background(), actor); !errors.Is(err, domain.ErrForbidden) {
			t.Fatalf("actor=%+v error=%v", actor, err)
		}
	}
}

func TestCreateTenantNormalizesInput(t *testing.T) {
	store := &platformStore{}
	service := New(store)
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
	service := New(store, "app.example.com")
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
