//go:build integration

package persistence

import (
	"bytes"
	"errors"
	"testing"
	"time"

	authdomain "github.com/kvitrvn/go-saas/internal/core/auth/domain"
	platformdomain "github.com/kvitrvn/go-saas/internal/core/platform/domain"
	"github.com/kvitrvn/go-saas/internal/core/tenancy/domain"
)

func TestProvisioningReadTimestampsAndCursorKey(t *testing.T) {
	fixture := newPlatformStoreFixture(t)
	ctx := t.Context()
	pool, err := Open(ctx, roleDatabaseURL(t, fixture.databaseURL, "go_saas_provisioner", "go_saas_provisioner"), 2)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	reads := NewProvisioningReadStore(pool)
	key, err := reads.CursorKey(ctx)
	if err != nil || len(key) != 32 {
		t.Fatal("cursor key not provisioned")
	}
	key2, err := NewProvisioningReadStore(pool).CursorKey(ctx)
	if err != nil || !bytes.Equal(key, key2) {
		t.Fatal("cursor key not stable")
	}
	if _, err := NewProvisioningReadStore(fixture.store.pool).CursorKey(ctx); err == nil {
		t.Fatal("public role can read cursor key")
	}
	if _, err := pool.Exec(ctx, `UPDATE provisioning_cursor_key SET secret=secret`); err == nil {
		t.Fatal("provisioner can change cursor key")
	}
	tenants, users := NewTenancyStore(pool), NewUserStore(pool)
	tenantID, orgID, memberID := "81000000-0000-0000-0000-000000000001", "82000000-0000-0000-0000-000000000001", "83000000-0000-0000-0000-000000000001"
	tenant := domain.Tenant{ID: tenantID, Slug: "etag-fixture", Name: "Fixture", Status: domain.StatusActive}
	host := domain.TenantDomain{TenantID: tenantID, Hostname: "etag.localhost", Status: domain.StatusActive}
	org := domain.Organization{TenantID: tenantID, ID: orgID, Slug: "fixture", Name: "Fixture", Status: domain.StatusActive}
	account := authdomain.AccountProvisioning{TenantID: tenantID, UserID: memberID, Email: "etag@example.test", TenantRole: "owner", Status: authdomain.AccountActive}
	membership := domain.OrganizationMembership{TenantID: tenantID, OrganizationID: orgID, UserID: memberID, Role: domain.OrganizationRoleOwner, Status: domain.StatusActive}
	if _, err := tenants.EnsureTenant(ctx, domain.ProvisioningActor{URI: "spiffe://control.example/provisioner", RequestID: "0123456789abcdef0123456789abcdef"}, tenant, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := tenants.EnsureTenantDomain(ctx, domain.ProvisioningActor{URI: "spiffe://control.example/provisioner", RequestID: "0123456789abcdef0123456789abcdef"}, host, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := tenants.EnsureOrganization(ctx, domain.ProvisioningActor{URI: "spiffe://control.example/provisioner", RequestID: "0123456789abcdef0123456789abcdef"}, org, nil); err != nil {
		t.Fatal(err)
	}
	first, err := users.EnsureUser(ctx, authdomain.ProvisioningActor{URI: "spiffe://control.example/provisioner", RequestID: "0123456789abcdef0123456789abcdef"}, account, nil)
	if err != nil {
		t.Fatal(err)
	}
	if first.UpdatedAt.IsZero() {
		t.Fatal("PUT omitted timestamp")
	}
	if _, err := tenants.EnsureOrganizationMembership(ctx, domain.ProvisioningActor{URI: "spiffe://control.example/provisioner", RequestID: "0123456789abcdef0123456789abcdef"}, membership, nil); err != nil {
		t.Fatal(err)
	}
	beforeTenant, _ := reads.ReadTenant(ctx, tenantID)
	beforeHost, _ := reads.ReadDomain(ctx, tenantID, host.Hostname)
	beforeMembership, _ := reads.ReadMembership(ctx, tenantID, orgID, memberID)
	assertStable := func() {
		t.Helper()
		got, err := reads.ReadMember(ctx, tenantID, memberID)
		if err != nil || !got.UpdatedAt.Equal(first.UpdatedAt) {
			t.Fatal("non-representation mutation changed member timestamp")
		}
	}
	// Attachment and repeated sign-ins must preserve the account validator.
	principal, _, err := fixture.userStore.ResolvePrincipal(ctx, authdomain.Claims{Issuer: "https://issuer.example", Subject: "etag-subject", Email: account.Email, EmailVerified: true}, "", false, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	assertStable()
	for i := 0; i < 2; i++ {
		if err := fixture.userStore.RecordPrincipalSignIn(ctx, principal.ID, "https://issuer.example", "etag-subject", time.Now().Add(time.Duration(i)*time.Second)); err != nil {
			t.Fatal(err)
		}
		assertStable()
	}
	if _, _, err := fixture.userStore.ResolvePrincipal(ctx, authdomain.Claims{Issuer: "https://issuer.example", Subject: "etag-subject", Email: account.Email, EmailVerified: true}, "", false, time.Now()); err != nil {
		t.Fatal(err)
	}
	assertStable()
	// Local no-ops preserve both timestamps and the audit log.
	var eventsBefore, eventsAfter int
	if err := fixture.owner.QueryRow(`SELECT (SELECT count(*) FROM platform_events)+(SELECT count(*) FROM tenancy_events)`).Scan(&eventsBefore); err != nil {
		t.Fatal(err)
	}
	actor := platformdomain.Actor{PrincipalID: fixture.actor.ID, PlatformRole: fixture.actor.PlatformRole}
	if err := fixture.store.SetTenantStatus(ctx, actor, tenantID, platformdomain.StatusActive); err != nil {
		t.Fatal(err)
	}
	if err := fixture.store.SetDomainStatus(ctx, actor, tenantID, host.Hostname, platformdomain.StatusActive); err != nil {
		t.Fatal(err)
	}
	if _, err := NewTenancyStore(fixture.store.pool).SetOrganizationMembership(ctx, domain.Actor{TenantID: tenantID, UserID: memberID, TenantRole: domain.TenantRoleOwner}, domain.MembershipChange{Membership: membership, ManageOwners: true}); err != nil {
		t.Fatal(err)
	}
	afterTenant, _ := reads.ReadTenant(ctx, tenantID)
	afterHost, _ := reads.ReadDomain(ctx, tenantID, host.Hostname)
	afterMembership, _ := reads.ReadMembership(ctx, tenantID, orgID, memberID)
	if !beforeTenant.UpdatedAt.Equal(afterTenant.UpdatedAt) || !beforeHost.UpdatedAt.Equal(afterHost.UpdatedAt) || !beforeMembership.UpdatedAt.Equal(afterMembership.UpdatedAt) {
		t.Fatal("local no-op changed timestamp")
	}
	if err := fixture.owner.QueryRow(`SELECT (SELECT count(*) FROM platform_events)+(SELECT count(*) FROM tenancy_events)`).Scan(&eventsAfter); err != nil {
		t.Fatal(err)
	}
	if eventsBefore != eventsAfter {
		t.Fatal("local no-op appended an event")
	}
	account.DisplayName = "Changed"
	changed, err := users.EnsureUser(ctx, authdomain.ProvisioningActor{URI: "spiffe://control.example/provisioner", RequestID: "0123456789abcdef0123456789abcdef"}, account, nil)
	if err != nil || changed.UpdatedAt.Equal(first.UpdatedAt) {
		t.Fatal("effective change did not change timestamp")
	}
	got, err := reads.ReadMember(ctx, tenantID, memberID)
	if err != nil || !got.UpdatedAt.Equal(changed.UpdatedAt) || got.DisplayName != account.DisplayName {
		t.Fatal("read representation/timestamp mismatch")
	}
	// Foreign scope remains invisible, including organization parent checks.
	other := "81000000-0000-0000-0000-000000000002"
	if _, err := tenants.EnsureTenant(ctx, domain.ProvisioningActor{URI: "spiffe://control.example/provisioner", RequestID: "0123456789abcdef0123456789abcdef"}, domain.Tenant{ID: other, Slug: "other", Name: "Other", Status: domain.StatusSuspended}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := reads.ReadMember(ctx, other, memberID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatal("foreign member visible")
	}
	if _, err := reads.ReadOrganization(ctx, other, orgID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatal("foreign organization visible")
	}
	if _, err := reads.ReadMembership(ctx, other, orgID, memberID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatal("foreign membership visible")
	}
	if _, err := reads.ListProvisioningMemberships(ctx, other, orgID, domain.ReadPage{Limit: 100}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatal("foreign parent accepted")
	}
	items, err := reads.ListProvisioningMembers(ctx, other, domain.ReadPage{Limit: 100})
	if err != nil || len(items) != 0 {
		t.Fatal("empty suspended tenant list failed")
	}
	items, err = reads.ListProvisioningMembers(ctx, tenantID, domain.ReadPage{Limit: 100})
	if err != nil || len(items) != 1 {
		t.Fatal("RLS context leaked through pool")
	}
}

func TestProvisioningReadMigrationRoundTrip(t *testing.T) {
	fixture := newPlatformStoreFixture(t)
	engine, db, err := newMigrationEngine(t.Context(), fixture.databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	defer engine.Close()
	if err := migrateTestTo(engine, 7); err != nil {
		t.Fatal(err)
	}
	var exists bool
	if err := db.QueryRow(`SELECT to_regclass('public.provisioning_cursor_key') IS NOT NULL`).Scan(&exists); err != nil || exists {
		t.Fatal("cursor key table survived rollback")
	}
	if err := engine.Up(); err != nil {
		t.Fatal(err)
	}
	var size int
	if err := db.QueryRow(`SELECT octet_length(secret) FROM provisioning_cursor_key`).Scan(&size); err != nil || size != 32 {
		t.Fatal("cursor key not restored on upgrade")
	}
}
