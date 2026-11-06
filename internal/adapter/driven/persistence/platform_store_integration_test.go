//go:build integration

package persistence

import (
	"database/sql"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/golang-migrate/migrate/v4"

	authdomain "github.com/kvitrvn/go-saas/internal/core/auth/domain"
	platformdomain "github.com/kvitrvn/go-saas/internal/core/platform/domain"
	tenantdomain "github.com/kvitrvn/go-saas/internal/core/tenancy/domain"
)

type bootstrapRowCounts struct {
	tenants, domains, users, organizations, memberships, outbox, platformEvents, tenancyEvents int
}

type platformStoreFixture struct {
	databaseURL string
	owner       *sql.DB
	store       *PlatformStore
	userStore   *UserStore
	actor       authdomain.Principal
}

func newPlatformStoreFixture(t *testing.T) platformStoreFixture {
	t.Helper()
	databaseURL := os.Getenv("GO_SAAS_TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("GO_SAAS_TEST_DATABASE_URL is not set")
	}
	return newPlatformStoreFixtureAt(t, databaseURL)
}

func newPlatformStoreFixtureAt(t *testing.T, databaseURL string) platformStoreFixture {
	t.Helper()
	ctx := t.Context()
	engine, owner, err := newMigrationEngine(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.Down(); err != nil && !errors.Is(err, migrate.ErrNoChange) && !errors.Is(err, migrate.ErrNilVersion) {
		t.Fatalf("clear database: %v", err)
	}
	t.Cleanup(func() {
		cleanupTenantData(owner)
		if err := engine.Down(); err != nil && !errors.Is(err, migrate.ErrNoChange) && !errors.Is(err, migrate.ErrNilVersion) {
			t.Errorf("cleanup migrations: %v", err)
		}
		if sourceErr, databaseErr := engine.Close(); sourceErr != nil || databaseErr != nil {
			t.Errorf("close migrator: source=%v database=%v", sourceErr, databaseErr)
		}
		if err := owner.Close(); err != nil {
			t.Errorf("close database: %v", err)
		}
	})
	if err := engine.Up(); err != nil {
		t.Fatalf("apply migrations: %v", err)
	}

	appPool, err := Open(ctx, roleDatabaseURL(t, databaseURL, "go_saas_app", "go_saas_app"), 2)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(appPool.Close)
	userStore := NewUserStore(appPool)
	actor, _, err := userStore.ResolvePrincipal(ctx, authdomain.Claims{
		Issuer:        "https://issuer.example",
		Subject:       "platform-admin",
		Email:         "platform@example.com",
		EmailVerified: true,
	}, "admin:platform", true, time.Now().UTC())
	if err != nil {
		t.Fatalf("resolve platform actor: %v", err)
	}
	return platformStoreFixture{
		databaseURL: databaseURL,
		owner:       owner,
		store:       NewPlatformStore(appPool),
		userStore:   userStore,
		actor:       actor,
	}
}

func TestPlatformStoreCreateTenantLinksPlatformActorAsFirstOwner(t *testing.T) {
	fixture := newPlatformStoreFixture(t)
	ctx := t.Context()
	created, err := fixture.store.CreateTenant(ctx, platformdomain.Actor{
		PrincipalID:  fixture.actor.ID,
		PlatformRole: fixture.actor.PlatformRole,
	}, platformdomain.CreateTenant{
		Slug:       "created",
		Name:       "Created tenant",
		Domain:     "created.localhost",
		OwnerEmail: fixture.actor.Email,
	})
	if err != nil {
		t.Fatalf("create self-owned standalone tenant: %v", err)
	}

	var userID, principalID string
	var tenantRole tenantdomain.TenantRole
	if err := fixture.owner.QueryRow(`
		SELECT id, principal_id, tenant_role FROM users WHERE tenant_id = $1`, created.ID).
		Scan(&userID, &principalID, &tenantRole); err != nil {
		t.Fatalf("query self-owned account: %v", err)
	}
	if principalID != fixture.actor.ID || tenantRole != tenantdomain.TenantRoleOwner {
		t.Fatalf("self-owned account principal=%q role=%q", principalID, tenantRole)
	}

	var organizationRole tenantdomain.OrganizationRole
	if err := fixture.owner.QueryRow(`
		SELECT role FROM organization_memberships
		WHERE tenant_id = $1 AND user_id = $2`, created.ID, userID).
		Scan(&organizationRole); err != nil {
		t.Fatalf("query self-owned membership: %v", err)
	}
	if organizationRole != tenantdomain.OrganizationRoleOwner {
		t.Fatalf("self-owned organization role=%q", organizationRole)
	}
	var emailStatus string
	if err := fixture.owner.QueryRow(`
		SELECT status FROM access_email_outbox WHERE tenant_id = $1 AND user_id = $2`, created.ID, userID).
		Scan(&emailStatus); err != nil {
		t.Fatalf("query self-owned access email: %v", err)
	}
	if emailStatus != "pending" {
		t.Fatalf("self-owned access email status=%q", emailStatus)
	}

	accesses, err := fixture.userStore.ListPrincipalTenants(ctx, fixture.actor.ID)
	if err != nil {
		t.Fatalf("list platform principal tenants: %v", err)
	}
	if len(accesses) != 1 || accesses[0].TenantID != created.ID || accesses[0].UserID != userID ||
		accesses[0].TenantRole != string(tenantdomain.TenantRoleOwner) {
		t.Fatalf("platform principal accesses=%+v", accesses)
	}

	actor := platformdomain.Actor{PrincipalID: fixture.actor.ID, PlatformRole: fixture.actor.PlatformRole}
	if _, err := fixture.store.CreateTenant(ctx, actor, platformdomain.CreateTenant{
		Slug: "created", Name: "Duplicate slug", Domain: "other.localhost", OwnerEmail: "other@example.com",
	}); !errors.Is(err, platformdomain.ErrConflict) {
		t.Fatalf("duplicate tenant slug error=%v, want conflict", err)
	}
	if _, err := fixture.store.CreateTenant(ctx, actor, platformdomain.CreateTenant{
		Slug: "other", Name: "Duplicate domain", Domain: "created.localhost", OwnerEmail: "other@example.com",
	}); !errors.Is(err, platformdomain.ErrConflict) {
		t.Fatalf("duplicate tenant domain error=%v, want conflict", err)
	}
	if _, err := NewTenancyStore(fixture.store.pool).CreateAccount(ctx, tenantdomain.Actor{
		TenantID: created.ID, UserID: userID, TenantRole: tenantdomain.TenantRoleOwner,
	}, tenantdomain.AccountCreation{
		TenantID: created.ID, Email: fixture.actor.Email, TenantRole: tenantdomain.TenantRoleMember,
	}); !errors.Is(err, tenantdomain.ErrConflict) {
		t.Fatalf("duplicate tenant email error=%v, want conflict", err)
	}
}

func TestPlatformStoreCreateTenantBootstrapsHomeOrganization(t *testing.T) {
	fixture := newPlatformStoreFixture(t)
	ctx := t.Context()
	owner := fixture.owner
	actor := fixture.actor
	store := fixture.store
	created, err := store.CreateTenant(ctx, platformdomain.Actor{
		PrincipalID:  actor.ID,
		PlatformRole: actor.PlatformRole,
	}, platformdomain.CreateTenant{
		Slug:       "created",
		Name:       "Created tenant",
		Domain:     "created.localhost",
		OwnerEmail: "owner@example.com",
	})
	if err != nil {
		t.Fatalf("create standalone tenant: %v", err)
	}
	if got := readBootstrapRowCounts(t, owner); got != (bootstrapRowCounts{
		tenants: 1, domains: 1, users: 1, organizations: 1, memberships: 1,
		outbox: 1, platformEvents: 2, tenancyEvents: 3,
	}) {
		t.Fatalf("bootstrap row counts=%+v", got)
	}
	var tenantSlug, tenantName, tenantDomain string
	var tenantActive, domainActive bool
	if err := owner.QueryRow(`
		SELECT t.slug, t.name, t.disabled_at IS NULL, d.hostname, d.disabled_at IS NULL
		FROM tenants t JOIN tenant_domains d ON d.tenant_id = t.id
		WHERE t.id = $1`, created.ID).
		Scan(&tenantSlug, &tenantName, &tenantActive, &tenantDomain, &domainActive); err != nil {
		t.Fatalf("query standalone tenant: %v", err)
	}
	if tenantSlug != "created" || tenantName != "Created tenant" || !tenantActive ||
		tenantDomain != "created.localhost" || !domainActive {
		t.Fatalf("tenant slug=%q name=%q active=%v domain=%q domain_active=%v", tenantSlug, tenantName, tenantActive, tenantDomain, domainActive)
	}

	var userID, ownerEmail string
	var ownerPrincipalID sql.NullString
	var tenantRole tenantdomain.TenantRole
	var userActive bool
	if err := owner.QueryRow(`
		SELECT id, email, principal_id, tenant_role, disabled_at IS NULL
		FROM users WHERE tenant_id = $1`, created.ID).
		Scan(&userID, &ownerEmail, &ownerPrincipalID, &tenantRole, &userActive); err != nil {
		t.Fatalf("query initial owner: %v", err)
	}
	if ownerEmail != "owner@example.com" || ownerPrincipalID.Valid || tenantRole != tenantdomain.TenantRoleOwner || !userActive {
		t.Fatalf("initial owner email=%q principal=%v role=%q active=%v", ownerEmail, ownerPrincipalID, tenantRole, userActive)
	}

	var organizationID, organizationSlug, organizationName string
	var organizationActive bool
	if err := owner.QueryRow(`
		SELECT id, slug, name, disabled_at IS NULL
		FROM organizations WHERE tenant_id = $1`, created.ID).
		Scan(&organizationID, &organizationSlug, &organizationName, &organizationActive); err != nil {
		t.Fatalf("query initial organization: %v", err)
	}
	if organizationSlug != platformdomain.InitialOrganizationSlug ||
		organizationName != platformdomain.InitialOrganizationName || !organizationActive {
		t.Fatalf("initial organization slug=%q name=%q active=%v", organizationSlug, organizationName, organizationActive)
	}

	var membershipRole tenantdomain.OrganizationRole
	var membershipActive bool
	if err := owner.QueryRow(`
		SELECT role, disabled_at IS NULL FROM organization_memberships
		WHERE tenant_id = $1 AND organization_id = $2 AND user_id = $3`, created.ID, organizationID, userID).
		Scan(&membershipRole, &membershipActive); err != nil {
		t.Fatalf("query initial membership: %v", err)
	}
	if membershipRole != tenantdomain.OrganizationRoleOwner || !membershipActive {
		t.Fatalf("initial membership role=%q active=%v", membershipRole, membershipActive)
	}

	var emailStatus string
	if err := owner.QueryRow(`SELECT status FROM access_email_outbox WHERE tenant_id = $1 AND user_id = $2`, created.ID, userID).
		Scan(&emailStatus); err != nil {
		t.Fatalf("query access email: %v", err)
	}
	if emailStatus != "pending" {
		t.Fatalf("access email status=%q", emailStatus)
	}

	var platformActorID, platformAction, platformSubject, platformSubjectID string
	if err := owner.QueryRow(`
		SELECT actor_principal_id, action, subject_type, subject_id
		FROM platform_events WHERE action = 'tenant.created'`).
		Scan(&platformActorID, &platformAction, &platformSubject, &platformSubjectID); err != nil {
		t.Fatalf("query platform event: %v", err)
	}
	if platformActorID != actor.ID || platformAction != "tenant.created" ||
		platformSubject != "tenant" || platformSubjectID != created.ID {
		t.Fatalf("platform event actor=%q action=%q subject=%q id=%q", platformActorID, platformAction, platformSubject, platformSubjectID)
	}

	events, err := NewTenancyStore(store.pool).ListEvents(ctx, created.ID, 10)
	if err != nil {
		t.Fatalf("list bootstrap audit events: %v", err)
	}
	if len(events) != 3 {
		t.Fatalf("tenancy events=%d", len(events))
	}
	wantSubjects := map[tenantdomain.EventAction]struct {
		typeName tenantdomain.EventSubject
		id       string
	}{
		tenantdomain.EventAccountCreated: {typeName: tenantdomain.SubjectAccount, id: userID},
		tenantdomain.EventOrganizationCreated: {
			typeName: tenantdomain.SubjectOrganization,
			id:       organizationID,
		},
		tenantdomain.EventMembershipGranted: {
			typeName: tenantdomain.SubjectOrganizationMembership,
			id:       organizationID + ":" + userID,
		},
	}
	for _, event := range events {
		want, ok := wantSubjects[event.Action]
		if !ok || event.ActorUserID != userID || event.SubjectType != want.typeName || event.SubjectID != want.id {
			t.Fatalf("unexpected tenancy event=%+v", event)
		}
		delete(wantSubjects, event.Action)
	}
	if len(wantSubjects) != 0 {
		t.Fatalf("missing tenancy events=%v", wantSubjects)
	}

	ownerPrincipal, accesses, err := fixture.userStore.ResolvePrincipal(ctx, authdomain.Claims{
		Issuer:        "https://issuer.example",
		Subject:       "initial-owner",
		Email:         "owner@example.com",
		EmailVerified: true,
	}, "", false, time.Now().UTC())
	if err != nil {
		t.Fatalf("link initial owner principal: %v", err)
	}
	if len(accesses) != 1 || accesses[0].TenantID != created.ID || accesses[0].UserID != userID {
		t.Fatalf("owner principal=%+v accesses=%+v", ownerPrincipal, accesses)
	}
	if err := owner.QueryRow(`SELECT principal_id FROM users WHERE tenant_id = $1 AND id = $2`, created.ID, userID).
		Scan(&ownerPrincipalID); err != nil {
		t.Fatalf("query linked initial owner: %v", err)
	}
	if !ownerPrincipalID.Valid || ownerPrincipalID.String != ownerPrincipal.ID {
		t.Fatalf("linked initial owner principal=%v, want %q", ownerPrincipalID, ownerPrincipal.ID)
	}
	organizations, err := NewTenancyStore(store.pool).ListAccessibleOrganizations(ctx, created.ID, userID)
	if err != nil {
		t.Fatalf("list initial owner organizations: %v", err)
	}
	if len(organizations) != 1 || organizations[0].ID != organizationID ||
		organizations[0].Slug != platformdomain.InitialOrganizationSlug ||
		organizations[0].Name != platformdomain.InitialOrganizationName {
		t.Fatalf("accessible organizations=%+v", organizations)
	}
	access, err := NewTenancyStore(store.pool).ResolveAccessibleOrganization(
		ctx,
		created.ID,
		userID,
		platformdomain.InitialOrganizationSlug,
	)
	if err != nil || access.Role != tenantdomain.OrganizationRoleOwner {
		t.Fatalf("Home access=%+v error=%v", access, err)
	}

	baseline := readBootstrapRowCounts(t, owner)
	if _, err := owner.Exec(`
		CREATE FUNCTION reject_initial_membership() RETURNS trigger
		LANGUAGE plpgsql AS $$
		BEGIN
			RAISE EXCEPTION 'forced membership insertion failure';
		END
		$$`); err != nil {
		t.Fatalf("create failure trigger function: %v", err)
	}
	if _, err := owner.Exec(`
		CREATE TRIGGER reject_initial_membership
		BEFORE INSERT ON organization_memberships
		FOR EACH ROW EXECUTE FUNCTION reject_initial_membership()`); err != nil {
		t.Fatalf("create failure trigger: %v", err)
	}
	t.Cleanup(func() {
		_, _ = owner.Exec(`DROP TRIGGER IF EXISTS reject_initial_membership ON organization_memberships`)
		_, _ = owner.Exec(`DROP FUNCTION IF EXISTS reject_initial_membership()`)
	})
	_, createErr := store.CreateTenant(ctx, platformdomain.Actor{
		PrincipalID:  actor.ID,
		PlatformRole: actor.PlatformRole,
	}, platformdomain.CreateTenant{
		Slug:       "rolled-back",
		Name:       "Rolled back tenant",
		Domain:     "rolled-back.localhost",
		OwnerEmail: "rolled-back@example.com",
	})
	if _, err := owner.Exec(`DROP TRIGGER reject_initial_membership ON organization_memberships`); err != nil {
		t.Fatalf("drop failure trigger: %v", err)
	}
	if _, err := owner.Exec(`DROP FUNCTION reject_initial_membership()`); err != nil {
		t.Fatalf("drop failure trigger function: %v", err)
	}
	if createErr == nil || !strings.Contains(createErr.Error(), "create initial organization membership") {
		t.Fatalf("membership failure error=%v", createErr)
	}
	if got := readBootstrapRowCounts(t, owner); got != baseline {
		t.Fatalf("partial rows after rollback=%+v, baseline=%+v", got, baseline)
	}
	var rolledBackRows int
	if err := owner.QueryRow(`
		SELECT (SELECT count(*) FROM tenants WHERE slug = 'rolled-back') +
			(SELECT count(*) FROM users WHERE email = 'rolled-back@example.com') +
			(SELECT count(*) FROM tenant_domains WHERE hostname = 'rolled-back.localhost')`).
		Scan(&rolledBackRows); err != nil {
		t.Fatalf("query rolled-back resources: %v", err)
	}
	if rolledBackRows != 0 {
		t.Fatalf("rolled-back resources=%d", rolledBackRows)
	}

	provisionPool, err := Open(ctx, roleDatabaseURL(t, fixture.databaseURL, "go_saas_provisioner", "go_saas_provisioner"), 2)
	if err != nil {
		t.Fatal(err)
	}
	defer provisionPool.Close()
	const managedTenantID = "00000000-0000-0000-0000-000000000401"
	if _, err := NewTenancyStore(provisionPool).EnsureTenant(ctx, tenantdomain.ProvisioningActor{URI: "spiffe://control.example/provisioner", RequestID: "0123456789abcdef0123456789abcdef"}, tenantdomain.Tenant{
		ID:     managedTenantID,
		Slug:   "managed",
		Name:   "Managed tenant",
		Status: tenantdomain.StatusActive,
	}, nil); err != nil {
		t.Fatalf("ensure managed tenant: %v", err)
	}
	var implicitRows int
	if err := owner.QueryRow(`
		SELECT (SELECT count(*) FROM organizations WHERE tenant_id = $1) +
			(SELECT count(*) FROM organization_memberships WHERE tenant_id = $1)`, managedTenantID).
		Scan(&implicitRows); err != nil {
		t.Fatalf("query managed tenant resources: %v", err)
	}
	if implicitRows != 0 {
		t.Fatalf("managed tenant implicit organization rows=%d", implicitRows)
	}
}

func readBootstrapRowCounts(t *testing.T, owner *sql.DB) bootstrapRowCounts {
	t.Helper()
	var counts bootstrapRowCounts
	if err := owner.QueryRow(`
		SELECT
			(SELECT count(*) FROM tenants),
			(SELECT count(*) FROM tenant_domains),
			(SELECT count(*) FROM users),
			(SELECT count(*) FROM organizations),
			(SELECT count(*) FROM organization_memberships),
			(SELECT count(*) FROM access_email_outbox),
			(SELECT count(*) FROM platform_events),
			(SELECT count(*) FROM tenancy_events)`).Scan(
		&counts.tenants,
		&counts.domains,
		&counts.users,
		&counts.organizations,
		&counts.memberships,
		&counts.outbox,
		&counts.platformEvents,
		&counts.tenancyEvents,
	); err != nil {
		t.Fatalf("query bootstrap row counts: %v", err)
	}
	return counts
}
