package httpadapter

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"

	tenantdomain "github.com/kvitrvn/go-saas/internal/core/tenancy/domain"
)

type accountCreatingResolver struct {
	tenancyResolver
	createAccount func(context.Context, tenantdomain.Actor, string, tenantdomain.TenantRole) (tenantdomain.Account, error)
}

func (r *accountCreatingResolver) CreateAccount(
	ctx context.Context,
	actor tenantdomain.Actor,
	email string,
	role tenantdomain.TenantRole,
) (tenantdomain.Account, error) {
	return r.createAccount(ctx, actor, email, role)
}

func TestTenantCacheDelegatesAccountCreation(t *testing.T) {
	serviceErr := errors.New("account creation failed")
	for _, tt := range []struct {
		name string
		err  error
	}{
		{name: "success"},
		{name: "service error", err: serviceErr},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			actor := tenantdomain.Actor{
				RequestID: "0123456789abcdef0123456789abcdef",
				TenantID:  httpTenantID, UserID: httpUserID, TenantRole: tenantdomain.TenantRoleOwner,
			}
			const email = "new@example.com"
			const role = tenantdomain.TenantRoleMember
			want := tenantdomain.Account{
				TenantID: httpTenantID, UserID: "00000000-0000-0000-0000-000000000999",
				Email: email, DisplayName: "New member", TenantRole: role, Status: tenantdomain.StatusActive,
			}
			calls := 0
			inner := &accountCreatingResolver{
				createAccount: func(gotCtx context.Context, gotActor tenantdomain.Actor, gotEmail string, gotRole tenantdomain.TenantRole) (tenantdomain.Account, error) {
					calls++
					if gotCtx != ctx || gotActor != actor || gotEmail != email || gotRole != role {
						t.Fatalf("context matches=%v actor=%+v email=%q role=%q", gotCtx == ctx, gotActor, gotEmail, gotRole)
					}
					return want, tt.err
				},
			}
			cache := newCachedTenancyResolver(inner, 5*time.Second)
			for range 2 {
				got, err := cache.CreateAccount(ctx, actor, email, role)
				if got != want || !errors.Is(err, tt.err) {
					t.Fatalf("account=%+v error=%v, want account=%+v error=%v", got, err, want, tt.err)
				}
			}
			if calls != 2 {
				t.Fatalf("creation calls=%d, want 2 uncached calls", calls)
			}
		})
	}
}

func TestTenantCacheAccountCreationWithoutCapability(t *testing.T) {
	cache := newCachedTenancyResolver(&fakeTenancy{}, 5*time.Second)
	account, err := cache.CreateAccount(t.Context(), tenantdomain.Actor{}, "new@example.com", tenantdomain.TenantRoleMember)
	if err == nil || err.Error() != "tenancy resolver does not support account creation" {
		t.Fatalf("error=%v, want an explicit unsupported-capability error", err)
	}
	if account != (tenantdomain.Account{}) {
		t.Fatalf("account=%+v, want no account", account)
	}
}

type countingResolver struct {
	fakeTenancy
	calls int
}

func (c *countingResolver) ResolveActiveTenantByHostname(ctx context.Context, hostname string) (tenantdomain.Tenant, error) {
	c.calls++
	return c.fakeTenancy.ResolveActiveTenantByHostname(ctx, hostname)
}

func newCountingCache(t *testing.T, ttl time.Duration) (*countingResolver, *cachedTenancyResolver, *time.Time) {
	t.Helper()
	inner := &countingResolver{fakeTenancy: fakeTenancy{tenants: map[string]tenantdomain.Tenant{
		"demo.localhost": {ID: httpTenantID, Slug: "demo", Name: "Demo"},
	}}}
	now := time.Unix(1700000000, 0)
	cache := newCachedTenancyResolver(inner, ttl)
	cache.now = func() time.Time { return now }
	return inner, cache, &now
}

func TestTenantCacheServesKnownAndUnknownHostnamesFromMemory(t *testing.T) {
	inner, cache, _ := newCountingCache(t, time.Second)
	for range 3 {
		tenant, err := cache.ResolveActiveTenantByHostname(context.Background(), "demo.localhost")
		if err != nil || tenant.ID != httpTenantID {
			t.Fatalf("tenant=%+v error=%v", tenant, err)
		}
	}
	for range 3 {
		if _, err := cache.ResolveActiveTenantByHostname(context.Background(), "unknown.localhost"); !errors.Is(err, tenantdomain.ErrNotFound) {
			t.Fatalf("error=%v", err)
		}
	}
	if inner.calls != 2 {
		t.Fatalf("calls=%d, want one per hostname", inner.calls)
	}
}

func TestTenantCacheExpiresEntries(t *testing.T) {
	inner, cache, now := newCountingCache(t, time.Second)
	if _, err := cache.ResolveActiveTenantByHostname(context.Background(), "demo.localhost"); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(2 * time.Second)
	if _, err := cache.ResolveActiveTenantByHostname(context.Background(), "demo.localhost"); err != nil {
		t.Fatal(err)
	}
	if inner.calls != 2 {
		t.Fatalf("calls=%d, want a second lookup after expiry", inner.calls)
	}
}

// A caller varying the Host header must not grow the cache without bound.
func TestTenantCacheStaysBounded(t *testing.T) {
	_, cache, _ := newCountingCache(t, time.Minute)
	for i := range tenantCacheMaxEntries * 2 {
		hostname := "host" + strconv.Itoa(i) + ".localhost"
		if _, err := cache.ResolveActiveTenantByHostname(context.Background(), hostname); !errors.Is(err, tenantdomain.ErrNotFound) {
			t.Fatalf("error=%v", err)
		}
	}
	if len(cache.entries) > tenantCacheMaxEntries {
		t.Fatalf("entries=%d", len(cache.entries))
	}
}

// Suspending a tenant must take effect within the configured window rather
// than surviving in the cache indefinitely.
func TestTenantCacheReleasesSuspendedTenantAfterTTL(t *testing.T) {
	inner, cache, now := newCountingCache(t, time.Second)
	if _, err := cache.ResolveActiveTenantByHostname(context.Background(), "demo.localhost"); err != nil {
		t.Fatal(err)
	}
	delete(inner.fakeTenancy.tenants, "demo.localhost")
	if _, err := cache.ResolveActiveTenantByHostname(context.Background(), "demo.localhost"); err != nil {
		t.Fatalf("cached entry should still serve inside the window: %v", err)
	}
	*now = now.Add(2 * time.Second)
	if _, err := cache.ResolveActiveTenantByHostname(context.Background(), "demo.localhost"); !errors.Is(err, tenantdomain.ErrNotFound) {
		t.Fatalf("error=%v", err)
	}
}
