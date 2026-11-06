//go:build integration

package persistence

import (
	"database/sql"
	"os"
	"testing"
	"time"

	authdomain "github.com/kvitrvn/go-saas/internal/core/auth/domain"
	platformdomain "github.com/kvitrvn/go-saas/internal/core/platform/domain"
)

// The restricted cluster runs migrations as a NOSUPERUSER NOBYPASSRLS owner,
// so forced RLS binds the owner-run principal functions as in production.
func TestRestrictedOwnerResolvesPrincipalsAcrossTenants(t *testing.T) {
	databaseURL := os.Getenv("GO_SAAS_TEST_RESTRICTED_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("GO_SAAS_TEST_RESTRICTED_DATABASE_URL is not set")
	}
	fixture := newPlatformStoreFixtureAt(t, databaseURL)
	ctx := t.Context()
	owner := fixture.owner

	var superuser, bypassRLS bool
	if err := owner.QueryRowContext(ctx, `SELECT rolsuper, rolbypassrls FROM pg_roles WHERE rolname = current_user`).
		Scan(&superuser, &bypassRLS); err != nil {
		t.Fatal(err)
	}
	if superuser || bypassRLS {
		t.Fatalf("migration owner superuser=%t bypassrls=%t, want a restricted owner", superuser, bypassRLS)
	}

	const memberEmail = "member@example.com"
	actor := platformdomain.Actor{PrincipalID: fixture.actor.ID, PlatformRole: fixture.actor.PlatformRole}
	var tenantIDs []string
	for _, slug := range []string{"restricted-a", "restricted-b"} {
		created, err := fixture.store.CreateTenant(ctx, actor, platformdomain.CreateTenant{
			Slug:       slug,
			Name:       "Tenant " + slug,
			Domain:     slug + ".localhost",
			OwnerEmail: memberEmail,
		})
		if err != nil {
			t.Fatalf("create tenant %s: %v", slug, err)
		}
		tenantIDs = append(tenantIDs, created.ID)
	}
	tenantA, tenantB := tenantIDs[0], tenantIDs[1]

	member, accesses, err := fixture.userStore.ResolvePrincipal(ctx, authdomain.Claims{
		Issuer:        "https://issuer.example",
		Subject:       "restricted-member",
		Email:         memberEmail,
		EmailVerified: true,
	}, "", false, time.Now().UTC())
	if err != nil {
		t.Fatalf("resolve member across tenants: %v", err)
	}
	userByTenant := map[string]string{}
	for _, access := range accesses {
		userByTenant[access.TenantID] = access.UserID
	}
	if len(accesses) != 2 || userByTenant[tenantA] == "" || userByTenant[tenantB] == "" {
		t.Fatalf("member accesses=%+v, want accounts in %s and %s", accesses, tenantA, tenantB)
	}

	appPool, err := Open(ctx, roleDatabaseURL(t, databaseURL, "go_saas_app", "go_saas_app"), 2)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(appPool.Close)
	var resolved int
	if err := appPool.QueryRow(ctx, `SELECT count(*) FROM resolve_active_principal_account($1, $2)`, member.ID, tenantA).
		Scan(&resolved); err != nil || resolved != 1 {
		t.Fatalf("resolve active account count=%d err=%v", resolved, err)
	}

	stale := time.Now().UTC().Add(-48 * time.Hour)
	cutoff := time.Now().UTC().Add(-24 * time.Hour)
	orphan := insertStalePrincipal(t, owner, "orphan-purge@example.com", stale)
	backdatePrincipal(t, owner, member.ID, stale)
	if err := NewAccessEmailStore(appPool).Purge(ctx, cutoff, cutoff); err != nil {
		t.Fatalf("purge access data: %v", err)
	}
	assertOrphanPurgeKeptLinkedPrincipal(t, owner, member.ID, orphan, tenantA, tenantB)

	// A tenant context would narrow the owner's view and lose linked principals.
	for statement, arg := range map[string]any{
		`SELECT delete_orphan_principals($1)`:                           cutoff,
		`SELECT attach_principal_accounts($1, 'member@example.com')`:    member.ID,
		`SELECT count(*) FROM list_active_principal_tenants($1)`:        member.ID,
		`SELECT count(*) FROM resolve_active_principal_account($1, $1)`: member.ID,
	} {
		scoped, err := appPool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		_, err = scoped.Exec(ctx, `SELECT set_config('app.tenant_id', $1, true)`, tenantA)
		if err == nil {
			_, err = scoped.Exec(ctx, statement, arg)
		}
		_ = scoped.Rollback(ctx)
		if !pgCode(err, "55000") {
			t.Fatalf("%s inside tenant transaction err=%v, want 55000", statement, err)
		}
	}

	webhookPool, err := Open(ctx, roleDatabaseURL(t, databaseURL, "go_saas_webhook", "go_saas_webhook"), 2)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(webhookPool.Close)
	orphan = insertStalePrincipal(t, owner, "orphan-maintenance@example.com", stale)
	backdatePrincipal(t, owner, member.ID, stale)
	if err := NewWebhookStore(webhookPool).Maintain(ctx, cutoff, cutoff, cutoff, cutoff); err != nil {
		t.Fatalf("maintain webhook history: %v", err)
	}
	assertOrphanPurgeKeptLinkedPrincipal(t, owner, member.ID, orphan, tenantA, tenantB)

	for role, want := range map[string]string{"go_saas_app": "", "go_saas_provisioner": "", "go_saas_webhook": "42501"} {
		db := openRoleDB(t, databaseURL, role, role)
		var visible int
		err := db.QueryRowContext(ctx, `SELECT count(*) FROM users`).Scan(&visible)
		if want != "" {
			if !pgCode(err, want) {
				t.Errorf("%s unscoped users read err=%v, want %s", role, err, want)
			}
		} else if err != nil || visible != 0 {
			t.Errorf("%s unscoped users visible=%d err=%v, want 0", role, visible, err)
		}
		_ = db.Close()
		var inherits bool
		if err := owner.QueryRowContext(ctx, `SELECT pg_has_role($1, 'go_saas', 'USAGE')`, role).Scan(&inherits); err != nil || inherits {
			t.Errorf("%s has go_saas privileges=%t err=%v", role, inherits, err)
		}
	}

	var unscoped int
	if err := owner.QueryRowContext(ctx, `SELECT count(*) FROM users`).Scan(&unscoped); err != nil || unscoped != 2 {
		t.Fatalf("owner unscoped users=%d err=%v, want both tenant accounts", unscoped, err)
	}
	var foreign int
	if err := withTenantQuery(ctx, owner, tenantA, `SELECT count(*) FROM users WHERE tenant_id <> current_setting('app.tenant_id')::uuid`, &foreign); err != nil || foreign != 0 {
		t.Fatalf("owner scoped to tenant A sees %d foreign accounts err=%v", foreign, err)
	}
	if _, err := owner.ExecContext(ctx, `INSERT INTO users (id, tenant_id, email) VALUES (gen_random_uuid(), $1, 'unscoped@example.com')`, tenantA); !pgCode(err, "42501") {
		t.Fatalf("owner unscoped insert err=%v, want row-level security violation", err)
	}
	tx, err := owner.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	result, err := tx.ExecContext(ctx, `DELETE FROM users`)
	if err != nil {
		t.Fatal(err)
	}
	if deleted, _ := result.RowsAffected(); deleted != 0 {
		t.Fatalf("owner unscoped delete removed %d accounts", deleted)
	}
	_ = tx.Rollback()

	provisioner := openRoleDB(t, databaseURL, "go_saas_provisioner", "go_saas_provisioner")
	defer provisioner.Close()
	_, err = provisioner.ExecContext(ctx, `SELECT schedule_resource_deletion('member', $1, $2, 'urn:go-saas:test', '0123456789abcdef0123456789abcdef', 3600)`,
		tenantA, userByTenant[tenantB])
	if !pgCode(err, "P7504") {
		t.Fatalf("schedule foreign member deletion err=%v, want resource not found", err)
	}
}

func insertStalePrincipal(t *testing.T, owner *sql.DB, email string, at time.Time) string {
	t.Helper()
	var id string
	if err := owner.QueryRowContext(t.Context(), `INSERT INTO principals (email, created_at, updated_at) VALUES ($1, $2, $2) RETURNING id`, email, at).
		Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func backdatePrincipal(t *testing.T, owner *sql.DB, principalID string, at time.Time) {
	t.Helper()
	if _, err := owner.ExecContext(t.Context(), `UPDATE principals SET updated_at = $2 WHERE id = $1`, principalID, at); err != nil {
		t.Fatal(err)
	}
}

func assertOrphanPurgeKeptLinkedPrincipal(t *testing.T, owner *sql.DB, linked, orphan string, tenantIDs ...string) {
	t.Helper()
	ctx := t.Context()
	var linkedCount, orphanCount int
	if err := owner.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE id = $1), count(*) FILTER (WHERE id = $2) FROM principals`, linked, orphan).
		Scan(&linkedCount, &orphanCount); err != nil {
		t.Fatal(err)
	}
	if linkedCount != 1 || orphanCount != 0 {
		t.Fatalf("after orphan purge linked=%d orphan=%d, want 1 and 0", linkedCount, orphanCount)
	}
	for _, tenantID := range tenantIDs {
		tx, err := owner.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		var accounts int
		if _, err = tx.ExecContext(ctx, `SELECT set_config('app.tenant_id', $1, true)`, tenantID); err == nil {
			err = tx.QueryRowContext(ctx, `SELECT count(*) FROM users WHERE principal_id = $1`, linked).Scan(&accounts)
		}
		_ = tx.Rollback()
		if err != nil || accounts != 1 {
			t.Fatalf("tenant %s accounts linked to principal=%d err=%v, want 1", tenantID, accounts, err)
		}
	}
}
