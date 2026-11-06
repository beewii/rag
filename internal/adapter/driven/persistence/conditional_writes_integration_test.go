//go:build integration

package persistence

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	authdomain "github.com/kvitrvn/go-saas/internal/core/auth/domain"
	"github.com/kvitrvn/go-saas/internal/core/tenancy/domain"
)

func TestConditionalProvisioningWrites(t *testing.T) {
	f := newPlatformStoreFixture(t)
	pool := journalPool(t, f, "go_saas_provisioner")
	tenants, users := NewTenancyStore(pool), NewUserStore(pool)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	const tenantID = "91000000-0000-0000-0000-000000000001"
	const orgID = "91000000-0000-0000-0000-000000000002"
	const memberID = "91000000-0000-0000-0000-000000000003"
	cases := []struct {
		name  string
		write func(*domain.WriteCondition, int) (time.Time, error)
	}{
		{"tenant", func(c *domain.WriteCondition, n int) (time.Time, error) {
			v, e := tenants.EnsureTenant(ctx, journalActor, domain.Tenant{ID: tenantID, Slug: "conditional", Name: fmt.Sprintf("Tenant %d", n), Status: domain.StatusActive}, c)
			return v.UpdatedAt, e
		}},
		{"domain", func(c *domain.WriteCondition, n int) (time.Time, error) {
			status := domain.StatusActive
			if n > 0 {
				status = domain.StatusSuspended
			}
			v, e := tenants.EnsureTenantDomain(ctx, journalActor, domain.TenantDomain{TenantID: tenantID, Hostname: "conditional.example.test", Status: status}, c)
			return v.UpdatedAt, e
		}},
		{"organization", func(c *domain.WriteCondition, n int) (time.Time, error) {
			v, e := tenants.EnsureOrganization(ctx, journalActor, domain.Organization{TenantID: tenantID, ID: orgID, Slug: "conditional", Name: fmt.Sprintf("Org %d", n), Status: domain.StatusActive}, c)
			return v.UpdatedAt, e
		}},
		{"member", func(c *domain.WriteCondition, n int) (time.Time, error) {
			v, e := users.EnsureUser(ctx, authdomain.ProvisioningActor(journalActor), authdomain.AccountProvisioning{TenantID: tenantID, UserID: memberID, Email: "conditional@example.test", DisplayName: fmt.Sprintf("Member %d", n), TenantRole: "member", Status: authdomain.AccountActive}, (*authdomain.WriteCondition)(c))
			return v.UpdatedAt, e
		}},
		{"membership", func(c *domain.WriteCondition, n int) (time.Time, error) {
			role := domain.OrganizationRoleMember
			if n > 0 {
				role = domain.OrganizationRoleAdmin
			}
			v, e := tenants.EnsureOrganizationMembership(ctx, journalActor, domain.OrganizationMembership{TenantID: tenantID, OrganizationID: orgID, UserID: memberID, Role: role, Status: domain.StatusActive}, c)
			return v.UpdatedAt, e
		}},
	}
	failed := func(err error) bool {
		return errors.Is(err, domain.ErrPreconditionFailed) || errors.Is(err, authdomain.ErrPreconditionFailed)
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := tc.write(&domain.WriteCondition{Any: true}, 0); !failed(err) {
				t.Fatalf("missing conditional create=%v", err)
			}
			version, err := tc.write(nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			condition := &domain.WriteCondition{UpdatedAtMicros: []int64{version.UnixMicro()}}
			if next, err := tc.write(condition, 0); err != nil || !next.Equal(version) {
				t.Fatalf("matching no-op=%v %v", next, err)
			}
			if _, err := tc.write(&domain.WriteCondition{}, 0); !failed(err) {
				t.Fatalf("stale no-op=%v", err)
			}
			if next, err := tc.write(&domain.WriteCondition{Any: true}, 0); err != nil || !next.Equal(version) {
				t.Fatalf("wildcard no-op=%v %v", next, err)
			}
			type result struct {
				version time.Time
				err     error
			}
			results := make(chan result, 2)
			start := make(chan struct{})
			for i := 1; i <= 2; i++ {
				go func() { <-start; v, e := tc.write(condition, i); results <- result{v, e} }()
			}
			close(start)
			successes, rejections := 0, 0
			for range 2 {
				r := <-results
				if r.err == nil {
					successes++
				} else if failed(r.err) {
					rejections++
				} else {
					t.Fatal(r.err)
				}
			}
			if successes != 1 || rejections != 1 {
				t.Fatalf("competing writes successes=%d stale=%d", successes, rejections)
			}
		})
	}
	var facts int
	if err := f.owner.QueryRow(`SELECT count(*) FROM change_publication`).Scan(&facts); err != nil || facts != 10 {
		t.Fatalf("only creates and winning updates should publish: %d %v", facts, err)
	}
	// A foreign resource never becomes writable through a matching validator.
	other := "91000000-0000-0000-0000-000000000004"
	if _, err := tenants.EnsureTenant(ctx, journalActor, domain.Tenant{ID: other, Slug: "other", Name: "Other", Status: domain.StatusActive}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := tenants.EnsureOrganization(ctx, journalActor, domain.Organization{TenantID: other, ID: orgID, Slug: "other", Name: "Other", Status: domain.StatusActive}, &domain.WriteCondition{Any: true}); !failed(err) {
		t.Fatalf("foreign precondition=%v", err)
	}
	// Matching conditions do not bypass owner protection.
	owner, err := users.EnsureUser(ctx, authdomain.ProvisioningActor(journalActor), authdomain.AccountProvisioning{TenantID: tenantID, UserID: memberID, Email: "conditional@example.test", TenantRole: "owner", Status: authdomain.AccountActive}, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = users.EnsureUser(ctx, authdomain.ProvisioningActor(journalActor), authdomain.AccountProvisioning{TenantID: tenantID, UserID: memberID, Email: "conditional@example.test", TenantRole: "member", Status: authdomain.AccountActive}, &authdomain.WriteCondition{UpdatedAtMicros: []int64{owner.UpdatedAt.UnixMicro()}})
	if !errors.Is(err, domain.ErrLastOwner) {
		t.Fatalf("last owner bypassed: %v", err)
	}
}
