//go:build integration

package persistence

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/kvitrvn/go-saas/internal/core/tenancy/domain"
	core "github.com/kvitrvn/go-saas/internal/core/webhook"
)

func TestWebhookQueueFencingRotationAndRecovery(t *testing.T) {
	f := newPlatformStoreFixture(t)
	provisionPool := journalPool(t, f, "go_saas_provisioner")
	workerPool := journalPool(t, f, "go_saas_webhook")
	subs := core.NewService(NewWebhookStore(provisionPool))
	worker := NewWebhookStore(workerPool)
	ctx := t.Context()
	key := "whsec_" + base64.StdEncoding.EncodeToString(make([]byte, 32))
	key2 := "whsec_" + base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef"))
	sub, err := subs.Ensure(ctx, core.Subscription{ID: "a0000000-0000-0000-0000-000000000001", URL: "https://receiver.example/hook", Status: "active"}, []string{key}, nil)
	if err != nil {
		t.Fatal(err)
	}
	initial := sub.UpdatedAt
	if _, err := subs.Ensure(ctx, sub, []string{key}, &core.Condition{}); !errors.Is(err, core.ErrPrecondition) {
		t.Fatal("stale condition accepted")
	}
	if _, err := worker.Enqueue(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := worker.Claim(ctx, time.Now(), time.Second, 24, 24*time.Hour); !errors.Is(err, core.ErrNotFound) {
		t.Fatal("empty queue claimed")
	}
	tenants := NewTenancyStore(provisionPool)
	tenant := domain.Tenant{ID: "a1000000-0000-0000-0000-000000000001", Slug: "webhook", Name: "Webhook", Status: domain.StatusActive}
	for _, name := range []string{"First", "Second"} {
		tenant.Name = name
		if _, err := tenants.EnsureTenant(ctx, journalActor, tenant, nil); err != nil {
			t.Fatal(err)
		}
	}
	if ok, err := worker.Enqueue(ctx); err != nil || !ok {
		t.Fatalf("enqueue %v %v", ok, err)
	}
	if ok, err := worker.Enqueue(ctx); err != nil || ok {
		t.Fatal("pending queue not bounded")
	}
	now := time.Now()
	first, err := worker.Claim(ctx, now, time.Second, 24, 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	var event struct {
		ID, Source, Sequence string
		Data                 map[string]any
	}
	if json.Unmarshal(first.Body, &event) != nil || event.ID != first.ID || event.Source == "" || event.Sequence != "1" || len(event.Data) != 3 {
		t.Fatal("invalid CloudEvent")
	}
	if _, err := worker.Claim(ctx, now, time.Second, 24, 24*time.Hour); !errors.Is(err, core.ErrNotFound) {
		t.Fatal("active lease stolen")
	}
	// Simulate a crashed worker and a receiver disconnected for one hour.
	retryAt := now.Add(time.Hour)
	second, err := worker.Claim(ctx, retryAt, time.Second, 24, 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if second.ID != first.ID || string(second.Body) != string(first.Body) || second.LeaseID == first.LeaseID || second.Attempt != 2 {
		t.Fatal("lease replay lost stable identity")
	}
	if err := worker.Finish(ctx, first, "", false, retryAt); !errors.Is(err, core.ErrNotFound) {
		t.Fatal("stale worker acknowledged newer lease")
	}
	// Rotating keys invalidates outstanding acknowledgements without changing ETag.
	sub, err = subs.Ensure(ctx, sub, []string{key, key2}, nil)
	if err != nil || !sub.UpdatedAt.Equal(initial) {
		t.Fatalf("rotation changed public version %v", err)
	}
	if err := worker.Finish(ctx, second, "", false, retryAt); !errors.Is(err, core.ErrNotFound) {
		t.Fatal("old configuration acknowledged delivery")
	}
	third, err := worker.Claim(ctx, retryAt.Add(2*time.Second), time.Second, 24, 24*time.Hour)
	if err != nil || len(third.Secrets) != 2 {
		t.Fatalf("rotated claim %v", err)
	}
	if err := worker.Finish(ctx, third, "http_503", false, retryAt.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := worker.Claim(ctx, retryAt.Add(3*time.Second), time.Second, 24, 24*time.Hour); !errors.Is(err, core.ErrNotFound) {
		t.Fatal("retry ignored availability")
	}
	fourth, err := worker.Claim(ctx, retryAt.Add(time.Minute), time.Second, 24, 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err := worker.Finish(ctx, fourth, "", false, time.Now()); err != nil {
		t.Fatal(err)
	}
	if ok, err := worker.Enqueue(ctx); err != nil || !ok {
		t.Fatal("next retained fact not queued")
	}
	status, err := subs.Status(ctx, sub.ID)
	if err != nil || status.Pending != 1 || status.Position != 2 || status.LastDeliveredAt == nil {
		t.Fatalf("status %+v %v", status, err)
	}
	// Suspension pauses outbound claims, including already enqueued work.
	sub.Status = "suspended"
	sub, err = subs.Ensure(ctx, sub, []string{key2}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := worker.Claim(ctx, time.Now(), time.Second, 24, 24*time.Hour); !errors.Is(err, core.ErrNotFound) {
		t.Fatal("suspended subscription delivered")
	}
	sub.Status = "active"
	if _, err := subs.Ensure(ctx, sub, []string{key2}, nil); err != nil {
		t.Fatal(err)
	}
	last, err := worker.Claim(ctx, time.Now(), time.Second, 24, 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err := worker.Finish(ctx, last, "http_400", true, time.Now()); err != nil {
		t.Fatal(err)
	}
	status, err = subs.Status(ctx, sub.ID)
	if err != nil || status.Failed != 1 || status.Pending != 0 {
		t.Fatal("permanent failure not visible")
	}
	// A purge can overtake an idle subscription; expose the gap durably.
	tenant.Name = "After disconnect"
	if _, err := tenants.EnsureTenant(ctx, journalActor, tenant, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := f.owner.Exec(`SELECT prune_change_history(now(),now())`); err != nil {
		t.Fatal(err)
	}
	if _, err := worker.Enqueue(ctx); err != nil {
		t.Fatal(err)
	}
	status, err = subs.Status(ctx, sub.ID)
	if err != nil || status.HistoryLostAt == nil || status.Position != 3 {
		t.Fatalf("missing history was silent %+v %v", status, err)
	}
	// Runtime roles cannot turn delivery into a public data-plane signing oracle.
	app := journalPool(t, f, "go_saas_app")
	for _, query := range []string{`SELECT secrets FROM webhook_subscriptions`, `SELECT body FROM webhook_deliveries`, `SELECT maintain_webhook_history(now(),now(),now(),now())`} {
		if _, err := app.Exec(ctx, query); err == nil {
			t.Fatalf("public role allowed %s", query)
		}
	}
	if _, err := workerPool.Exec(ctx, `SELECT email FROM users`); err == nil {
		t.Fatal("webhook worker read accounts")
	}
	if err := worker.Maintain(ctx, time.Now(), time.Now(), time.Now(), time.Now()); err != nil {
		t.Fatal(err)
	}
}

func TestWebhookConcurrentClaimsAndExhaustion(t *testing.T) {
	f := newPlatformStoreFixture(t)
	pool := journalPool(t, f, "go_saas_provisioner")
	worker := NewWebhookStore(journalPool(t, f, "go_saas_webhook"))
	subs := core.NewService(NewWebhookStore(pool))
	ctx := t.Context()
	_, err := subs.Ensure(ctx, core.Subscription{ID: "a0000000-0000-0000-0000-000000000001", URL: "https://receiver.example/hook", Status: "active"}, []string{"whsec_" + base64.StdEncoding.EncodeToString(make([]byte, 32))}, nil)
	if err != nil {
		t.Fatal(err)
	}
	tenant := domain.Tenant{ID: "a1000000-0000-0000-0000-000000000001", Slug: "leases", Name: "Leases", Status: domain.StatusActive}
	for _, name := range []string{"First", "Second"} {
		tenant.Name = name
		if _, err := NewTenancyStore(pool).EnsureTenant(ctx, journalActor, tenant, nil); err != nil {
			t.Fatal(err)
		}
	}
	results := make(chan error, 4)
	for range 4 {
		go func() { _, err := worker.Enqueue(ctx); results <- err }()
	}
	for range 4 {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	for range 4 {
		go func() { _, err := worker.Claim(ctx, now, time.Second, 1, 24*time.Hour); results <- err }()
	}
	claimed := 0
	for range 4 {
		err := <-results
		if err == nil {
			claimed++
		} else if !errors.Is(err, core.ErrNotFound) {
			t.Fatal(err)
		}
	}
	if claimed != 1 {
		t.Fatalf("simultaneous claims=%d", claimed)
	}
	if _, err := worker.Claim(ctx, now.Add(2*time.Second), time.Second, 1, 24*time.Hour); !errors.Is(err, core.ErrNotFound) {
		t.Fatal("final lease reissued")
	}
	if _, err := worker.Enqueue(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := worker.Claim(ctx, now.Add(25*time.Hour), time.Second, 24, 24*time.Hour); !errors.Is(err, core.ErrNotFound) {
		t.Fatal("expired delivery claimed")
	}
	status, err := subs.Status(ctx, "a0000000-0000-0000-0000-000000000001")
	if err != nil || status.Failed != 2 || status.Pending != 0 {
		t.Fatalf("exhausted status=%+v %v", status, err)
	}
}
