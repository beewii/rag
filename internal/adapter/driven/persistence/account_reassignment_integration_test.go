//go:build integration

package persistence

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"testing"
	"time"

	authdomain "github.com/beewii/rag/internal/core/auth/domain"
	authservice "github.com/beewii/rag/internal/core/auth/service"
	"github.com/beewii/rag/internal/core/tenancy/domain"
)

func TestMemberEmailChangeRevokesOnlyReassignedAccount(t *testing.T) {
	f := newPlatformStoreFixture(t)
	ctx := t.Context()
	pool := journalPool(t, f, "rag_provisioner")
	tenants, users := NewTenancyStore(pool), NewUserStore(pool)
	sessions, handoffs := NewSessionStore(f.store.pool), NewHandoffStore(f.store.pool)
	service, err := authservice.New(authservice.Dependencies{
		Users: users, Sessions: sessions, Handoffs: handoffs, AuthRequests: NewAuthRequestStore(f.store.pool),
	}, time.Hour, time.Minute, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	const tenantID = "93000000-0000-0000-0000-000000000001"
	const otherTenantID = "93000000-0000-0000-0000-000000000002"
	const memberID = "93000000-0000-0000-0000-000000000003"
	const otherMemberID = "93000000-0000-0000-0000-000000000004"
	actor := authdomain.ProvisioningActor(journalActor)
	account := authdomain.AccountProvisioning{TenantID: tenantID, UserID: memberID, Email: "original@example.test", TenantRole: "owner", Status: authdomain.AccountActive}
	for _, tenant := range []domain.Tenant{
		{ID: tenantID, Slug: "reassigned", Name: "Reassigned", Status: domain.StatusActive},
		{ID: otherTenantID, Slug: "retained", Name: "Retained", Status: domain.StatusActive},
	} {
		if _, err := tenants.EnsureTenant(ctx, journalActor, tenant, nil); err != nil {
			t.Fatal(err)
		}
	}
	first, err := users.EnsureUser(ctx, actor, account, nil)
	if err != nil {
		t.Fatal(err)
	}
	other := account
	other.TenantID, other.UserID = otherTenantID, otherMemberID
	if _, err := users.EnsureUser(ctx, actor, other, nil); err != nil {
		t.Fatal(err)
	}
	claims := authdomain.Claims{Issuer: "https://issuer.example", Subject: "original", Email: account.Email, EmailVerified: true}
	principal, accesses, err := f.userStore.ResolvePrincipal(ctx, claims, "", false, time.Now())
	if err != nil || len(accesses) != 2 {
		t.Fatalf("initial access: %v %v", accesses, err)
	}
	now := time.Now()
	baseToken, tenantToken, otherToken := sha256.Sum256([]byte("base")), sha256.Sum256([]byte("tenant")), sha256.Sum256([]byte("other"))
	for _, session := range []struct {
		host, tenant string
		token        []byte
	}{
		{"app.localhost", tenantID, baseToken[:]},
		{"reassigned.localhost", tenantID, tenantToken[:]},
		{"retained.localhost", otherTenantID, otherToken[:]},
	} {
		if err := sessions.RotateForHost(ctx, principal.ID, session.host, session.tenant, "oidc", session.token, nil, now, now.Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	code, binding := sha256.Sum256([]byte("handoff code")), sha256.Sum256([]byte("handoff binding"))
	codeHash, bindingHash := sha256.Sum256(code[:]), sha256.Sum256(binding[:])
	if err := handoffs.Create(ctx, tenantID, "reassigned.localhost", principal.ID, "oidc", codeHash[:], bindingHash[:], now.Add(time.Minute), now); err != nil {
		t.Fatal(err)
	}
	assertLink := func(want string) {
		t.Helper()
		var got string
		if err := f.owner.QueryRowContext(ctx, `SELECT COALESCE(principal_id::text, '') FROM users WHERE id=$1`, memberID).Scan(&got); err != nil || got != want {
			t.Fatalf("principal link=%q want=%q: %v", got, want, err)
		}
	}
	// Normalized retries and changes unrelated to email preserve identity.
	account.Email = " ORIGINAL@EXAMPLE.TEST "
	unchanged, err := service.EnsureUser(ctx, actor, account, nil)
	if err != nil || !unchanged.UpdatedAt.Equal(first.UpdatedAt) {
		t.Fatalf("normalized retry changed version: %v %v", unchanged, err)
	}
	assertLink(principal.ID)
	account.Email, account.DisplayName = claims.Email, "Updated name"
	before, err := users.EnsureUser(ctx, actor, account, nil)
	if err != nil {
		t.Fatal(err)
	}
	assertLink(principal.ID)

	// Both precondition and owner failures preserve the link and all fields.
	account.Email = "replacement@example.test"
	if _, err := users.EnsureUser(ctx, actor, account, &authdomain.WriteCondition{}); !errors.Is(err, authdomain.ErrPreconditionFailed) {
		t.Fatalf("stale write: %v", err)
	}
	account.TenantRole = "member"
	if _, err := users.EnsureUser(ctx, actor, account, nil); !errors.Is(err, domain.ErrLastOwner) {
		t.Fatalf("last owner write: %v", err)
	}
	account.TenantRole = "owner"
	assertLink(principal.ID)
	// A failure after the upsert must roll back detachment as well as email.
	invalidActor := actor
	invalidActor.RequestID = "invalid"
	if _, err := users.EnsureUser(ctx, invalidActor, account, nil); err == nil {
		t.Fatal("invalid journal request ID accepted")
	}
	assertLink(principal.ID)
	stored, err := NewProvisioningReadStore(pool).ReadMember(ctx, tenantID, memberID)
	if err != nil || stored.Email != claims.Email || !stored.UpdatedAt.Equal(before.UpdatedAt) {
		t.Fatalf("rejected write changed representation: %v %v", stored, err)
	}
	var factsBefore int
	if err := f.owner.QueryRowContext(ctx, `SELECT count(*) FROM change_publication`).Scan(&factsBefore); err != nil {
		t.Fatal(err)
	}
	after, err := users.EnsureUser(ctx, actor, account, &authdomain.WriteCondition{UpdatedAtMicros: []int64{before.UpdatedAt.UnixMicro()}})
	if err != nil || after.UpdatedAt.Equal(before.UpdatedAt) {
		t.Fatalf("email change: %v %v", after, err)
	}
	assertLink("")
	if _, err := sessions.IdentityByHostTokenHash(ctx, "reassigned.localhost", tenantID, tenantToken[:], now); !errors.Is(err, authdomain.ErrNotFound) {
		t.Fatalf("old tenant session retained access: %v", err)
	}
	identity, err := sessions.IdentityByHostTokenHash(ctx, "app.localhost", "", baseToken[:], now)
	if err != nil || identity.PrincipalID != principal.ID || identity.TenantID != "" || identity.ID != "" {
		t.Fatalf("base session did not return to selector: %v %v", identity, err)
	}
	if _, err := sessions.SelectTenant(ctx, "app.localhost", baseToken[:], tenantID, now); !errors.Is(err, authdomain.ErrNotFound) {
		t.Fatalf("old principal reselected reassigned account: %v", err)
	}
	identity, err = sessions.IdentityByHostTokenHash(ctx, "retained.localhost", otherTenantID, otherToken[:], now)
	if err != nil || identity.ID != otherMemberID {
		t.Fatalf("other tenant access lost: %v %v", identity, err)
	}
	// A handoff issued before reassignment can create a session, but no account access.
	rawToken, err := service.CompleteSessionHandoff(ctx, authdomain.SessionHandoffRequest{
		TenantID: tenantID, Hostname: "reassigned.localhost", Code: base64.RawURLEncoding.EncodeToString(code[:]), TenantBinding: base64.RawURLEncoding.EncodeToString(binding[:]),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.ResolveHostSession(ctx, "reassigned.localhost", tenantID, rawToken); !errors.Is(err, authservice.ErrSessionNotFound) {
		t.Fatalf("in-flight handoff restored account access: %v", err)
	}
	_, accesses, err = f.userStore.ResolvePrincipal(ctx, claims, "", false, now)
	if err != nil || len(accesses) != 1 || accesses[0].TenantID != otherTenantID {
		t.Fatalf("old verified email recovered account: %v %v", accesses, err)
	}
	replacementClaims := authdomain.Claims{Issuer: claims.Issuer, Subject: "replacement", Email: account.Email}
	if _, _, err := f.userStore.ResolvePrincipal(ctx, replacementClaims, "", false, now); !errors.Is(err, authdomain.ErrNotFound) {
		t.Fatalf("unverified replacement email accepted: %v", err)
	}
	assertLink("")
	replacementClaims.EmailVerified = true
	replacement, accesses, err := f.userStore.ResolvePrincipal(ctx, replacementClaims, "", false, now)
	if err != nil || replacement.ID == principal.ID || len(accesses) != 1 || accesses[0].UserID != memberID {
		t.Fatalf("verified replacement failed: %v %v", accesses, err)
	}
	assertLink(replacement.ID)
	// Repeating PUT after sign-in must not detach the new principal or republish.
	retry, err := users.EnsureUser(ctx, actor, account, nil)
	if err != nil || !retry.UpdatedAt.Equal(after.UpdatedAt) {
		t.Fatalf("reassignment retry changed version: %v %v", retry, err)
	}
	assertLink(replacement.ID)
	var factsAfter int
	if err := f.owner.QueryRowContext(ctx, `SELECT count(*) FROM change_publication`).Scan(&factsAfter); err != nil || factsAfter != factsBefore+1 {
		t.Fatalf("reassignment did not publish exactly once: before=%d after=%d err=%v", factsBefore, factsAfter, err)
	}
}

func TestMemberEmailChangeConcurrentWithSignIn(t *testing.T) {
	for _, status := range []authdomain.AccountStatus{authdomain.AccountActive, authdomain.AccountSuspended} {
		t.Run(string(status), func(t *testing.T) {
			f := newPlatformStoreFixture(t)
			pool := journalPool(t, f, "rag_provisioner")
			users := NewUserStore(pool)
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			const tenantID = "94000000-0000-0000-0000-000000000001"
			const memberID = "94000000-0000-0000-0000-000000000002"
			if _, err := NewTenancyStore(pool).EnsureTenant(ctx, journalActor, domain.Tenant{ID: tenantID, Slug: "concurrent", Name: "Concurrent", Status: domain.StatusActive}, nil); err != nil {
				t.Fatal(err)
			}
			account := authdomain.AccountProvisioning{TenantID: tenantID, UserID: memberID, Email: f.actor.Email, TenantRole: "member", Status: status}
			if _, err := users.EnsureUser(ctx, authdomain.ProvisioningActor(journalActor), account, nil); err != nil {
				t.Fatal(err)
			}
			// Hold the same row lock as a callback attaching the old verified email.
			tx, err := f.store.pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(context.Background()) }()
			if _, err := tx.Exec(ctx, `SELECT attach_principal_accounts($1, $2)`, f.actor.ID, account.Email); err != nil {
				t.Fatal(err)
			}
			account.Email = "replacement@example.test"
			result := make(chan error, 1)
			go func() {
				_, err := users.EnsureUser(ctx, authdomain.ProvisioningActor(journalActor), account, nil)
				result <- err
			}()
			// Observe contention instead of assuming goroutine scheduling order.
			// The write waits on the row lock it takes before its upsert.
			for {
				var waiting bool
				if err := f.owner.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE usename='rag_provisioner' AND wait_event_type='Lock' AND query LIKE '%FROM users WHERE id=$1 FOR UPDATE%')`).Scan(&waiting); err != nil {
					t.Fatal(err)
				}
				if waiting {
					break
				}
				select {
				case err := <-result:
					t.Fatalf("write did not wait for attachment: %v", err)
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				case <-time.After(5 * time.Millisecond):
				}
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := <-result; err != nil {
				t.Fatal(err)
			}
			// A subsequent callback with the old email cannot restore the link.
			if _, err := f.store.pool.Exec(ctx, `SELECT attach_principal_accounts($1, $2)`, f.actor.ID, f.actor.Email); err != nil {
				t.Fatal(err)
			}
			var detached bool
			if err := f.owner.QueryRowContext(ctx, `SELECT principal_id IS NULL AND email=$2 FROM users WHERE id=$1`, memberID, account.Email).Scan(&detached); err != nil || !detached {
				t.Fatalf("concurrent attachment survived reassignment: %v", err)
			}
		})
	}
}
