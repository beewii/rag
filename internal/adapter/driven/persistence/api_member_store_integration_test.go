//go:build integration

package persistence

import (
	"context"
	"errors"
	"testing"
	"time"

	authdomain "github.com/beewii/rag/internal/core/auth/domain"
	domain "github.com/beewii/rag/internal/core/tenancy/domain"
)

// apiState counts what a resolution may write, so that a refusal can be
// shown to write nothing.
type apiState struct {
	principals, identities, attached, roles, signIns, sessions, events int
}

func (f platformStoreFixture) apiState(t *testing.T) apiState {
	t.Helper()
	var s apiState
	err := f.owner.QueryRowContext(t.Context(), `SELECT
		(SELECT count(*) FROM principals),
		(SELECT count(*) FROM external_identities),
		(SELECT count(*) FROM users WHERE principal_id IS NOT NULL),
		(SELECT count(*) FROM principals WHERE platform_role IS NOT NULL),
		(SELECT count(*) FROM external_identities WHERE last_login_at IS NOT NULL) + (SELECT count(*) FROM users WHERE last_login_at IS NOT NULL),
		(SELECT count(*) FROM sessions),
		(SELECT count(*) FROM tenancy_events)`).Scan(&s.principals, &s.identities, &s.attached, &s.roles, &s.signIns, &s.sessions, &s.events)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestAPIMemberResolutionAttachesOnFirstRequestAndWritesNothingOnRefusal(t *testing.T) {
	f := newPlatformStoreFixture(t)
	ctx := t.Context()
	pool := journalPool(t, f, "rag_provisioner")
	users, tenants := NewUserStore(pool), NewTenancyStore(pool)
	const (
		tenantID     = "96000000-0000-0000-0000-000000000001"
		otherTenant  = "96000000-0000-0000-0000-000000000002"
		organization = "96000000-0000-0000-0000-000000000011"
		otherOrg     = "96000000-0000-0000-0000-000000000012"
		ada          = "96000000-0000-0000-0000-000000000021"
		bob          = "96000000-0000-0000-0000-000000000022"
	)
	for i, id := range []string{tenantID, otherTenant} {
		if _, err := tenants.EnsureTenant(ctx, journalActor, domain.Tenant{ID: id, Slug: []string{"api-member", "api-other"}[i], Name: "API", Status: domain.StatusActive}, nil); err != nil {
			t.Fatal(err)
		}
	}
	for i, id := range []string{organization, otherOrg} {
		if _, err := tenants.EnsureOrganization(ctx, journalActor, domain.Organization{ID: id, TenantID: tenantID, Slug: []string{"home", "other"}[i], Name: "Organization", Status: domain.StatusActive}, nil); err != nil {
			t.Fatal(err)
		}
	}
	actor := authdomain.ProvisioningActor(journalActor)
	declared := &authdomain.ExternalIdentity{Issuer: "https://issuer.example", Subject: "bob-declared"}
	for _, account := range []authdomain.AccountProvisioning{
		{TenantID: tenantID, UserID: ada, Email: "ada@example.test", TenantRole: "member", Status: authdomain.AccountActive},
		{TenantID: tenantID, UserID: bob, Email: "bob@example.test", TenantRole: "member", Status: authdomain.AccountActive, Identity: declared},
	} {
		if _, err := users.EnsureUser(ctx, actor, account, nil); err != nil {
			t.Fatal(err)
		}
		if _, err := tenants.EnsureOrganizationMembership(ctx, journalActor, domain.OrganizationMembership{TenantID: tenantID, OrganizationID: organization, UserID: account.UserID, Role: domain.OrganizationRoleMember, Status: domain.StatusActive}, nil); err != nil {
			t.Fatal(err)
		}
	}
	store := f.userStore
	now := time.Now()
	adaClaims := authdomain.Claims{Issuer: "https://issuer.example", Subject: "ada-subject", Email: "ADA@example.test", EmailVerified: true}

	// Refusals write nothing, a brand-new principal included.
	before := f.apiState(t)
	for name, tc := range map[string]struct {
		claims               authdomain.Claims
		tenant, organization string
	}{
		"an organization the member does not belong to": {claims: adaClaims, tenant: tenantID, organization: otherOrg},
		"another tenant on this host":                   {claims: adaClaims, tenant: otherTenant, organization: organization},
		"an unknown organization":                       {claims: adaClaims, tenant: tenantID, organization: "96000000-0000-0000-0000-0000000000ff"},
		"an unverified email":                           {claims: authdomain.Claims{Issuer: "https://issuer.example", Subject: "ada-unverified", Email: "ada@example.test"}, tenant: tenantID, organization: organization},
		"a person with no account":                      {claims: authdomain.Claims{Issuer: "https://issuer.example", Subject: "eve", Email: "eve@example.test", EmailVerified: true}, tenant: tenantID, organization: organization},
		"an account that declares another identity":     {claims: authdomain.Claims{Issuer: "https://issuer.example", Subject: "not-bob", Email: "bob@example.test", EmailVerified: true}, tenant: tenantID, organization: organization},
	} {
		if member, err := store.ResolveAPIMember(ctx, tc.claims, tc.tenant, tc.organization, now); !errors.Is(err, authdomain.ErrAPIMemberRefused) {
			t.Errorf("%s = %+v, %v", name, member, err)
		}
		if after := f.apiState(t); after != before {
			t.Errorf("%s wrote: %+v, before %+v", name, after, before)
		}
	}

	// A provisioned member who never signed in to the interface is attached
	// on the first request, without a sign-in, a session or a platform role.
	member, err := store.ResolveAPIMember(ctx, adaClaims, tenantID, organization, now)
	if err != nil || member.AccountID != ada || member.TenantID != tenantID || member.OrganizationID != organization || member.PrincipalID == "" {
		t.Fatalf("first request = %+v, %v", member, err)
	}
	after := f.apiState(t)
	if after.principals != before.principals+1 || after.identities != before.identities+1 || after.attached != before.attached+1 ||
		after.roles != before.roles || after.signIns != before.signIns || after.sessions != before.sessions {
		t.Fatalf("first request wrote %+v, before %+v", after, before)
	}
	// The declared identity reaches its own account.
	if member, err := store.ResolveAPIMember(ctx, authdomain.Claims{Issuer: declared.Issuer, Subject: declared.Subject}, tenantID, organization, now); err != nil || member.AccountID != bob {
		t.Fatalf("declared identity = %+v, %v", member, err)
	}

	// The platform role is never read nor written, whatever it holds.
	if _, err := f.owner.ExecContext(ctx, `UPDATE principals SET platform_role = 'admin:platform' WHERE id = $1`, member.PrincipalID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ResolveAPIMember(ctx, adaClaims, tenantID, organization, now); err != nil {
		t.Fatal(err)
	}
	var role *string
	if err := f.owner.QueryRowContext(ctx, `SELECT p.platform_role FROM principals p JOIN external_identities i ON i.principal_id = p.id WHERE i.subject = 'ada-subject'`).Scan(&role); err != nil || role == nil || *role != "admin:platform" {
		t.Fatalf("platform role = %v, %v", role, err)
	}

	// A suspended membership, then a suspended account, refuse the next
	// request.
	if _, err := tenants.EnsureOrganizationMembership(ctx, journalActor, domain.OrganizationMembership{TenantID: tenantID, OrganizationID: organization, UserID: ada, Role: domain.OrganizationRoleMember, Status: domain.StatusSuspended}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ResolveAPIMember(ctx, adaClaims, tenantID, organization, now); !errors.Is(err, authdomain.ErrAPIMemberRefused) {
		t.Fatalf("suspended membership = %v", err)
	}
	if _, err := users.EnsureUser(ctx, actor, authdomain.AccountProvisioning{TenantID: tenantID, UserID: bob, Email: "bob@example.test", TenantRole: "member", Status: authdomain.AccountSuspended, Identity: declared}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ResolveAPIMember(ctx, authdomain.Claims{Issuer: declared.Issuer, Subject: declared.Subject}, tenantID, organization, now); !errors.Is(err, authdomain.ErrAPIMemberRefused) {
		t.Fatalf("suspended account = %v", err)
	}
}

// TestAPIMemberResolutionConvergesOnConcurrentFirstRequests holds the
// transaction of one first request open while another runs, with and without
// an existing principal: the second waits, then resolves the same member.
func TestAPIMemberResolutionConvergesOnConcurrentFirstRequests(t *testing.T) {
	f := newPlatformStoreFixture(t)
	ctx := t.Context()
	pool := journalPool(t, f, "rag_provisioner")
	users, tenants := NewUserStore(pool), NewTenancyStore(pool)
	const (
		tenantID     = "97000000-0000-0000-0000-000000000001"
		organization = "97000000-0000-0000-0000-000000000011"
	)
	if _, err := tenants.EnsureTenant(ctx, journalActor, domain.Tenant{ID: tenantID, Slug: "api-concurrent", Name: "API", Status: domain.StatusActive}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := tenants.EnsureOrganization(ctx, journalActor, domain.Organization{ID: organization, TenantID: tenantID, Slug: "home", Name: "Organization", Status: domain.StatusActive}, nil); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		accountID, email string
		principalExists  bool
	}{
		"a new principal":       {accountID: "97000000-0000-0000-0000-000000000021", email: "cara@example.test"},
		"an existing principal": {accountID: "97000000-0000-0000-0000-000000000022", email: "dan@example.test", principalExists: true},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := users.EnsureUser(ctx, authdomain.ProvisioningActor(journalActor), authdomain.AccountProvisioning{TenantID: tenantID, UserID: tc.accountID, Email: tc.email, TenantRole: "member", Status: authdomain.AccountActive}, nil); err != nil {
				t.Fatal(err)
			}
			if _, err := tenants.EnsureOrganizationMembership(ctx, journalActor, domain.OrganizationMembership{TenantID: tenantID, OrganizationID: organization, UserID: tc.accountID, Role: domain.OrganizationRoleMember, Status: domain.StatusActive}, nil); err != nil {
				t.Fatal(err)
			}
			if tc.principalExists {
				if _, err := f.owner.ExecContext(ctx, `INSERT INTO principals (email, created_at, updated_at) VALUES ($1, now(), now())`, tc.email); err != nil {
					t.Fatal(err)
				}
			}
			claims := authdomain.Claims{Issuer: "https://issuer.example", Subject: tc.email, Email: tc.email, EmailVerified: true}

			// The first request, held open after it linked the identity.
			tx, err := f.userStore.pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(context.Background()) }()
			var principalID string
			if tc.principalExists {
				err = tx.QueryRow(ctx, `SELECT id FROM principals WHERE email = $1 FOR UPDATE`, tc.email).Scan(&principalID)
			} else {
				err = tx.QueryRow(ctx, `INSERT INTO principals (email, created_at, updated_at) VALUES ($1, now(), now()) RETURNING id`, tc.email).Scan(&principalID)
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(ctx, `INSERT INTO external_identities (principal_id, issuer, subject, created_at) VALUES ($1, $2, $3, now())`, principalID, claims.Issuer, claims.Subject); err != nil {
				t.Fatal(err)
			}

			type outcome struct {
				member authdomain.APIMember
				err    error
			}
			result := make(chan outcome, 1)
			go func() {
				member, err := f.userStore.ResolveAPIMember(ctx, claims, tenantID, organization, time.Now())
				result <- outcome{member, err}
			}()
			// Observe contention instead of assuming goroutine scheduling order.
			for {
				var waiting bool
				if err := f.owner.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE usename='rag_app' AND wait_event_type='Lock')`).Scan(&waiting); err != nil {
					t.Fatal(err)
				}
				if waiting {
					break
				}
				select {
				case got := <-result:
					t.Fatalf("second request did not wait for the first: %+v, %v", got.member, got.err)
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				case <-time.After(5 * time.Millisecond):
				}
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			got := <-result
			if got.err != nil || got.member.PrincipalID != principalID || got.member.AccountID != tc.accountID {
				t.Fatalf("second request = %+v, %v; want principal %s", got.member, got.err, principalID)
			}
		})
	}
}
