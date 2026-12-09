//go:build integration

package persistence

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/golang-migrate/migrate/v4"

	accessmaildomain "github.com/beewii/rag/internal/core/accessmail/domain"
	authdomain "github.com/beewii/rag/internal/core/auth/domain"
	platformdomain "github.com/beewii/rag/internal/core/platform/domain"
	tenantdomain "github.com/beewii/rag/internal/core/tenancy/domain"
)

// This test owns and clears the configured database. Point it only at a
// disposable PostgreSQL database.
func TestMultiProviderMigrationPreservesDurableAuthenticationData(t *testing.T) {
	databaseURL := os.Getenv("RAG_TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("RAG_TEST_DATABASE_URL is not set")
	}
	ctx := context.Background()
	engine, db, err := newMigrationEngine(ctx, databaseURL)
	if err != nil {
		t.Fatalf("newMigrationEngine() error = %v", err)
	}
	if err := engine.Down(); err != nil && !errors.Is(err, migrate.ErrNoChange) && !errors.Is(err, migrate.ErrNilVersion) {
		t.Fatalf("clear database: %v", err)
	}
	t.Cleanup(func() {
		if err := engine.Down(); err != nil && !errors.Is(err, migrate.ErrNoChange) && !errors.Is(err, migrate.ErrNilVersion) {
			t.Errorf("cleanup migrations: %v", err)
		}
		if sourceErr, databaseErr := engine.Close(); sourceErr != nil || databaseErr != nil {
			t.Errorf("close migrator: source=%v database=%v", sourceErr, databaseErr)
		}
		if err := db.Close(); err != nil {
			t.Errorf("close database: %v", err)
		}
	})

	if err := engine.Steps(1); err != nil {
		t.Fatalf("apply migration 000001: %v", err)
	}
	var userID string
	if err := db.QueryRowContext(ctx, `
		INSERT INTO users (email) VALUES ('migration@example.com') RETURNING id`).Scan(&userID); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	if _, err := db.ExecContext(ctx, `
		INSERT INTO oidc_identities (user_id, issuer, subject)
		VALUES ($1, 'https://issuer.example.com', 'subject-1')`, userID); err != nil {
		t.Fatalf("insert identity: %v", err)
	}
	if _, err := db.ExecContext(ctx, `
		INSERT INTO sessions (user_id, token_hash, expires_at)
		VALUES ($1, decode('0102', 'hex'), $2)`, userID, time.Now().Add(time.Hour)); err != nil {
		t.Fatalf("insert session: %v", err)
	}
	if _, err := db.ExecContext(ctx, `
		INSERT INTO oidc_auth_requests (state_hash, nonce, code_verifier, expires_at)
		VALUES (decode('0304', 'hex'), 'nonce', 'verifier', $1)`, time.Now().Add(time.Hour)); err != nil {
		t.Fatalf("insert authorization request: %v", err)
	}

	if err := engine.Steps(1); err != nil {
		t.Fatalf("apply migration 000002: %v", err)
	}
	assertMigrationRows(t, db, "external_identities", "auth_requests", true)
	if _, err := db.ExecContext(ctx, `
		INSERT INTO auth_requests (state_hash, provider_id, nonce, code_verifier, expires_at)
		VALUES (decode('0506', 'hex'), 'oidc', 'nonce', 'verifier', $1)`, time.Now().Add(time.Hour)); err != nil {
		t.Fatalf("insert pre-hardening authorization request: %v", err)
	}

	if err := engine.Steps(1); err != nil {
		t.Fatalf("apply migration 000003: %v", err)
	}
	assertSecurityHardeningSchema(t, db, true)
	var requests int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM auth_requests`).Scan(&requests); err != nil {
		t.Fatalf("count hardened authorization requests: %v", err)
	}
	if requests != 0 {
		t.Errorf("pending authorization requests after migration = %d, want 0", requests)
	}
	if _, err := db.ExecContext(ctx, `
		INSERT INTO auth_requests (state_hash, browser_binding_hash, provider_id, nonce, code_verifier, expires_at)
		VALUES (decode('0708', 'hex'), decode('090a', 'hex'), 'oidc', 'nonce', 'verifier', $1)`, time.Now().Add(time.Hour)); err != nil {
		t.Fatalf("insert pre-tenancy authorization request: %v", err)
	}

	if err := engine.Steps(1); err != nil {
		t.Fatalf("apply migration 000004: %v", err)
	}
	assertTenantCompatibilityData(t, db, userID)

	if err := engine.Steps(-1); err != nil {
		t.Fatalf("roll back migration 000004: %v", err)
	}
	assertSecurityHardeningSchema(t, db, true)

	if err := engine.Steps(-1); err != nil {
		t.Fatalf("roll back migration 000003: %v", err)
	}
	assertSecurityHardeningSchema(t, db, false)

	if err := engine.Steps(-1); err != nil {
		t.Fatalf("roll back migration 000002: %v", err)
	}
	assertMigrationRows(t, db, "oidc_identities", "oidc_auth_requests", false)
}

func assertTenantCompatibilityData(t *testing.T, db *sql.DB, userID string) {
	t.Helper()
	const tenantID = "00000000-0000-0000-0000-000000000001"
	const organizationID = "00000000-0000-0000-0000-000000000002"
	var gotTenant string
	if err := db.QueryRow(`SELECT tenant_id FROM users WHERE id = $1`, userID).Scan(&gotTenant); err != nil || gotTenant != tenantID {
		t.Fatalf("compatibility user tenant = %q, %v", gotTenant, err)
	}
	var memberships, sessions, requests int
	if err := db.QueryRow(`SELECT count(*) FROM organization_memberships WHERE tenant_id=$1 AND organization_id=$2 AND user_id=$3`, tenantID, organizationID, userID).Scan(&memberships); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM sessions WHERE tenant_id=$1 AND user_id=$2`, tenantID, userID).Scan(&sessions); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM auth_requests`).Scan(&requests); err != nil {
		t.Fatal(err)
	}
	if memberships != 1 || sessions != 1 || requests != 0 {
		t.Fatalf("compatibility rows memberships=%d sessions=%d requests=%d", memberships, sessions, requests)
	}
}

func TestGlobalPrincipalMigrationConsolidatesIdentitiesAndInvalidatesFlows(t *testing.T) {
	databaseURL := os.Getenv("RAG_TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("RAG_TEST_DATABASE_URL is not set")
	}
	ctx := context.Background()
	engine, owner, err := newMigrationEngine(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.Down(); err != nil && !errors.Is(err, migrate.ErrNoChange) && !errors.Is(err, migrate.ErrNilVersion) {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := migrateTestTo(engine, 5); err != nil {
			t.Errorf("rollback through 000006: %v", err)
		}
		cleanupTenantData(owner)
		if err := engine.Down(); err != nil && !errors.Is(err, migrate.ErrNoChange) && !errors.Is(err, migrate.ErrNilVersion) {
			t.Errorf("cleanup older migrations: %v", err)
		}
		_, _ = engine.Close()
		_ = owner.Close()
	})
	if err := engine.Steps(5); err != nil {
		t.Fatalf("migrate through 000005: %v", err)
	}
	app := openRoleDB(t, databaseURL, "rag_app", "rag_app")
	defer app.Close()
	provisioner := openRoleDB(t, databaseURL, "rag_provisioner", "rag_provisioner")
	defer provisioner.Close()
	const tenantA = "00000000-0000-0000-0000-000000000101"
	const tenantB = "00000000-0000-0000-0000-000000000201"
	const orgA = "00000000-0000-0000-0000-000000000102"
	const orgB = "00000000-0000-0000-0000-000000000202"
	const userA = "00000000-0000-0000-0000-000000000103"
	const userB = "00000000-0000-0000-0000-000000000203"
	for _, row := range [][3]string{{tenantA, "a", "Tenant A"}, {tenantB, "b", "Tenant B"}} {
		if _, err := provisioner.Exec(`INSERT INTO tenants(id,slug,name) VALUES($1,$2,$3)`, row[0], row[1], row[2]); err != nil {
			t.Fatal(err)
		}
	}
	ensureTenantFixture(t, provisioner, tenantA, orgA, userA, "a", "same@example.com")
	ensureTenantFixture(t, provisioner, tenantB, orgB, userB, "b", "same@example.com")
	insertIdentity(t, app, tenantA, userA)
	insertIdentity(t, app, tenantB, userB)
	if err := engine.Steps(1); err != nil {
		t.Fatalf("apply migration 000006: %v", err)
	}
	var principals, identities, sessions, requests, handoffs int
	for query, target := range map[string]*int{`SELECT count(*) FROM principals`: &principals, `SELECT count(*) FROM external_identities`: &identities, `SELECT count(*) FROM sessions`: &sessions, `SELECT count(*) FROM auth_requests`: &requests, `SELECT count(*) FROM session_handoffs`: &handoffs} {
		if err := owner.QueryRow(query).Scan(target); err != nil {
			t.Fatal(err)
		}
	}
	if principals != 1 || identities != 1 || sessions != 0 || requests != 0 || handoffs != 0 {
		t.Fatalf("principals=%d identities=%d sessions=%d requests=%d handoffs=%d", principals, identities, sessions, requests, handoffs)
	}
	var linked int
	if err := owner.QueryRow(`SELECT count(DISTINCT principal_id) FROM users WHERE principal_id IS NOT NULL`).Scan(&linked); err != nil || linked != 1 {
		t.Fatalf("linked principals=%d error=%v", linked, err)
	}
	var principalID string
	if err := owner.QueryRow(`SELECT id FROM principals`).Scan(&principalID); err != nil {
		t.Fatal(err)
	}
	rows, err := app.Query(`SELECT tenant_id FROM list_active_principal_tenants($1)`, principalID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var tenants int
	for rows.Next() {
		tenants++
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if tenants != 2 {
		t.Fatalf("principal tenants=%d", tenants)
	}
	appPool, err := Open(ctx, roleDatabaseURL(t, databaseURL, "rag_app", "rag_app"), 2)
	if err != nil {
		t.Fatal(err)
	}
	defer appPool.Close()
	principal, accesses, err := NewUserStore(appPool).ResolvePrincipal(ctx, authdomain.Claims{Issuer: "https://issuer.example", Subject: "same-subject", Email: "same@example.com", EmailVerified: true, PlatformPermissions: []string{"admin:platform"}}, "admin:platform", true, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if principal.ID != principalID || len(accesses) != 2 || principal.PlatformRole != "admin:platform" {
		t.Fatalf("principal=%+v accesses=%d", principal, len(accesses))
	}
	// The session store reads the latest schema.
	if err := engine.Up(); err != nil {
		t.Fatal(err)
	}
	sessionsStore := NewSessionStore(appPool)
	tokenHash := []byte("hostname-bound-token-hash")
	if err := sessionsStore.RotateForHost(ctx, principalID, "app.localhost", tenantA, "oidc", tokenHash, nil, time.Now(), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	identity, err := sessionsStore.IdentityByHostTokenHash(ctx, "app.localhost", "", tokenHash, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if identity.TenantID != tenantA || identity.PlatformRole != "admin:platform" {
		t.Fatalf("identity=%+v", identity)
	}
	if _, err := sessionsStore.IdentityByHostTokenHash(ctx, "other.localhost", "", tokenHash, time.Now()); !errors.Is(err, authdomain.ErrNotFound) {
		t.Fatalf("cross-host error=%v", err)
	}
	selected, err := sessionsStore.SelectTenant(ctx, "app.localhost", tokenHash, tenantB, time.Now())
	if err != nil || selected.TenantID != tenantB {
		t.Fatalf("selected=%+v error=%v", selected, err)
	}
	created, err := NewPlatformStore(appPool).CreateTenant(ctx, platformdomain.Actor{PrincipalID: principalID, PlatformRole: "admin:platform"}, platformdomain.CreateTenant{Slug: "created", Name: "Created tenant", Domain: "created.localhost", OwnerEmail: "owner@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	var owners, outbox, events int
	if err := owner.QueryRow(`SELECT count(*) FROM users WHERE tenant_id=$1 AND tenant_role='owner'`, created.ID).Scan(&owners); err != nil {
		t.Fatal(err)
	}
	if err := owner.QueryRow(`SELECT count(*) FROM access_email_outbox WHERE tenant_id=$1`, created.ID).Scan(&outbox); err != nil {
		t.Fatal(err)
	}
	if err := owner.QueryRow(`SELECT count(*) FROM platform_events WHERE subject_id=$1`, created.ID).Scan(&events); err != nil {
		t.Fatal(err)
	}
	if owners != 1 || outbox != 1 || events != 1 {
		t.Fatalf("atomic tenant rows owners=%d outbox=%d events=%d", owners, outbox, events)
	}
	if _, err := owner.Exec(`UPDATE access_email_outbox SET status='processing', attempts=5, lease_expires_at=now()-interval '1 second' WHERE tenant_id=$1`, created.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := NewAccessEmailStore(appPool).Claim(ctx, time.Now(), time.Minute, 5); !errors.Is(err, accessmaildomain.ErrNotFound) {
		t.Fatalf("exhausted lease claim error=%v", err)
	}
	var outboxStatus string
	if err := owner.QueryRow(`SELECT status FROM access_email_outbox WHERE tenant_id=$1`, created.ID).Scan(&outboxStatus); err != nil {
		t.Fatal(err)
	}
	if outboxStatus != "failed" {
		t.Fatalf("exhausted lease status=%q", outboxStatus)
	}
	provisionPool, err := Open(ctx, roleDatabaseURL(t, databaseURL, "rag_provisioner", "rag_provisioner"), 2)
	if err != nil {
		t.Fatal(err)
	}
	defer provisionPool.Close()
	if _, err := NewUserStore(provisionPool).EnsureUser(ctx, authdomain.ProvisioningActor{URI: "spiffe://control.example/provisioner", RequestID: "0123456789abcdef0123456789abcdef"}, authdomain.AccountProvisioning{TenantID: tenantB, UserID: "00000000-0000-0000-0000-000000000204", Email: "managed@example.com", TenantRole: "member", Status: authdomain.AccountActive}, nil); err != nil {
		t.Fatal(err)
	}
	if err := owner.QueryRow(`SELECT count(*) FROM access_email_outbox WHERE tenant_id=$1`, tenantB).Scan(&outbox); err != nil {
		t.Fatal(err)
	}
	if outbox != 0 {
		t.Fatalf("managed provisioning queued %d emails", outbox)
	}
	revoked, accesses, err := NewUserStore(appPool).ResolvePrincipal(ctx, authdomain.Claims{Issuer: "https://issuer.example", Subject: "same-subject", Email: "same@example.com", EmailVerified: true}, "", false, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if revoked.PlatformRole != "" || len(accesses) != 2 {
		t.Fatalf("revoked principal=%+v accesses=%d", revoked, len(accesses))
	}
	identity, err = sessionsStore.IdentityByHostTokenHash(ctx, "app.localhost", "", tokenHash, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if identity.PlatformRole != "" {
		t.Fatalf("existing session retained revoked platform role %q", identity.PlatformRole)
	}
}

func TestIdentityAndOutboxPermissionRepairMigration(t *testing.T) {
	databaseURL := os.Getenv("RAG_TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("RAG_TEST_DATABASE_URL is not set")
	}
	ctx := context.Background()
	engine, owner, err := newMigrationEngine(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.Down(); err != nil && !errors.Is(err, migrate.ErrNoChange) && !errors.Is(err, migrate.ErrNilVersion) {
		t.Fatalf("clear database: %v", err)
	}
	t.Cleanup(func() {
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

	appPool, err := Open(ctx, roleDatabaseURL(t, databaseURL, "rag_app", "rag_app"), 2)
	if err != nil {
		t.Fatal(err)
	}
	defer appPool.Close()
	now := time.Now().UTC()
	principal, _, err := NewUserStore(appPool).ResolvePrincipal(ctx, authdomain.Claims{
		Issuer:        "https://issuer.example",
		Subject:       "new-subject",
		Email:         "new@example.com",
		EmailVerified: true,
	}, "admin:platform", true, now)
	if err != nil {
		t.Fatalf("resolve new principal: %v", err)
	}
	if principal.ID == "" {
		t.Fatal("database did not generate a principal identifier")
	}
	var identityID string
	if err := owner.QueryRow(`SELECT id FROM external_identities WHERE principal_id=$1`, principal.ID).Scan(&identityID); err != nil {
		t.Fatalf("query generated external identity identifier: %v", err)
	}
	if identityID == "" {
		t.Fatal("database did not generate an external identity identifier")
	}
	if err := NewAccessEmailStore(appPool).Purge(ctx, now, now); err != nil {
		t.Fatalf("purge with data-plane role: %v", err)
	}
}

func TestTenantMigrationRLSConstraintsAndRollbackBoundary(t *testing.T) {
	databaseURL := os.Getenv("RAG_TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("RAG_TEST_DATABASE_URL is not set")
	}
	ctx := context.Background()
	engine, owner, err := newMigrationEngine(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.Down(); err != nil && !errors.Is(err, migrate.ErrNoChange) && !errors.Is(err, migrate.ErrNilVersion) {
		t.Fatalf("clear database: %v", err)
	}
	defer func() {
		_, _ = owner.Exec(`UPDATE schema_migrations SET version=4, dirty=false WHERE dirty AND version=3`)
		cleanupTenantData(owner)
		_ = engine.Down()
		_, _ = engine.Close()
		_ = owner.Close()
	}()
	if err := engine.Steps(5); err != nil {
		t.Fatalf("migrate fresh schema through 000005: %v", err)
	}

	app := openRoleDB(t, databaseURL, "rag_app", "rag_app")
	defer app.Close()
	provisioner := openRoleDB(t, databaseURL, "rag_provisioner", "rag_provisioner")
	defer provisioner.Close()
	const tenantA = "00000000-0000-0000-0000-000000000101"
	const tenantB = "00000000-0000-0000-0000-000000000201"
	const orgA = "00000000-0000-0000-0000-000000000102"
	const orgB = "00000000-0000-0000-0000-000000000202"
	const userA = "00000000-0000-0000-0000-000000000103"
	const userB = "00000000-0000-0000-0000-000000000203"
	for _, row := range [][3]string{{tenantA, "a", "Tenant A"}, {tenantB, "b", "Tenant B"}} {
		if _, err := provisioner.Exec(`INSERT INTO tenants(id,slug,name) VALUES($1,$2,$3)`, row[0], row[1], row[2]); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := provisioner.Exec(`INSERT INTO tenant_domains(hostname,tenant_id) VALUES('a.localhost',$1)`, tenantA); err != nil {
		t.Fatal(err)
	}
	ensureTenantFixture(t, provisioner, tenantA, orgA, userA, "a", "same@example.com")
	ensureTenantFixture(t, provisioner, tenantB, orgB, userB, "b", "same@example.com")
	insertIdentity(t, app, tenantA, userA)
	insertIdentity(t, app, tenantB, userB)
	provisionPool, err := Open(ctx, roleDatabaseURL(t, databaseURL, "rag_provisioner", "rag_provisioner"), 2)
	if err != nil {
		t.Fatal(err)
	}
	defer provisionPool.Close()
	if _, err := app.Exec(`SELECT id FROM tenants`); err == nil {
		t.Fatal("data-plane role can list tenant catalog")
	}
	assertDuplicateIdentitiesStayIsolated(t, ctx, databaseURL, tenantA, tenantB, userA, userB)
	if err := engine.Up(); err != nil {
		t.Fatal(err)
	}
	store := NewTenancyStore(provisionPool)
	var before, after time.Time
	if err := provisioner.QueryRow(`SELECT updated_at FROM tenants WHERE id=$1`, tenantA).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if _, err := store.EnsureTenant(ctx, tenantdomain.ProvisioningActor{URI: "spiffe://control.example/provisioner", RequestID: "0123456789abcdef0123456789abcdef"}, tenantdomain.Tenant{ID: tenantA, Slug: "a", Name: "Tenant A", Status: tenantdomain.StatusActive}, nil); err != nil {
		t.Fatal(err)
	}
	if err := provisioner.QueryRow(`SELECT updated_at FROM tenants WHERE id=$1`, tenantA).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if !before.Equal(after) {
		t.Fatalf("no-op changed updated_at: before=%s after=%s", before, after)
	}
	if _, err := store.EnsureTenant(ctx, tenantdomain.ProvisioningActor{URI: "spiffe://control.example/provisioner", RequestID: "0123456789abcdef0123456789abcdef"}, tenantdomain.Tenant{ID: tenantA, Slug: "a", Name: "Tenant A", Status: tenantdomain.StatusSuspended}, nil); err != nil {
		t.Fatal(err)
	}
	var firstSuspension, repeatedSuspension time.Time
	if err := provisioner.QueryRow(`SELECT disabled_at FROM tenants WHERE id=$1`, tenantA).Scan(&firstSuspension); err != nil {
		t.Fatal(err)
	}
	if _, err := store.EnsureTenant(ctx, tenantdomain.ProvisioningActor{URI: "spiffe://control.example/provisioner", RequestID: "0123456789abcdef0123456789abcdef"}, tenantdomain.Tenant{ID: tenantA, Slug: "a", Name: "Tenant A", Status: tenantdomain.StatusSuspended}, nil); err != nil {
		t.Fatal(err)
	}
	if err := provisioner.QueryRow(`SELECT disabled_at FROM tenants WHERE id=$1`, tenantA).Scan(&repeatedSuspension); err != nil {
		t.Fatal(err)
	}
	if !firstSuspension.Equal(repeatedSuspension) {
		t.Fatal("repeated suspension changed disabled_at")
	}
	if _, err := store.EnsureTenant(ctx, tenantdomain.ProvisioningActor{URI: "spiffe://control.example/provisioner", RequestID: "0123456789abcdef0123456789abcdef"}, tenantdomain.Tenant{ID: tenantA, Slug: "a", Name: "Tenant A", Status: tenantdomain.StatusActive}, nil); err != nil {
		t.Fatal(err)
	}

	var count int
	if err := app.QueryRow(`SELECT count(*) FROM users`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("missing context count=%d error=%v", count, err)
	}
	if err := countUsersForTenant(ctx, app, tenantA, &count); err != nil || count != 1 {
		t.Fatalf("tenant A count=%d error=%v", count, err)
	}
	if err := countUsersForTenant(ctx, app, "00000000-0000-0000-0000-000000000999", &count); err != nil || count != 0 {
		t.Fatalf("foreign count=%d error=%v", count, err)
	}
	if err := app.QueryRow(`SELECT count(*) FROM users`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("transaction-local context leaked count=%d error=%v", count, err)
	}
	var resolved string
	if err := app.QueryRow(`SELECT id FROM resolve_active_tenant_by_hostname('a.localhost')`).Scan(&resolved); err != nil || resolved != tenantA {
		t.Fatalf("resolved=%q error=%v", resolved, err)
	}
	if _, err := store.EnsureTenant(ctx, tenantdomain.ProvisioningActor{URI: "spiffe://control.example/provisioner", RequestID: "0123456789abcdef0123456789abcdef"}, tenantdomain.Tenant{ID: tenantA, Slug: "a", Name: "Tenant A", Status: tenantdomain.StatusSuspended}, nil); err != nil {
		t.Fatal(err)
	}
	if err := app.QueryRow(`SELECT id FROM resolve_active_tenant_by_hostname('a.localhost')`).Scan(&resolved); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("suspended tenant resolver error=%v", err)
	}
	if _, err := store.EnsureTenant(ctx, tenantdomain.ProvisioningActor{URI: "spiffe://control.example/provisioner", RequestID: "0123456789abcdef0123456789abcdef"}, tenantdomain.Tenant{ID: tenantA, Slug: "a", Name: "Tenant A", Status: tenantdomain.StatusActive}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := store.EnsureTenantDomain(ctx, tenantdomain.ProvisioningActor{URI: "spiffe://control.example/provisioner", RequestID: "0123456789abcdef0123456789abcdef"}, tenantdomain.TenantDomain{TenantID: tenantA, Hostname: "a.localhost", Status: tenantdomain.StatusSuspended}, nil); err != nil {
		t.Fatal(err)
	}
	if err := app.QueryRow(`SELECT id FROM resolve_active_tenant_by_hostname('a.localhost')`).Scan(&resolved); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("suspended domain resolver error=%v", err)
	}
	if _, err := store.EnsureTenantDomain(ctx, tenantdomain.ProvisioningActor{URI: "spiffe://control.example/provisioner", RequestID: "0123456789abcdef0123456789abcdef"}, tenantdomain.TenantDomain{TenantID: tenantA, Hostname: "a.localhost", Status: tenantdomain.StatusActive}, nil); err != nil {
		t.Fatal(err)
	}

	var wait sync.WaitGroup
	errs := make(chan error, 2)
	for _, tenantID := range []string{tenantA, tenantB} {
		wait.Add(1)
		go func() {
			defer wait.Done()
			var got int
			errs <- countUsersForTenant(ctx, app, tenantID, &got)
			if got != 1 {
				errs <- errors.New("wrong concurrent tenant count")
			}
		}()
	}
	wait.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}

	tx, err := provisioner.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(`SELECT set_config('app.tenant_id',$1,true)`, tenantA); err != nil {
		t.Fatal(err)
	}
	_, err = tx.Exec(`INSERT INTO organization_memberships(tenant_id,organization_id,user_id) VALUES($1,$2,$3)`, tenantA, orgA, userB)
	_ = tx.Rollback()
	if err == nil {
		t.Fatal("cross-tenant membership unexpectedly succeeded")
	}

	assertTenancyStoreConflictSemantics(t, ctx, store, tenantA, tenantB, orgA, orgB, userA, userB)
	assertRolesAndAuditTrail(t, ctx, app, databaseURL, tenantA, tenantB, orgA, userA, userB)

	// Rolling back 000005 is allowed and destroys the audit trail; rolling back
	// 000004 stays refused once tenants exist.
	if err := migrateTestTo(engine, 4); err != nil {
		t.Fatalf("roll back migration 000005: %v", err)
	}
	if err := engine.Steps(-1); err == nil || !strings.Contains(err.Error(), "cannot be rolled back after tenant provisioning") {
		t.Fatalf("down migration error=%v", err)
	}
}

// The audit trail is what turns the tenant role's data-minimization posture
// into something verifiable, so its append-only grants and its tenant isolation
// are asserted directly against the data-plane role.
func assertRolesAndAuditTrail(t *testing.T, ctx context.Context, app *sql.DB, databaseURL, tenantA, tenantB, orgA, userA, userB string) {
	t.Helper()
	// The console runs in the data plane, so these paths are exercised as
	// rag_app rather than as the provisioner.
	pool, err := Open(ctx, roleDatabaseURL(t, databaseURL, "rag_app", "rag_app"), 2)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	store := NewTenancyStore(pool)
	actorA := tenantdomain.Actor{TenantID: tenantA, UserID: userA, TenantRole: tenantdomain.TenantRoleOwner}

	if _, err := store.SetAccountTenantRole(ctx, actorA, userA, tenantdomain.TenantRoleOwner); err != nil {
		t.Fatalf("promote first tenant owner: %v", err)
	}

	// The provisioning path writes the role and the console reads it off the
	// session identity, so it has to survive the account upsert and the session
	// join. This is the chain the CLI relies on to appoint the first owner.
	provisioned, err := NewUserStore(pool).EnsureUser(ctx, authdomain.ProvisioningActor{URI: "spiffe://control.example/provisioner", RequestID: "0123456789abcdef0123456789abcdef"}, authdomain.AccountProvisioning{
		TenantID:   tenantA,
		UserID:     userA,
		Email:      "same@example.com",
		TenantRole: string(tenantdomain.TenantRoleOwner),
		Status:     authdomain.AccountActive,
	}, nil)
	if err != nil || provisioned.TenantRole != string(tenantdomain.TenantRoleOwner) {
		t.Fatalf("provisioned account=%+v error=%v", provisioned, err)
	}

	principal, _, err := NewUserStore(pool).ResolvePrincipal(ctx, authdomain.Claims{Issuer: "https://issuer.example", Subject: "same-subject", Email: "same@example.com", EmailVerified: true}, "", false, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	sessions := NewSessionStore(pool)
	now := time.Now().UTC()
	roleSession := []byte("tenant-role-session-hash-aaaaaaaa")
	if err := sessions.RotateForHost(ctx, principal.ID, "a.localhost", tenantA, "oidc", roleSession, nil, now, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	identity, err := sessions.IdentityByHostTokenHash(ctx, "a.localhost", tenantA, roleSession, now)
	if err != nil || identity.TenantRole != string(tenantdomain.TenantRoleOwner) {
		t.Fatalf("session identity=%+v error=%v", identity, err)
	}
	if _, err := sessions.DeleteForHost(ctx, "a.localhost", roleSession); err != nil {
		t.Fatal(err)
	}
	// The only owner of a tenant cannot step down or be suspended, because that
	// would leave nobody able to restore access.
	if _, err := store.SetAccountTenantRole(ctx, actorA, userA, tenantdomain.TenantRoleMember); !errors.Is(err, tenantdomain.ErrLastOwner) {
		t.Fatalf("last tenant owner demotion error=%v, want last owner", err)
	}
	if _, err := store.SetAccountStatus(ctx, actorA, userA, tenantdomain.StatusSuspended); !errors.Is(err, tenantdomain.ErrLastOwner) {
		t.Fatalf("last tenant owner suspension error=%v, want last owner", err)
	}

	owner := tenantdomain.MembershipChange{
		Membership:   tenantdomain.OrganizationMembership{TenantID: tenantA, OrganizationID: orgA, UserID: userA, Role: tenantdomain.OrganizationRoleOwner, Status: tenantdomain.StatusActive},
		ManageOwners: true,
	}
	if _, err := store.SetOrganizationMembership(ctx, actorA, owner); err != nil {
		t.Fatalf("promote organization owner: %v", err)
	}
	demotion := owner
	demotion.Membership.Role = tenantdomain.OrganizationRoleMember
	if _, err := store.SetOrganizationMembership(ctx, actorA, demotion); !errors.Is(err, tenantdomain.ErrLastOwner) {
		t.Fatalf("last organization owner error=%v, want last owner", err)
	}
	// An actor without ownership authority cannot touch an owner at all, and
	// the stored role is what decides that, not the requested one.
	withoutOwners := demotion
	withoutOwners.ManageOwners = false
	if _, err := store.SetOrganizationMembership(ctx, actorA, withoutOwners); !errors.Is(err, tenantdomain.ErrForbidden) {
		t.Fatalf("demote owner without authority error=%v, want forbidden", err)
	}
	// A membership for a member of another tenant is a missing parent.
	crossTenant := owner
	crossTenant.Membership.UserID = userB
	if _, err := store.SetOrganizationMembership(ctx, actorA, crossTenant); !errors.Is(err, tenantdomain.ErrNotFound) {
		t.Fatalf("cross-tenant membership error=%v, want not found", err)
	}

	created, err := store.CreateOrganization(ctx, actorA, tenantdomain.Organization{TenantID: tenantA, Slug: "console", Name: "Console", Status: tenantdomain.StatusActive})
	if err != nil {
		t.Fatalf("create organization: %v", err)
	}
	if created.ID == "" {
		t.Fatal("the database did not generate an organization identifier")
	}

	events, err := store.ListEvents(ctx, tenantA, 100)
	if err != nil {
		t.Fatal(err)
	}
	recorded := make(map[tenantdomain.EventAction]int, len(events))
	for _, event := range events {
		if event.TenantID != tenantA || (event.ActorUserID != userA && event.ActorURI != "spiffe://control.example/provisioner") {
			t.Fatalf("event=%+v", event)
		}
		recorded[event.Action]++
	}
	for _, action := range []tenantdomain.EventAction{
		tenantdomain.EventAccountTenantRoleChanged,
		tenantdomain.EventMembershipRoleChanged,
		tenantdomain.EventOrganizationCreated,
	} {
		if recorded[action] == 0 {
			t.Errorf("no %q record in the audit trail", action)
		}
	}
	// A refused change must leave nothing behind, so the demotion attempts above
	// contribute no records.
	if recorded[tenantdomain.EventMembershipRoleChanged] != 1 {
		t.Errorf("membership role records=%d, want 1", recorded[tenantdomain.EventMembershipRoleChanged])
	}
	if other, err := store.ListEvents(ctx, tenantB, 100); err != nil || len(other) != 0 {
		t.Fatalf("tenant B saw %d records, error=%v", len(other), err)
	}

	// The data plane appends to the trail and can never rewrite it.
	if err := withTenantSQL(ctx, app, tenantA, `UPDATE tenancy_events SET action = 'tampered'`); err == nil {
		t.Error("the data-plane role updated an audit record")
	}
	if err := withTenantSQL(ctx, app, tenantA, `DELETE FROM tenancy_events`); err == nil {
		t.Error("the data-plane role deleted an audit record")
	}
	var visible int
	if err := withTenantQuery(ctx, app, tenantB, `SELECT count(*) FROM tenancy_events`, &visible); err != nil || visible != 0 {
		t.Fatalf("tenant B row count=%d error=%v", visible, err)
	}
	if err := app.QueryRowContext(ctx, `SELECT count(*) FROM tenancy_events`).Scan(&visible); err != nil || visible != 0 {
		t.Fatalf("missing context row count=%d error=%v", visible, err)
	}

	// The check constraints are the backstop for the role vocabulary.
	if err := withTenantSQL(ctx, app, tenantA, `UPDATE users SET tenant_role = 'root' WHERE tenant_id = '`+tenantA+`'`); err == nil {
		t.Error("an unknown tenant role was stored")
	}
	if err := withTenantSQL(ctx, app, tenantA, `UPDATE organization_memberships SET role = 'root' WHERE tenant_id = '`+tenantA+`'`); err == nil {
		t.Error("an unknown organization role was stored")
	}
}

func withTenantSQL(ctx context.Context, db *sql.DB, tenantID, statement string) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT set_config('app.tenant_id',$1,true)`, tenantID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, statement); err != nil {
		return err
	}
	return tx.Commit()
}

func withTenantQuery(ctx context.Context, db *sql.DB, tenantID, query string, target any) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT set_config('app.tenant_id',$1,true)`, tenantID); err != nil {
		return err
	}
	if err := tx.QueryRowContext(ctx, query).Scan(target); err != nil {
		return err
	}
	return tx.Commit()
}

// The fixture gives both tenants the same email and the same (issuer, subject)
// pair. That must produce two independent accounts and two independent
// sessions, which is the whole point of scoping accounts by tenant.
func assertDuplicateIdentitiesStayIsolated(t *testing.T, ctx context.Context, databaseURL, tenantA, tenantB, userA, userB string) {
	t.Helper()
	pool, err := Open(ctx, roleDatabaseURL(t, databaseURL, "rag_app", "rag_app"), 4)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	users, sessions := NewUserStore(pool), NewSessionStore(pool)

	const issuer, subject, email = "https://issuer.example", "same-subject", "same@example.com"
	for _, tt := range []struct{ tenantID, userID string }{{tenantA, userA}, {tenantB, userB}} {
		byIdentity, err := users.UserByExternalIdentity(ctx, tt.tenantID, issuer, subject)
		if err != nil || byIdentity.ID != tt.userID || byIdentity.TenantID != tt.tenantID {
			t.Fatalf("identity lookup in %s returned %+v error=%v", tt.tenantID, byIdentity, err)
		}
		byEmail, err := users.UserByEmail(ctx, tt.tenantID, email)
		if err != nil || byEmail.ID != tt.userID {
			t.Fatalf("email lookup in %s returned %+v error=%v", tt.tenantID, byEmail, err)
		}
	}

	now := time.Now().UTC().Truncate(time.Second)
	hashA, hashB := []byte("session-hash-aaaaaaaaaaaaaaaaaaaa"), []byte("session-hash-bbbbbbbbbbbbbbbbbbbb")
	if err := sessions.Rotate(ctx, tenantA, userA, "oidc", hashA, nil, now, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := sessions.Rotate(ctx, tenantB, userB, "oidc", hashB, nil, now, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	identityA, err := sessions.IdentityByTokenHash(ctx, tenantA, hashA, now)
	if err != nil || identityA.ID != userA {
		t.Fatalf("session A identity=%+v error=%v", identityA, err)
	}
	if _, err := sessions.IdentityByTokenHash(ctx, tenantB, hashA, now); !errors.Is(err, authdomain.ErrNotFound) {
		t.Fatalf("tenant B resolved tenant A's session: %v", err)
	}
	if _, err := sessions.IdentityByTokenHash(ctx, tenantA, hashB, now); !errors.Is(err, authdomain.ErrNotFound) {
		t.Fatalf("tenant A resolved tenant B's session: %v", err)
	}
	for _, tenantID := range []string{tenantA, tenantB} {
		if _, err := sessions.Delete(ctx, tenantID, hashA); err != nil && !errors.Is(err, authdomain.ErrNotFound) {
			t.Fatal(err)
		}
		if _, err := sessions.Delete(ctx, tenantID, hashB); err != nil && !errors.Is(err, authdomain.ErrNotFound) {
			t.Fatal(err)
		}
	}
}

// The provisioning API maps these store errors straight to status codes, so the
// distinction between a conflict and a missing parent has to be exact.
func assertTenancyStoreConflictSemantics(t *testing.T, ctx context.Context, store *TenancyStore, tenantA, tenantB, orgA, orgB, userA, userB string) {
	t.Helper()
	const spare = "00000000-0000-0000-0000-000000000302"

	// Repeating an identical representation converges instead of failing.
	for range 2 {
		if _, err := store.EnsureOrganization(ctx, tenantdomain.ProvisioningActor{URI: "spiffe://control.example/provisioner", RequestID: "0123456789abcdef0123456789abcdef"}, tenantdomain.Organization{ID: orgA, TenantID: tenantA, Slug: "a", Name: "Organization a", Status: tenantdomain.StatusActive}, nil); err != nil {
			t.Fatalf("repeated organization upsert: %v", err)
		}
		if _, err := store.EnsureOrganizationMembership(ctx, tenantdomain.ProvisioningActor{URI: "spiffe://control.example/provisioner", RequestID: "0123456789abcdef0123456789abcdef"}, tenantdomain.OrganizationMembership{TenantID: tenantA, OrganizationID: orgA, UserID: userA, Role: tenantdomain.OrganizationRoleMember, Status: tenantdomain.StatusActive}, nil); err != nil {
			t.Fatalf("repeated membership upsert: %v", err)
		}
	}

	// A slug already taken by another organization of the same tenant.
	if _, err := store.EnsureOrganization(ctx, tenantdomain.ProvisioningActor{URI: "spiffe://control.example/provisioner", RequestID: "0123456789abcdef0123456789abcdef"}, tenantdomain.Organization{ID: spare, TenantID: tenantA, Slug: "a", Name: "Duplicate", Status: tenantdomain.StatusActive}, nil); !errors.Is(err, tenantdomain.ErrConflict) {
		t.Fatalf("duplicate slug error=%v, want conflict", err)
	}

	// An organization ID that already belongs to another tenant.
	if _, err := store.EnsureOrganization(ctx, tenantdomain.ProvisioningActor{URI: "spiffe://control.example/provisioner", RequestID: "0123456789abcdef0123456789abcdef"}, tenantdomain.Organization{ID: orgB, TenantID: tenantA, Slug: "stolen", Name: "Stolen", Status: tenantdomain.StatusActive}, nil); !errors.Is(err, tenantdomain.ErrConflict) {
		t.Fatalf("cross-tenant organization error=%v, want conflict", err)
	}

	// A hostname that already belongs to another tenant.
	if _, err := store.EnsureTenantDomain(ctx, tenantdomain.ProvisioningActor{URI: "spiffe://control.example/provisioner", RequestID: "0123456789abcdef0123456789abcdef"}, tenantdomain.TenantDomain{TenantID: tenantB, Hostname: "a.localhost", Status: tenantdomain.StatusActive}, nil); !errors.Is(err, tenantdomain.ErrConflict) {
		t.Fatalf("cross-tenant hostname error=%v, want conflict", err)
	}

	// A membership whose organization or member lives in another tenant fails
	// the composite foreign key, which is a missing parent, not a conflict.
	if _, err := store.EnsureOrganizationMembership(ctx, tenantdomain.ProvisioningActor{URI: "spiffe://control.example/provisioner", RequestID: "0123456789abcdef0123456789abcdef"}, tenantdomain.OrganizationMembership{TenantID: tenantA, OrganizationID: orgB, UserID: userA, Role: tenantdomain.OrganizationRoleMember, Status: tenantdomain.StatusActive}, nil); !errors.Is(err, tenantdomain.ErrNotFound) {
		t.Fatalf("cross-tenant organization membership error=%v, want not found", err)
	}
	if _, err := store.EnsureOrganizationMembership(ctx, tenantdomain.ProvisioningActor{URI: "spiffe://control.example/provisioner", RequestID: "0123456789abcdef0123456789abcdef"}, tenantdomain.OrganizationMembership{TenantID: tenantA, OrganizationID: orgA, UserID: userB, Role: tenantdomain.OrganizationRoleMember, Status: tenantdomain.StatusActive}, nil); !errors.Is(err, tenantdomain.ErrNotFound) {
		t.Fatalf("cross-tenant member membership error=%v, want not found", err)
	}

	// Concurrent identical PUTs must all converge rather than deadlock or
	// surface a spurious conflict.
	var wait sync.WaitGroup
	results := make(chan error, 4)
	for range cap(results) {
		wait.Add(1)
		go func() {
			defer wait.Done()
			_, err := store.EnsureOrganization(ctx, tenantdomain.ProvisioningActor{URI: "spiffe://control.example/provisioner", RequestID: "0123456789abcdef0123456789abcdef"}, tenantdomain.Organization{ID: orgA, TenantID: tenantA, Slug: "a", Name: "Organization a", Status: tenantdomain.StatusActive}, nil)
			results <- err
		}()
	}
	wait.Wait()
	close(results)
	for err := range results {
		if err != nil {
			t.Fatalf("concurrent upsert: %v", err)
		}
	}
}

func openRoleDB(t *testing.T, databaseURL, username, password string) *sql.DB {
	t.Helper()
	parsed, err := url.Parse(databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	parsed.User = url.UserPassword(username, password)
	db, err := sql.Open("pgx", parsed.String())
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Ping(); err != nil {
		t.Fatal(err)
	}
	return db
}

func roleDatabaseURL(t *testing.T, databaseURL, username, password string) string {
	t.Helper()
	parsed, err := url.Parse(databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	parsed.User = url.UserPassword(username, password)
	return parsed.String()
}

func ensureTenantFixture(t *testing.T, db *sql.DB, tenantID, organizationID, userID, slug, email string) {
	t.Helper()
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err = tx.Exec(`SELECT set_config('app.tenant_id',$1,true)`, tenantID); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(`INSERT INTO organizations(id,tenant_id,slug,name) VALUES($1,$2,$3,$4)`, organizationID, tenantID, slug, "Organization "+slug); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(`INSERT INTO users(id,tenant_id,email) VALUES($1,$2,$3)`, userID, tenantID, email); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(`INSERT INTO organization_memberships(tenant_id,organization_id,user_id) VALUES($1,$2,$3)`, tenantID, organizationID, userID); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func insertIdentity(t *testing.T, db *sql.DB, tenantID, userID string) {
	t.Helper()
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err = tx.Exec(`SELECT set_config('app.tenant_id',$1,true)`, tenantID); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(`INSERT INTO external_identities(tenant_id,user_id,issuer,subject) VALUES($1,$2,'https://issuer.example','same-subject')`, tenantID, userID); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func countUsersForTenant(ctx context.Context, db *sql.DB, tenantID string, count *int) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `SELECT set_config('app.tenant_id',$1,true)`, tenantID); err != nil {
		return err
	}
	if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM users`).Scan(count); err != nil {
		return err
	}
	return tx.Commit()
}

func cleanupTenantData(db *sql.DB) {
	// A non-superuser owner only sees forced-RLS rows under their tenant context.
	var tenantIDs []string
	if rows, err := db.Query(`SELECT id::text FROM tenants`); err == nil {
		for rows.Next() {
			var id string
			if rows.Scan(&id) == nil {
				tenantIDs = append(tenantIDs, id)
			}
		}
		_ = rows.Close()
	}
	forced := map[string]bool{}
	if rows, err := db.Query(`SELECT relname FROM pg_class WHERE relnamespace = 'public'::regnamespace AND relforcerowsecurity`); err == nil {
		for rows.Next() {
			var table string
			if rows.Scan(&table) == nil {
				forced[table] = true
			}
		}
		_ = rows.Close()
	}
	// Errors are ignored: cleanup runs at several migration versions.
	for _, table := range []string{"plugin_activation_events", "plugin_activations", "plugin_offer_tenants", "plugin_offers", "plugin_role_grants", "plugin_instance_secrets", "plugin_instance_configs", "plugin_secrets", "plugin_configs", "collection_grants", "collection_documents", "collections", "indexing_tasks", "organization_index_profiles", "team_memberships", "teams", "resource_deletions", "resource_purge_events", "tenancy_events", "platform_events", "session_handoffs", "auth_requests", "sessions", "organization_memberships", "organizations", "users", "external_identities", "principals", "tenant_domains", "tenants"} {
		if !forced[table] {
			_, _ = db.Exec(`DELETE FROM ` + table)
			continue
		}
		for _, tenantID := range tenantIDs {
			_ = withTenantSQL(context.Background(), db, tenantID, `DELETE FROM `+table)
		}
	}
}

func assertSecurityHardeningSchema(t *testing.T, db *sql.DB, present bool) {
	t.Helper()
	for table, column := range map[string]string{
		"auth_requests": "browser_binding_hash",
		"users":         "disabled_at",
	} {
		var exists bool
		if err := db.QueryRowContext(context.Background(), `
			SELECT EXISTS (
				SELECT 1 FROM information_schema.columns
				WHERE table_schema = 'public' AND table_name = $1 AND column_name = $2
			)`, table, column).Scan(&exists); err != nil {
			t.Fatalf("inspect %s.%s: %v", table, column, err)
		}
		if exists != present {
			t.Errorf("%s.%s present = %v, want %v", table, column, exists, present)
		}
	}
	var indexExists bool
	if err := db.QueryRowContext(context.Background(), `
		SELECT EXISTS (
			SELECT 1 FROM pg_indexes
			WHERE schemaname = 'public' AND indexname = 'sessions_expires_at_idx'
		)`).Scan(&indexExists); err != nil {
		t.Fatalf("inspect sessions expiry index: %v", err)
	}
	if indexExists != present {
		t.Errorf("sessions_expires_at_idx present = %v, want %v", indexExists, present)
	}
}

func assertMigrationRows(t *testing.T, db *sql.DB, identityTable, requestTable string, providerColumn bool) {
	t.Helper()
	var identities, sessions, requests int
	if err := db.QueryRowContext(context.Background(), "SELECT count(*) FROM "+identityTable).Scan(&identities); err != nil {
		t.Fatalf("count identities: %v", err)
	}
	if err := db.QueryRowContext(context.Background(), "SELECT count(*) FROM sessions").Scan(&sessions); err != nil {
		t.Fatalf("count sessions: %v", err)
	}
	if err := db.QueryRowContext(context.Background(), "SELECT count(*) FROM "+requestTable).Scan(&requests); err != nil {
		t.Fatalf("count requests: %v", err)
	}
	if identities != 1 || sessions != 1 || requests != 0 {
		t.Errorf("rows after migration: identities=%d sessions=%d requests=%d", identities, sessions, requests)
	}
	if providerColumn {
		var providerID string
		if err := db.QueryRowContext(context.Background(), "SELECT provider_id FROM sessions").Scan(&providerID); err != nil {
			t.Fatalf("read session provider: %v", err)
		}
		if providerID != "oidc" {
			t.Errorf("provider_id = %q, want oidc", providerID)
		}
	}
}

func migrateTestTo(engine migrationEngine, target uint) error {
	version, _, err := engine.Version()
	if err != nil {
		return err
	}
	if version == target {
		return nil
	}
	return engine.Steps(int(target) - int(version))
}
