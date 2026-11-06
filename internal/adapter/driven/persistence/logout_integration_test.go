//go:build integration

package persistence

import (
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/kvitrvn/go-saas/internal/adapter/driven/persistence/migrations"
	"github.com/kvitrvn/go-saas/internal/core/auth/domain"
)

func TestPrincipalLogoutRevocationAndReplay(t *testing.T) {
	f := newPlatformStoreFixture(t)
	ctx := t.Context()
	sessions, handoffs := NewSessionStore(f.store.pool), NewHandoffStore(f.store.pool)
	other, _, err := f.userStore.ResolvePrincipal(ctx, domain.Claims{Issuer: "https://issuer.example", Subject: "other", Email: "other@example.test", EmailVerified: true}, "admin:platform", true, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for _, entry := range []struct{ id, host, hash string }{{f.actor.ID, "app.example", "base"}, {f.actor.ID, "tenant.example", "tenant"}, {other.ID, "app.example", "other"}} {
		if err := sessions.RotateForHost(ctx, entry.id, entry.host, "", "oidc", []byte(entry.hash), nil, now, now.Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	if err := handoffs.Create(ctx, "", "app.example", f.actor.ID, "oidc", []byte("handoff"), []byte("binding"), now.Add(time.Minute), now); err != nil {
		t.Fatal(err)
	}
	claims := domain.LogoutClaims{Issuer: "https://issuer.example", Subject: "platform-admin", ID: "logout-1", ExpiresAt: now.Add(4 * time.Minute)}
	if err := sessions.RevokePrincipalSessions(ctx, claims); err != nil {
		t.Fatal(err)
	}
	for _, entry := range []struct{ host, hash string }{{"app.example", "base"}, {"tenant.example", "tenant"}} {
		if _, err := sessions.IdentityByHostTokenHash(ctx, entry.host, "", []byte(entry.hash), time.Now()); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("session survived: %v", err)
		}
	}
	if _, err := sessions.IdentityByHostTokenHash(ctx, "app.example", "", []byte("other"), time.Now()); err != nil {
		t.Fatalf("other principal revoked: %v", err)
	}
	input := domain.HandoffCompletion{Hostname: "app.example", CodeHash: []byte("handoff"), BindingHash: []byte("binding"), TokenHash: []byte("replacement"), Now: time.Now(), ExpiresAt: now.Add(time.Hour)}
	if err := handoffs.Complete(ctx, input); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("handoff survived: %v", err)
	}
	if err := handoffs.Create(ctx, "", "app.example", f.actor.ID, "oidc", []byte("late"), []byte("binding"), now.Add(time.Minute), now); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("in-flight callback recreated handoff: %v", err)
	}
	// A fresh authentication works; replay must not delete its new session.
	if err := handoffs.Create(ctx, "", "app.example", f.actor.ID, "oidc", input.CodeHash, input.BindingHash, now.Add(time.Minute), time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := handoffs.Complete(ctx, input); err != nil {
		t.Fatal(err)
	}
	if err := sessions.RevokePrincipalSessions(ctx, claims); !errors.Is(err, domain.ErrInvalidLogout) {
		t.Fatalf("replay=%v", err)
	}
	if _, err := sessions.IdentityByHostTokenHash(ctx, "app.example", "", input.TokenHash, time.Now()); err != nil {
		t.Fatalf("replay removed new session: %v", err)
	}
	// Unknown subjects succeed without revealing whether the person exists.
	claims.ID, claims.Subject = "unknown", "missing"
	if err := sessions.RevokePrincipalSessions(ctx, claims); err != nil {
		t.Fatal(err)
	}
	claims.ID = "expired"
	claims.ExpiresAt = now.Add(-time.Second)
	if err := sessions.RevokePrincipalSessions(ctx, claims); !errors.Is(err, domain.ErrInvalidLogout) {
		t.Fatalf("expired token=%v", err)
	}
	var count int
	if err := f.owner.QueryRow(`SELECT count(*) FROM logout_replays`).Scan(&count); err != nil || count != 2 {
		t.Fatalf("replay guards=%d %v", count, err)
	}
	// Runtime maintenance can delete expired guards only; it cannot read them.
	worker := journalPool(t, f, "go_saas_webhook")
	if _, err := worker.Exec(ctx, `SELECT * FROM logout_replays`); err == nil {
		t.Fatal("worker can read guards")
	}
	provisioner := journalPool(t, f, "go_saas_provisioner")
	if _, err := provisioner.Exec(ctx, `SELECT purge_logout_replays()`); err == nil {
		t.Fatal("provisioner can purge guards")
	}
	if _, err := f.owner.Exec(`INSERT INTO logout_replays VALUES (decode(repeat('01',32),'hex'),decode(repeat('02',32),'hex'),now()-interval '1 second')`); err != nil {
		t.Fatal(err)
	}
	if _, err := worker.Exec(ctx, `SELECT purge_logout_replays()`); err != nil {
		t.Fatal(err)
	}
	if err := f.owner.QueryRow(`SELECT count(*) FROM logout_replays`).Scan(&count); err != nil || count != 2 {
		t.Fatalf("purged valid guards: %d %v", count, err)
	}
	// Rollback removes only logout state, preserving principals and sessions.
	tx, err := f.owner.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	down, err := migrations.Files.ReadFile("000013_backchannel_logout.down.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, string(down)); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM sessions`).Scan(&count); err != nil || count != 2 {
		t.Fatalf("rollback lost sessions: %d %v", count, err)
	}
	up, err := migrations.Files.ReadFile("000013_backchannel_logout.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, string(up)); err != nil {
		t.Fatal(err)
	}
}

func TestConcurrentLogoutAndHandoff(t *testing.T) {
	f := newPlatformStoreFixture(t)
	ctx := t.Context()
	sessions, handoffs := NewSessionStore(f.store.pool), NewHandoffStore(f.store.pool)
	for i := range 12 {
		now := time.Now()
		hash := []byte(fmt.Sprintf("handoff-%d", i))
		if err := handoffs.Create(ctx, "", "app.example", f.actor.ID, "oidc", hash, []byte("binding"), now.Add(time.Minute), now); err != nil {
			t.Fatal(err)
		}
		input := domain.HandoffCompletion{Hostname: "app.example", CodeHash: hash, BindingHash: []byte("binding"), TokenHash: hash, Now: now, ExpiresAt: now.Add(time.Hour)}
		claims := domain.LogoutClaims{Issuer: "https://issuer.example", Subject: "platform-admin", ID: fmt.Sprintf("logout-%d", i), ExpiresAt: now.Add(time.Minute)}
		start := make(chan struct{})
		errs := make(chan error, 3)
		var wg sync.WaitGroup
		for range 2 {
			wg.Go(func() { <-start; errs <- sessions.RevokePrincipalSessions(ctx, claims) })
		}
		wg.Go(func() { <-start; errs <- handoffs.Complete(ctx, input) })
		close(start)
		wg.Wait()
		close(errs)
		replay := 0
		for err := range errs {
			if errors.Is(err, domain.ErrInvalidLogout) {
				replay++
			} else if err != nil && !errors.Is(err, domain.ErrNotFound) {
				t.Fatal(err)
			}
		}
		if replay != 1 {
			t.Fatalf("replay count=%d", replay)
		}
		var count int
		if err := f.owner.QueryRow(`SELECT (SELECT count(*) FROM sessions)+(SELECT count(*) FROM session_handoffs)`).Scan(&count); err != nil || count != 0 {
			t.Fatalf("session recreated after logout: %d %v", count, err)
		}
	}
}

func TestLogoutFailureRollsBackGuardAndRevocation(t *testing.T) {
	f := newPlatformStoreFixture(t)
	ctx := t.Context()
	sessions := NewSessionStore(f.store.pool)
	now := time.Now()
	if err := sessions.RotateForHost(ctx, f.actor.ID, "app.example", "", "oidc", []byte("session"), nil, now, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.owner.Exec(`CREATE FUNCTION fail_logout_delete() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'injected logout failure'; END $$; CREATE TRIGGER fail_logout BEFORE DELETE ON sessions FOR EACH STATEMENT EXECUTE FUNCTION fail_logout_delete()`); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_, _ = f.owner.Exec(`DROP TRIGGER IF EXISTS fail_logout ON sessions; DROP FUNCTION IF EXISTS fail_logout_delete()`)
	}()
	claims := domain.LogoutClaims{Issuer: "https://issuer.example", Subject: "platform-admin", ID: "retry-after-failure", ExpiresAt: now.Add(time.Minute)}
	if err := sessions.RevokePrincipalSessions(ctx, claims); err == nil {
		t.Fatal("injected failure ignored")
	}
	var clean bool
	if err := f.owner.QueryRow(`SELECT logout_at IS NULL AND NOT EXISTS(SELECT 1 FROM logout_replays) FROM principals WHERE id=$1`, f.actor.ID).Scan(&clean); err != nil || !clean {
		t.Fatalf("failed logout committed state: %v", err)
	}
	if _, err := sessions.IdentityByHostTokenHash(ctx, "app.example", "", []byte("session"), now); err != nil {
		t.Fatalf("failed logout deleted session: %v", err)
	}
	if _, err := f.owner.Exec(`DROP TRIGGER fail_logout ON sessions; DROP FUNCTION fail_logout_delete()`); err != nil {
		t.Fatal(err)
	}
	if err := sessions.RevokePrincipalSessions(ctx, claims); err != nil {
		t.Fatalf("retry failed: %v", err)
	}
}
