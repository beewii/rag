//go:build integration

package persistence

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/kvitrvn/go-saas/internal/adapter/driven/persistence/migrations"
	authdomain "github.com/kvitrvn/go-saas/internal/core/auth/domain"
	"github.com/kvitrvn/go-saas/internal/core/tenancy/domain"
)

func TestProvisionedIdentityBindingAndConflicts(t *testing.T) {
	f := newPlatformStoreFixture(t)
	ctx := t.Context()
	pool := journalPool(t, f, "go_saas_provisioner")
	users, tenants, reads := NewUserStore(pool), NewTenancyStore(pool), NewProvisioningReadStore(pool)
	const tenantID = "95000000-0000-0000-0000-000000000001"
	const otherTenantID = "95000000-0000-0000-0000-000000000002"
	const memberID = "95000000-0000-0000-0000-000000000003"
	const otherMemberID = "95000000-0000-0000-0000-000000000004"
	for i, id := range []string{tenantID, otherTenantID} {
		if _, err := tenants.EnsureTenant(ctx, journalActor, domain.Tenant{ID: id, Slug: fmt.Sprintf("identity-%d", i), Name: "Identity", Status: domain.StatusActive}, nil); err != nil {
			t.Fatal(err)
		}
	}
	actor := authdomain.ProvisioningActor(journalActor)
	key := &authdomain.ExternalIdentity{Issuer: "https://issuer.example/realm/", Subject: "Subject-Exact"}
	account := authdomain.AccountProvisioning{TenantID: tenantID, UserID: memberID, Email: f.actor.Email, TenantRole: "owner", Status: authdomain.AccountActive, Identity: key}
	first, err := users.EnsureUser(ctx, actor, account, nil)
	if err != nil || first.ProvisionedIdentity == nil || *first.ProvisionedIdentity != *key {
		t.Fatalf("create explicit identity: %v %v", first, err)
	}
	var principalID string
	var noVerifiedEmail bool
	if err := f.owner.QueryRowContext(ctx, `SELECT p.id, p.email IS NULL FROM users u JOIN principals p ON p.id=u.principal_id WHERE u.id=$1`, memberID).Scan(&principalID, &noVerifiedEmail); err != nil || !noVerifiedEmail || principalID == f.actor.ID {
		t.Fatalf("contact email was used as identity evidence: %v", err)
	}
	// A different person's verified contact email must not take the explicit account.
	if _, accesses, err := f.userStore.ResolvePrincipal(ctx, authdomain.Claims{Issuer: "https://issuer.example", Subject: "platform-admin", Email: f.actor.Email, EmailVerified: true}, "admin:platform", true, time.Now()); err != nil || len(accesses) != 0 {
		t.Fatalf("email fallback bypassed explicit identity: %v %v", accesses, err)
	}
	// Known provider identity needs neither a matching nor a verified email claim.
	claims := authdomain.Claims{Issuer: key.Issuer, Subject: key.Subject, Email: "unverified-different@example.test"}
	principal, accesses, err := f.userStore.ResolvePrincipal(ctx, claims, "", false, time.Now())
	if err != nil || principal.ID != principalID || principal.Email != "" || len(accesses) != 1 || accesses[0].UserID != memberID {
		t.Fatalf("explicit identity did not grant account: %v %v", accesses, err)
	}
	sessions := NewSessionStore(f.store.pool)
	token := []byte("explicit-principal-session-token")
	now := time.Now()
	if err := sessions.RotateForHost(ctx, principalID, "app.localhost", tenantID, "oidc", token, nil, now, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if identity, err := sessions.IdentityByHostTokenHash(ctx, "app.localhost", "", token, now); err != nil || identity.ID != memberID {
		t.Fatalf("email-less principal session: %v %v", identity, err)
	}
	stored, err := reads.ReadMember(ctx, tenantID, memberID)
	if err != nil || stored.IdentityIssuer != key.Issuer || stored.IdentitySubject != key.Subject || !stored.UpdatedAt.Equal(first.UpdatedAt) {
		t.Fatalf("read/sign-in version mismatch: %v %v", stored, err)
	}
	items, err := reads.ListProvisioningMembers(ctx, tenantID, domain.ReadPage{Limit: 10})
	if err != nil || len(items) != 1 || items[0] != stored {
		t.Fatalf("list identity mismatch: %v %v", items, err)
	}
	if _, err := reads.ReadMember(ctx, otherTenantID, memberID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("cross-tenant identity read: %v", err)
	}
	// A global principal may have one account in each tenant, even with different contact emails.
	other := account
	other.TenantID, other.UserID, other.Email = otherTenantID, otherMemberID, "other-contact@example.test"
	if _, err := users.EnsureUser(ctx, actor, other, nil); err != nil {
		t.Fatal(err)
	}
	duplicate := other
	duplicate.TenantID = tenantID
	duplicate.UserID = "95000000-0000-0000-0000-000000000005"
	if _, err := users.EnsureUser(ctx, actor, duplicate, nil); !errors.Is(err, authdomain.ErrPrincipalConflict) {
		t.Fatalf("duplicate principal accepted: %v", err)
	}
	// Rejected writes also roll back global identity/principal creation and publication.
	snapshot := func() string {
		t.Helper()
		var value string
		if err := f.owner.QueryRowContext(ctx, `SELECT json_build_array((SELECT count(*) FROM principals),(SELECT count(*) FROM external_identities),(SELECT count(*) FROM change_publication))::text`).Scan(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	before := snapshot()
	conflicting := account
	conflicting.Identity = &authdomain.ExternalIdentity{Issuer: key.Issuer, Subject: "different-person"}
	conflicting.Email = "different-person@example.test"
	if _, err := users.EnsureUser(ctx, actor, conflicting, nil); !errors.Is(err, authdomain.ErrIdentityConflict) {
		t.Fatalf("identity replacement accepted: %v", err)
	}
	if _, err := users.EnsureUser(ctx, actor, conflicting, &authdomain.WriteCondition{}); !errors.Is(err, authdomain.ErrPreconditionFailed) {
		t.Fatalf("stale identity write: %v", err)
	}
	conflicting.UserID = duplicate.UserID
	invalidActor := actor
	invalidActor.RequestID = "invalid"
	if _, err := users.EnsureUser(ctx, invalidActor, conflicting, nil); err == nil {
		t.Fatal("invalid audit accepted")
	}
	if after := snapshot(); after != before {
		t.Fatalf("rejected identity write leaked state: %s != %s", after, before)
	}
	// Repeated identity PUT is a no-op. Changing only contact email keeps the explicit principal.
	retry, err := users.EnsureUser(ctx, actor, account, nil)
	if err != nil || !retry.UpdatedAt.Equal(first.UpdatedAt) || snapshot() != before {
		t.Fatalf("identity retry not idempotent: %v", err)
	}
	account.Email = "new-contact@example.test"
	changed, err := users.EnsureUser(ctx, actor, account, nil)
	if err != nil || changed.UpdatedAt.Equal(first.UpdatedAt) {
		t.Fatalf("explicit contact email change: %v", err)
	}
	if identity, err := sessions.IdentityByHostTokenHash(ctx, "app.localhost", tenantID, token, now); err != nil || identity.ID != memberID {
		t.Fatalf("contact email change detached explicit identity: %v", err)
	}
	// Omitting identity removes the declaration and link, restoring verified-email fallback.
	account.Identity = nil
	removed, err := users.EnsureUser(ctx, actor, account, nil)
	if err != nil || removed.ProvisionedIdentity != nil || removed.UpdatedAt.Equal(changed.UpdatedAt) {
		t.Fatalf("identity removal: %v %v", removed, err)
	}
	if _, err := sessions.IdentityByHostTokenHash(ctx, "app.localhost", tenantID, token, now); !errors.Is(err, authdomain.ErrNotFound) {
		t.Fatalf("removed declaration kept session access: %v", err)
	}
	if _, accesses, err := f.userStore.ResolvePrincipal(ctx, claims, "", false, now); err != nil || len(accesses) != 1 || accesses[0].TenantID != otherTenantID {
		t.Fatalf("removed identity regained account: %v %v", accesses, err)
	}
	if _, accesses, err := f.userStore.ResolvePrincipal(ctx, authdomain.Claims{Issuer: key.Issuer, Subject: "email-fallback", Email: account.Email, EmailVerified: true}, "", false, now); err != nil || len(accesses) != 1 || accesses[0].UserID != memberID {
		t.Fatalf("email fallback not restored: %v %v", accesses, err)
	}
	// The provisioner has no unrestricted identity writes; the public role cannot assert identities.
	if _, err := pool.Exec(ctx, `INSERT INTO principals (email) VALUES (NULL)`); err == nil {
		t.Fatal("provisioner has unrestricted principal writes")
	}
	if _, err := f.store.pool.Exec(ctx, `SELECT provision_identity('https://issuer.example', 'forbidden')`); err == nil {
		t.Fatal("public role can assert an identity")
	}
}

func TestProvisionedIdentityMigrationBoundaries(t *testing.T) {
	f := newPlatformStoreFixture(t)
	ctx := t.Context()
	up, err := migrations.Files.ReadFile("000012_provisioned_identities.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	down, err := migrations.Files.ReadFile("000012_provisioned_identities.down.sql")
	if err != nil {
		t.Fatal(err)
	}
	pool := journalPool(t, f, "go_saas_provisioner")
	const tenantID = "98000000-0000-0000-0000-000000000001"
	const memberID = "98000000-0000-0000-0000-000000000002"
	if _, err := NewTenancyStore(pool).EnsureTenant(ctx, journalActor, domain.Tenant{ID: tenantID, Slug: "migration-identity", Name: "Migration", Status: domain.StatusActive}, nil); err != nil {
		t.Fatal(err)
	}
	key := &authdomain.ExternalIdentity{Issuer: "https://issuer.example", Subject: "migration-identity"}
	if _, err := NewUserStore(pool).EnsureUser(ctx, authdomain.ProvisioningActor(journalActor), authdomain.AccountProvisioning{TenantID: tenantID, UserID: memberID, Email: "contact@example.test", TenantRole: "member", Status: authdomain.AccountActive, Identity: key}, nil); err != nil {
		t.Fatal(err)
	}
	tx, err := f.owner.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, string(down)); err == nil {
		t.Error("rollback silently discarded an email-less identity")
	}
	_ = tx.Rollback()
	principal, _, err := f.userStore.ResolvePrincipal(ctx, authdomain.Claims{Issuer: key.Issuer, Subject: key.Subject, Email: "verified@example.test", EmailVerified: true}, "", false, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	tx, err = f.owner.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, string(down)); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, string(up)); err != nil {
		t.Fatal(err)
	}
	var preserved bool
	if err := tx.QueryRowContext(ctx, `SELECT principal_id=$2 AND identity_issuer IS NULL FROM users WHERE id=$1`, memberID, principal.ID).Scan(&preserved); err != nil || !preserved {
		t.Fatalf("migration round trip changed principal access: %v", err)
	}
	if _, err := tx.ExecContext(ctx, string(down)); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO users (id,tenant_id,email,tenant_role,principal_id) VALUES (gen_random_uuid(),$1,'duplicate@example.test','member',$2)`, tenantID, principal.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, string(up)); !isUnique(err) {
		t.Fatalf("ambiguous legacy binding not rejected: %v", err)
	}
}

func TestVerifiedEmailChangeCannotAttachSecondAccountInTenant(t *testing.T) {
	f := newPlatformStoreFixture(t)
	pool := journalPool(t, f, "go_saas_provisioner")
	ctx := t.Context()
	const tenantID = "99000000-0000-0000-0000-000000000001"
	if _, err := NewTenancyStore(pool).EnsureTenant(ctx, journalActor, domain.Tenant{ID: tenantID, Slug: "email-uniqueness", Name: "Email", Status: domain.StatusActive}, nil); err != nil {
		t.Fatal(err)
	}
	for i, email := range []string{"first@example.test", "second@example.test"} {
		if _, err := NewUserStore(pool).EnsureUser(ctx, authdomain.ProvisioningActor(journalActor), authdomain.AccountProvisioning{TenantID: tenantID, UserID: fmt.Sprintf("99000000-0000-0000-0000-%012d", i+2), Email: email, TenantRole: "member", Status: authdomain.AccountActive}, nil); err != nil {
			t.Fatal(err)
		}
	}
	claims := authdomain.Claims{Issuer: "https://issuer.example", Subject: "email-change", Email: "first@example.test", EmailVerified: true}
	first, accesses, err := f.userStore.ResolvePrincipal(ctx, claims, "", false, time.Now())
	if err != nil || len(accesses) != 1 {
		t.Fatalf("initial binding: %v %v", accesses, err)
	}
	originalAccount := accesses[0].UserID
	claims.Email = "second@example.test"
	second, accesses, err := f.userStore.ResolvePrincipal(ctx, claims, "", false, time.Now())
	if err != nil || second.ID != first.ID || len(accesses) != 1 || accesses[0].UserID != originalAccount {
		t.Fatalf("email change gained another account: %v %v", accesses, err)
	}
}

func TestConcurrentProvisioningOfOneIdentity(t *testing.T) {
	f := newPlatformStoreFixture(t)
	pool := journalPool(t, f, "go_saas_provisioner")
	users := NewUserStore(pool)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	identity := &authdomain.ExternalIdentity{Issuer: "https://issuer.example", Subject: "concurrent-subject"}
	accounts := make([]authdomain.AccountProvisioning, 4)
	for i := range accounts {
		id := fmt.Sprintf("96000000-0000-0000-0000-%012d", i+1)
		if _, err := NewTenancyStore(pool).EnsureTenant(ctx, journalActor, domain.Tenant{ID: id, Slug: fmt.Sprintf("concurrent-%d", i), Name: "Concurrent", Status: domain.StatusActive}, nil); err != nil {
			t.Fatal(err)
		}
		accounts[i] = authdomain.AccountProvisioning{TenantID: id, UserID: fmt.Sprintf("97000000-0000-0000-0000-%012d", i+1), Email: "contact@example.test", TenantRole: "member", Status: authdomain.AccountActive, Identity: identity}
	}
	start, results := make(chan struct{}), make(chan error, len(accounts))
	for _, account := range accounts {
		go func() {
			<-start
			_, err := users.EnsureUser(ctx, authdomain.ProvisioningActor(journalActor), account, nil)
			results <- err
		}()
	}
	close(start)
	for range accounts {
		if err := <-results; err != nil {
			t.Error(err)
		}
	}
	var principals, links int
	if err := f.owner.QueryRowContext(ctx, `SELECT count(DISTINCT principal_id), count(*) FROM users`).Scan(&principals, &links); err != nil || principals != 1 || links != len(accounts) {
		t.Fatalf("racing identity creation split principals: %d %d %v", principals, links, err)
	}
	var total int
	if err := f.owner.QueryRowContext(ctx, `SELECT count(*) FROM principals WHERE email IS NULL`).Scan(&total); err != nil || total != 1 {
		t.Fatalf("orphan principals from racing creation: %d %v", total, err)
	}
}
