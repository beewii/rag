package persistence

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	authdomain "github.com/kvitrvn/go-saas/internal/core/auth/domain"
	tenantdomain "github.com/kvitrvn/go-saas/internal/core/tenancy/domain"
)

const testTenantID = "00000000-0000-0000-0000-000000000101"

func unreachablePool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool, err := pgxpool.New(context.Background(), "postgres://go_saas:go_saas@127.0.0.1:1/go_saas?sslmode=disable")
	if err != nil {
		t.Fatalf("create pool: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func TestStoresWrapPostgreSQLFailures(t *testing.T) {
	pool := unreachablePool(t)
	now := time.Now()
	tests := []struct {
		name string
		call func() error
	}{
		{name: "user by identity", call: func() error {
			_, err := NewUserStore(pool).UserByExternalIdentity(context.Background(), testTenantID, "issuer", "subject")
			return err
		}},
		{name: "user by email", call: func() error {
			_, err := NewUserStore(pool).UserByEmail(context.Background(), testTenantID, "ada@example.com")
			return err
		}},
		{name: "ensure user", call: func() error {
			_, err := NewUserStore(pool).EnsureUser(context.Background(), authdomain.ProvisioningActor{URI: "spiffe://control.example/provisioner", RequestID: "0123456789abcdef0123456789abcdef"}, authdomain.AccountProvisioning{
				TenantID:    testTenantID,
				UserID:      "00000000-0000-0000-0000-000000000103",
				Email:       "ada@example.com",
				DisplayName: "Ada",
				TenantRole:  "member",
				Status:      authdomain.AccountActive,
			}, nil)
			return err
		}},
		{name: "link identity", call: func() error {
			return NewUserStore(pool).LinkExternalIdentity(context.Background(), testTenantID, "user", "issuer", "subject", now)
		}},
		{name: "record sign in", call: func() error {
			return NewUserStore(pool).RecordSignIn(context.Background(), testTenantID, "user", "issuer", "subject", now)
		}},
		{name: "rotate session", call: func() error {
			return NewSessionStore(pool).Rotate(context.Background(), testTenantID, "user", "oidc", []byte("hash"), nil, now, now.Add(time.Hour))
		}},
		{name: "resolve session", call: func() error {
			_, err := NewSessionStore(pool).IdentityByTokenHash(context.Background(), testTenantID, []byte("hash"), now)
			return err
		}},
		{name: "delete session", call: func() error {
			_, err := NewSessionStore(pool).Delete(context.Background(), testTenantID, []byte("hash"))
			return err
		}},
		{name: "create auth start", call: func() error {
			return NewAuthRequestStore(pool).CreateStart(context.Background(), testTenantID, "demo.localhost", []byte("start"), []byte("binding"), "oidc", now)
		}},
		{name: "continue auth", call: func() error {
			_, err := NewAuthRequestStore(pool).Continue(context.Background(), testTenantID, []byte("start"), []byte("state"), []byte("central"), "nonce", "verifier", now)
			return err
		}},
		{name: "consume auth", call: func() error {
			_, err := NewAuthRequestStore(pool).ConsumeProvider(context.Background(), testTenantID, []byte("state"), []byte("central"), now)
			return err
		}},
		{name: "create handoff", call: func() error {
			return NewHandoffStore(pool).Create(context.Background(), testTenantID, "demo.localhost", "user", "oidc", []byte("token"), []byte("binding"), now.Add(time.Minute), now)
		}},
		{name: "consume handoff", call: func() error {
			err := NewHandoffStore(pool).Complete(context.Background(), authdomain.HandoffCompletion{TenantID: testTenantID, Hostname: "demo.localhost", CodeHash: []byte("token"), BindingHash: []byte("binding"), Now: now})
			return err
		}},
		{name: "ensure tenant", call: func() error {
			_, err := NewTenancyStore(pool).EnsureTenant(context.Background(), tenantdomain.ProvisioningActor{URI: "spiffe://control.example/provisioner", RequestID: "0123456789abcdef0123456789abcdef"}, tenantdomain.Tenant{ID: testTenantID, Slug: "demo", Name: "Demo", Status: tenantdomain.StatusActive}, nil)
			return err
		}},
		{name: "resolve hostname", call: func() error {
			_, err := NewTenancyStore(pool).ResolveActiveTenantByHostname(context.Background(), "demo.localhost")
			return err
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.call()
			if err == nil {
				t.Fatal("error=nil")
			}
			if errors.Is(err, authdomain.ErrNotFound) || errors.Is(err, tenantdomain.ErrNotFound) {
				t.Fatalf("connection failure masqueraded as not found: %v", err)
			}
		})
	}
}
