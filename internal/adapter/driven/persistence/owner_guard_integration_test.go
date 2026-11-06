//go:build integration

package persistence

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"testing"
	"time"

	authdomain "github.com/kvitrvn/go-saas/internal/core/auth/domain"
	tenantdomain "github.com/kvitrvn/go-saas/internal/core/tenancy/domain"
)

func TestOwnerGuardsSerializeProvisioningAndConsole(t *testing.T) {
	fixture := newPlatformStoreFixture(t)
	connection := func(role string) string {
		parsed, err := url.Parse(roleDatabaseURL(t, fixture.databaseURL, role, role))
		if err != nil {
			t.Fatal(err)
		}
		query := parsed.Query()
		query.Set("application_name", "owner-guard-test")
		// The guard must not inherit a transaction-wide connection snapshot.
		query.Set("default_transaction_isolation", "serializable")
		parsed.RawQuery = query.Encode()
		return parsed.String()
	}
	provision, err := Open(t.Context(), connection("go_saas_provisioner"), 2)
	if err != nil {
		t.Fatal(err)
	}
	defer provision.Close()
	app, err := Open(t.Context(), connection("go_saas_app"), 2)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	tenants, users, console := NewTenancyStore(provision), NewUserStore(provision), NewTenancyStore(app)
	sequence := 0
	for _, scope := range []string{"tenant", "organization"} {
		for _, writers := range []string{"provisioning", "console", "mixed"} {
			for _, mode := range []string{"demote", "suspend", "mixed"} {
				t.Run(scope+"/"+writers+"/"+mode, func(t *testing.T) {
					ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
					defer cancel()
					sequence++
					id := func(n int) string { return fmt.Sprintf("00000000-0000-0000-0000-%012d", sequence*10+n) }
					tenantID, orgID := id(0), id(1)
					accountIDs := []string{id(2), id(3)}
					tenant := tenantdomain.Tenant{ID: tenantID, Slug: fmt.Sprintf("owners-%d", sequence), Name: "Fixture", Status: tenantdomain.StatusActive}
					organization := tenantdomain.Organization{ID: orgID, TenantID: tenantID, Slug: "workspace", Name: "Fixture", Status: tenantdomain.StatusActive}
					if _, err := tenants.EnsureTenant(ctx, tenantdomain.ProvisioningActor{URI: "spiffe://control.example/provisioner", RequestID: "0123456789abcdef0123456789abcdef"}, tenant, nil); err != nil {
						t.Fatal(err)
					}
					if _, err := tenants.EnsureOrganization(ctx, tenantdomain.ProvisioningActor{URI: "spiffe://control.example/provisioner", RequestID: "0123456789abcdef0123456789abcdef"}, organization, nil); err != nil {
						t.Fatal(err)
					}
					for i, userID := range accountIDs {
						if _, err := users.EnsureUser(ctx, authdomain.ProvisioningActor{URI: "spiffe://control.example/provisioner", RequestID: "0123456789abcdef0123456789abcdef"}, authdomain.AccountProvisioning{TenantID: tenantID, UserID: userID, Email: fmt.Sprintf("member%d@example.test", i), TenantRole: "member", Status: authdomain.AccountActive}, nil); err != nil {
							t.Fatal(err)
						}
						if _, err := tenants.EnsureOrganizationMembership(ctx, tenantdomain.ProvisioningActor{URI: "spiffe://control.example/provisioner", RequestID: "0123456789abcdef0123456789abcdef"}, tenantdomain.OrganizationMembership{TenantID: tenantID, OrganizationID: orgID, UserID: userID, Role: tenantdomain.OrganizationRoleMember, Status: tenantdomain.StatusActive}, nil); err != nil {
							t.Fatal(err)
						}
					}
					if scope == "organization" {
						other := organization
						other.ID, other.Slug = id(4), "other"
						if _, err := tenants.EnsureOrganization(ctx, tenantdomain.ProvisioningActor{URI: "spiffe://control.example/provisioner", RequestID: "0123456789abcdef0123456789abcdef"}, other, nil); err != nil {
							t.Fatal(err)
						}
						if _, err := tenants.EnsureOrganizationMembership(ctx, tenantdomain.ProvisioningActor{URI: "spiffe://control.example/provisioner", RequestID: "0123456789abcdef0123456789abcdef"}, tenantdomain.OrganizationMembership{TenantID: tenantID, OrganizationID: other.ID, UserID: accountIDs[0], Role: tenantdomain.OrganizationRoleOwner, Status: tenantdomain.StatusActive}, nil); err != nil {
							t.Fatal(err)
						}
					}
					write := func(i int, role, status, writer string) error {
						if scope == "tenant" {
							if writer == "provisioning" {
								_, err := users.EnsureUser(ctx, authdomain.ProvisioningActor{URI: "spiffe://control.example/provisioner", RequestID: "0123456789abcdef0123456789abcdef"}, authdomain.AccountProvisioning{TenantID: tenantID, UserID: accountIDs[i], Email: fmt.Sprintf("member%d@example.test", i), DisplayName: role + " " + status, TenantRole: role, Status: authdomain.AccountStatus(status)}, nil)
								return err
							}
							actor := tenantdomain.Actor{TenantID: tenantID, UserID: accountIDs[i], TenantRole: tenantdomain.TenantRoleOwner}
							if status == "suspended" {
								_, err := console.SetAccountStatus(ctx, actor, accountIDs[i], tenantdomain.StatusSuspended)
								return err
							}
							_, err := console.SetAccountTenantRole(ctx, actor, accountIDs[i], tenantdomain.TenantRole(role))
							return err
						}
						membership := tenantdomain.OrganizationMembership{TenantID: tenantID, OrganizationID: orgID, UserID: accountIDs[i], Role: tenantdomain.OrganizationRole(role), Status: tenantdomain.Status(status)}
						if writer == "provisioning" {
							_, err := tenants.EnsureOrganizationMembership(ctx, tenantdomain.ProvisioningActor{URI: "spiffe://control.example/provisioner", RequestID: "0123456789abcdef0123456789abcdef"}, membership, nil)
							return err
						}
						_, err := console.SetOrganizationMembership(ctx, tenantdomain.Actor{TenantID: tenantID, UserID: accountIDs[i]}, tenantdomain.MembershipChange{Membership: membership, ManageOwners: true})
						return err
					}
					snapshot := func() string {
						t.Helper()
						var value string
						err := fixture.owner.QueryRowContext(ctx, `SELECT jsonb_build_array(
       (SELECT jsonb_agg(to_jsonb(u) ORDER BY id) FROM users u WHERE tenant_id=$1),
       (SELECT jsonb_agg(to_jsonb(m) ORDER BY user_id) FROM organization_memberships m WHERE tenant_id=$1),
       (SELECT jsonb_agg(to_jsonb(e) ORDER BY id) FROM tenancy_events e WHERE tenant_id=$1))::text`, tenantID).Scan(&value)
						if err != nil {
							t.Fatal(err)
						}
						return value
					}
					if err := write(0, "owner", "active", "provisioning"); err != nil {
						t.Fatal(err)
					}
					before := snapshot()
					if err := write(0, "owner", "active", "provisioning"); err != nil {
						t.Fatal(err)
					}
					if snapshot() != before {
						t.Fatal("owner no-op changed durable state")
					}
					// The inactive second owner must not permit either removal of the first.
					if err := write(1, "owner", "suspended", "provisioning"); err != nil {
						t.Fatal(err)
					}
					before = snapshot()
					for _, writer := range []string{"provisioning", "console"} {
						for _, change := range [][2]string{{"member", "active"}, {"owner", "suspended"}} {
							if err := write(0, change[0], change[1], writer); !errors.Is(err, tenantdomain.ErrLastOwner) {
								t.Fatalf("last owner error=%v", err)
							}
							if snapshot() != before {
								t.Fatal("rejected transition changed values, timestamps or audit events")
							}
						}
					}
					if err := write(1, "owner", "active", "provisioning"); err != nil {
						t.Fatal(err)
					}
					// Parent and account suspension do not redefine membership owner counts.
					tenant.Status = tenantdomain.StatusSuspended
					organization.Status = tenantdomain.StatusSuspended
					if _, err := tenants.EnsureTenant(ctx, tenantdomain.ProvisioningActor{URI: "spiffe://control.example/provisioner", RequestID: "0123456789abcdef0123456789abcdef"}, tenant, nil); err != nil {
						t.Fatal(err)
					}
					if _, err := tenants.EnsureOrganization(ctx, tenantdomain.ProvisioningActor{URI: "spiffe://control.example/provisioner", RequestID: "0123456789abcdef0123456789abcdef"}, organization, nil); err != nil {
						t.Fatal(err)
					}
					if scope == "organization" {
						if _, err := users.EnsureUser(ctx, authdomain.ProvisioningActor{URI: "spiffe://control.example/provisioner", RequestID: "0123456789abcdef0123456789abcdef"}, authdomain.AccountProvisioning{TenantID: tenantID, UserID: accountIDs[1], Email: "member1@example.test", TenantRole: "member", Status: authdomain.AccountSuspended}, nil); err != nil {
							t.Fatal(err)
						}
					}
					// Hold the scope lock until both writers are waiting, making overlap certain.
					lock, err := fixture.owner.BeginTx(ctx, nil)
					if err != nil {
						t.Fatal(err)
					}
					defer lock.Rollback()
					key := "tenant-owners:" + tenantID
					if scope == "organization" {
						key = "organization-owners:" + tenantID + ":" + orgID
					}
					if _, err := lock.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, key); err != nil {
						t.Fatal(err)
					}
					results := make(chan error, 2)
					for i := range 2 {
						go func() {
							role, status := "member", "active"
							if mode == "suspend" || mode == "mixed" && i == 1 {
								role, status = "owner", "suspended"
							}
							writer := writers
							if writers == "mixed" {
								writer = "provisioning"
								if i == 1 {
									writer = "console"
								}
							}
							results <- write(i, role, status, writer)
						}()
					}
					ticker := time.NewTicker(5 * time.Millisecond)
					defer ticker.Stop()
					for {
						var waiting int
						if err := fixture.owner.QueryRowContext(ctx, `SELECT count(*) FROM pg_stat_activity WHERE application_name='owner-guard-test' AND wait_event_type='Lock'`).Scan(&waiting); err != nil {
							t.Fatal(err)
						}
						if waiting == 2 {
							break
						}
						select {
						case err := <-results:
							t.Fatalf("mutation bypassed scope serialization: %v", err)
						case <-ctx.Done():
							t.Fatal("writers did not reach the scope lock")
						case <-ticker.C:
						}
					}
					if err := lock.Commit(); err != nil {
						t.Fatal(err)
					}
					successes, rejections := 0, 0
					for range 2 {
						select {
						case err := <-results:
							if err == nil {
								successes++
							} else if errors.Is(err, tenantdomain.ErrLastOwner) {
								rejections++
							} else {
								t.Fatal(err)
							}
						case <-ctx.Done():
							t.Fatal("owner mutations did not complete")
						}
					}
					if successes != 1 || rejections != 1 {
						t.Fatalf("successes=%d last_owner=%d", successes, rejections)
					}
					query := `SELECT count(*) FROM users WHERE tenant_id=$1 AND tenant_role='owner' AND disabled_at IS NULL`
					if scope == "organization" {
						query = `SELECT count(*) FROM organization_memberships WHERE tenant_id=$1 AND organization_id='` + orgID + `' AND role='owner' AND disabled_at IS NULL`
					}
					var remaining int
					if err := fixture.owner.QueryRowContext(ctx, query, tenantID).Scan(&remaining); err != nil || remaining != 1 {
						t.Fatalf("remaining owners=%d error=%v", remaining, err)
					}
				})
			}
		}
	}
}
