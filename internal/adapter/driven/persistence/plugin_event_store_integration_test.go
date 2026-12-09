//go:build integration

package persistence

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	plugindomain "github.com/beewii/rag/internal/core/plugins/domain"
	pluginservice "github.com/beewii/rag/internal/core/plugins/service"
	"github.com/beewii/rag/internal/core/tenancy/domain"
)

var tenantCreated = []string{"tenant.created.v1"}

func createJournalTenant(t *testing.T, tenancy *TenancyStore, id, slug string) {
	t.Helper()
	if _, err := tenancy.EnsureTenant(t.Context(), journalActor, domain.Tenant{ID: id, Slug: slug, Name: "Events", Status: domain.StatusActive}, nil); err != nil {
		t.Fatal(err)
	}
}

func TestPluginEventStoreDeliversFromTheHorizonInOrder(t *testing.T) {
	f := newPlatformStoreFixture(t)
	ctx := t.Context()
	tenancy := NewTenancyStore(journalPool(t, f, "rag_provisioner"))
	store := NewPluginEventStore(journalPool(t, f, "rag_app"))
	const before, first, second = "95000000-0000-0000-0000-000000000001", "95000000-0000-0000-0000-000000000002", "95000000-0000-0000-0000-000000000003"
	createJournalTenant(t, tenancy, before, "events-before")

	// Concurrent first subscriptions keep one position, at the horizon.
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			if err := store.Subscribe(ctx, "audit"); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if _, ok, err := store.Claim(ctx, "audit", tenantCreated, time.Minute); ok || err != nil {
		t.Fatalf("a new subscriber got history: %t %v", ok, err)
	}

	createJournalTenant(t, tenancy, first, "events-first")
	createJournalTenant(t, tenancy, second, "events-second")
	claim, ok, err := store.Claim(ctx, "audit", tenantCreated, time.Minute)
	if err != nil || !ok || claim.Event.TenantID != first || claim.Event.Type != "tenant.created.v1" || claim.Event.ResourceType != "tenant" || claim.Attempts != 0 {
		t.Fatalf("first claim = %+v %t %v", claim, ok, err)
	}
	if string(claim.Event.ResourceKey) != `{"tenant_id": "`+first+`"}` || claim.Event.ETag == "" || claim.Event.ID == "" || claim.Event.OccurredAt.IsZero() {
		t.Fatalf("event identifiers = %+v", claim.Event)
	}
	// The lease holds the event: another replica gets nothing.
	if _, ok, err := store.Claim(ctx, "audit", tenantCreated, time.Minute); ok || err != nil {
		t.Fatalf("a leased event was claimed again: %t %v", ok, err)
	}
	if err := store.Complete(ctx, claim, true); err != nil {
		t.Fatal(err)
	}
	next, ok, err := store.Claim(ctx, "audit", tenantCreated, time.Minute)
	if err != nil || !ok || next.Event.TenantID != second || next.Event.Sequence <= claim.Event.Sequence {
		t.Fatalf("second claim = %+v %t %v", next, ok, err)
	}
	if err := store.Complete(ctx, next, true); err != nil {
		t.Fatal(err)
	}
	statuses, err := store.Statuses(ctx)
	if err != nil || len(statuses) != 1 || statuses[0].Plugin != "audit" || statuses[0].Sequence != next.Event.Sequence || statuses[0].LastDeliveredAt == nil || statuses[0].PendingSequence != 0 {
		t.Fatalf("statuses = %+v %v", statuses, err)
	}
}

func TestPluginEventStoreMovesPastOtherTypes(t *testing.T) {
	f := newPlatformStoreFixture(t)
	ctx := t.Context()
	tenancy := NewTenancyStore(journalPool(t, f, "rag_provisioner"))
	store := NewPluginEventStore(journalPool(t, f, "rag_app"))
	if err := store.Subscribe(ctx, "members"); err != nil {
		t.Fatal(err)
	}
	createJournalTenant(t, tenancy, "95000000-0000-0000-0000-000000000011", "events-types")
	if _, ok, err := store.Claim(ctx, "members", []string{"member.updated.v1"}, time.Minute); ok || err != nil {
		t.Fatalf("another type was claimed: %t %v", ok, err)
	}
	var position, horizon int64
	if err := f.owner.QueryRow(`SELECT c.sequence, s.horizon FROM plugin_event_cursors c, change_publication_state s WHERE c.plugin_name = 'members'`).Scan(&position, &horizon); err != nil || position != horizon || position == 0 {
		t.Fatalf("position %d, horizon %d, %v", position, horizon, err)
	}
	// A plugin subscribing to the type later starts after them.
	if _, ok, err := store.Claim(ctx, "members", tenantCreated, time.Minute); ok || err != nil {
		t.Fatalf("an event the cursor moved past was claimed: %t %v", ok, err)
	}
}

func TestPluginEventStoreFencesOutcomesByLease(t *testing.T) {
	f := newPlatformStoreFixture(t)
	ctx := t.Context()
	tenancy := NewTenancyStore(journalPool(t, f, "rag_provisioner"))
	replicaA, replicaB := NewPluginEventStore(journalPool(t, f, "rag_app")), NewPluginEventStore(journalPool(t, f, "rag_app"))
	if err := replicaA.Subscribe(ctx, "audit"); err != nil {
		t.Fatal(err)
	}
	createJournalTenant(t, tenancy, "95000000-0000-0000-0000-000000000021", "events-lease")
	stale, ok, err := replicaA.Claim(ctx, "audit", tenantCreated, time.Millisecond)
	if err != nil || !ok {
		t.Fatalf("claim = %t %v", ok, err)
	}
	time.Sleep(20 * time.Millisecond)
	// The lease expired: another replica takes the same event over.
	fresh, ok, err := replicaB.Claim(ctx, "audit", tenantCreated, time.Minute)
	if err != nil || !ok || fresh.Event.ID != stale.Event.ID || fresh.Lease == stale.Lease {
		t.Fatalf("takeover = %+v %t %v", fresh, ok, err)
	}
	for name, outcome := range map[string]func() error{
		"complete": func() error { return replicaA.Complete(ctx, stale, true) },
		"retry":    func() error { return replicaA.Retry(ctx, stale, plugindomain.FailureFailed, time.Second) },
		"release":  func() error { return replicaA.Release(ctx, stale, 0) },
		"fail":     func() error { return replicaA.Fail(ctx, stale, plugindomain.FailureFailed) },
	} {
		if err := outcome(); !errors.Is(err, plugindomain.ErrLeaseLost) {
			t.Fatalf("stale %s = %v", name, err)
		}
	}
	if err := replicaB.Complete(ctx, fresh, true); err != nil {
		t.Fatal(err)
	}

	// An expired claim whose event is gone: the replica that finds nothing
	// left ends the lease, so the late outcome cannot move the cursor back.
	createJournalTenant(t, tenancy, "95000000-0000-0000-0000-000000000022", "events-lease-gone")
	gone, ok, err := replicaA.Claim(ctx, "audit", tenantCreated, time.Millisecond)
	if err != nil || !ok {
		t.Fatalf("claim = %t %v", ok, err)
	}
	time.Sleep(20 * time.Millisecond)
	if _, err := f.owner.Exec(`DELETE FROM change_publication WHERE sequence = $1`, gone.Event.Sequence); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := replicaB.Claim(ctx, "audit", tenantCreated, time.Minute); ok || err != nil {
		t.Fatalf("claim of a removed event = %t %v", ok, err)
	}
	var before int64
	if err := f.owner.QueryRow(`SELECT sequence FROM plugin_event_cursors WHERE plugin_name = 'audit'`).Scan(&before); err != nil || before < gone.Event.Sequence {
		t.Fatalf("position %d after the empty claim, %v", before, err)
	}
	for name, outcome := range map[string]func() error{
		"complete": func() error { return replicaA.Complete(ctx, gone, true) },
		"fail":     func() error { return replicaA.Fail(ctx, gone, plugindomain.FailureFailed) },
	} {
		if err := outcome(); !errors.Is(err, plugindomain.ErrLeaseLost) {
			t.Fatalf("stale %s after an empty claim = %v", name, err)
		}
	}
	var failures int
	if err := f.owner.QueryRow(`SELECT count(*) FROM plugin_event_failures`).Scan(&failures); err != nil || failures != 0 {
		t.Fatalf("a stale failure was recorded: %d %v", failures, err)
	}
}

func TestPluginEventStoreCountsRetriesAndRecordsFailures(t *testing.T) {
	f := newPlatformStoreFixture(t)
	ctx := t.Context()
	tenancy := NewTenancyStore(journalPool(t, f, "rag_provisioner"))
	store := NewPluginEventStore(journalPool(t, f, "rag_app"))
	if err := store.Subscribe(ctx, "audit"); err != nil {
		t.Fatal(err)
	}
	createJournalTenant(t, tenancy, "95000000-0000-0000-0000-000000000031", "events-retry")
	createJournalTenant(t, tenancy, "95000000-0000-0000-0000-000000000032", "events-after")
	due := func() {
		t.Helper()
		if _, err := f.owner.Exec(`UPDATE plugin_event_cursors SET available_at = now() - interval '1 second'`); err != nil {
			t.Fatal(err)
		}
	}
	claim, _, err := store.Claim(ctx, "audit", tenantCreated, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Retry(ctx, claim, plugindomain.FailureTimeout, time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := store.Claim(ctx, "audit", tenantCreated, time.Minute); ok || err != nil {
		t.Fatalf("an event was claimed before its retry was due: %t %v", ok, err)
	}
	statuses, err := store.Statuses(ctx)
	if err != nil || statuses[0].Attempts != 1 || statuses[0].PendingSequence != claim.Event.Sequence || statuses[0].LastError != plugindomain.FailureTimeout || !statuses[0].NextAttemptAt.After(time.Now().Add(50*time.Minute)) {
		t.Fatalf("retrying status = %+v %v", statuses, err)
	}
	due()
	again, ok, err := store.Claim(ctx, "audit", tenantCreated, time.Minute)
	if err != nil || !ok || again.Event.ID != claim.Event.ID || again.Attempts != 1 {
		t.Fatalf("retry claim = %+v %t %v", again, ok, err)
	}
	// A release counts no attempt.
	if err := store.Release(ctx, again, 0); err != nil {
		t.Fatal(err)
	}
	again, _, err = store.Claim(ctx, "audit", tenantCreated, time.Minute)
	if err != nil || again.Attempts != 1 {
		t.Fatalf("after a release = %+v %v", again, err)
	}
	if err := store.Fail(ctx, again, plugindomain.FailureUnavailable); err != nil {
		t.Fatal(err)
	}
	var sequence int64
	var eventID, eventType, reason string
	var attempts int
	if err := f.owner.QueryRow(`SELECT sequence, event_id::text, event_type, attempts, reason FROM plugin_event_failures WHERE plugin_name = 'audit'`).Scan(&sequence, &eventID, &eventType, &attempts, &reason); err != nil ||
		sequence != claim.Event.Sequence || eventID != claim.Event.ID || eventType != "tenant.created.v1" || attempts != 2 || reason != "unavailable" {
		t.Fatalf("failure = %d %s %s %d %s %v", sequence, eventID, eventType, attempts, reason, err)
	}
	next, ok, err := store.Claim(ctx, "audit", tenantCreated, time.Minute)
	if err != nil || !ok || next.Event.Sequence <= claim.Event.Sequence || next.Attempts != 0 {
		t.Fatalf("after a failure = %+v %t %v", next, ok, err)
	}
	statuses, err = store.Statuses(ctx)
	if err != nil || statuses[0].Failures != 1 || statuses[0].LastFailureAt == nil {
		t.Fatalf("failed status = %+v %v", statuses, err)
	}
}

func TestPluginEventStoreKeepsTheLastHundredFailures(t *testing.T) {
	f := newPlatformStoreFixture(t)
	ctx := t.Context()
	store := NewPluginEventStore(journalPool(t, f, "rag_app"))
	if err := store.Subscribe(ctx, "audit"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.owner.Exec(`INSERT INTO plugin_event_failures (plugin_name, sequence, event_id, event_type, attempts, reason)
		SELECT 'audit', -n, gen_random_uuid(), 'tenant.created.v1', 1, 'failed' FROM generate_series(1, 120) n`); err != nil {
		t.Fatal(err)
	}
	var lease string
	if err := f.owner.QueryRow(`UPDATE plugin_event_cursors SET lease_id = gen_random_uuid(), lease_until = now() + interval '1 minute' RETURNING lease_id::text`).Scan(&lease); err != nil {
		t.Fatal(err)
	}
	var position int64
	if err := f.owner.QueryRow(`SELECT sequence FROM plugin_event_cursors`).Scan(&position); err != nil {
		t.Fatal(err)
	}
	claim := plugindomain.EventClaim{Plugin: "audit", Lease: lease, Event: plugindomain.Event{ID: "95000000-0000-0000-0000-0000000000ff", Sequence: position + 1, Type: "tenant.created.v1"}}
	if err := store.Fail(ctx, claim, plugindomain.FailureFailed); err != nil {
		t.Fatal(err)
	}
	var kept int
	var newest int64
	if err := f.owner.QueryRow(`SELECT count(*), max(sequence) FROM plugin_event_failures`).Scan(&kept, &newest); err != nil || kept != 100 || newest != position+1 {
		t.Fatalf("kept %d failures, newest %d, %v", kept, newest, err)
	}
}

// Retention and a resource purge both delete publication rows: a plugin
// behind a deleted row is marked once, by the deletion, and one ahead of it
// is not.
func TestPluginEventStoreMarksHistoryLost(t *testing.T) {
	f := newPlatformStoreFixture(t)
	ctx := t.Context()
	tenancy := NewTenancyStore(journalPool(t, f, "rag_provisioner"))
	store := NewPluginEventStore(journalPool(t, f, "rag_app"))
	const pruned, purged, kept = "95000000-0000-0000-0000-000000000041", "95000000-0000-0000-0000-000000000042", "95000000-0000-0000-0000-000000000043"
	if err := store.Subscribe(ctx, "audit"); err != nil {
		t.Fatal(err)
	}
	for i, tenant := range []string{pruned, purged, kept} {
		createJournalTenant(t, tenancy, tenant, "events-lost-"+string(rune('a'+i)))
	}
	if _, err := NewChangeStore(journalPool(t, f, "rag_provisioner")).CaptureChangePosition(ctx); err != nil {
		t.Fatal(err)
	}
	if err := store.Subscribe(ctx, "late"); err != nil {
		t.Fatal(err)
	}
	lostAt := func(plugin string) *time.Time {
		t.Helper()
		var at *time.Time
		if err := f.owner.QueryRow(`SELECT history_lost_at FROM plugin_event_cursors WHERE plugin_name = $1`, plugin).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return at
	}

	// A purge removes an event inside the retained range.
	if _, err := f.owner.Exec(`DELETE FROM change_publication WHERE resource_key @> jsonb_build_object('tenant_id', $1::text)`, purged); err != nil {
		t.Fatal(err)
	}
	first := lostAt("audit")
	if first == nil || lostAt("late") != nil {
		t.Fatalf("after a purge: audit %v, late %v", first, lostAt("late"))
	}
	// Retention prunes the first event before the plugin received it.
	if _, err := f.owner.Exec(`UPDATE change_publication_state SET retention_floor = (SELECT min(sequence) FROM change_publication WHERE tenant_id = $1 AND event_type = 'tenant.created.v1')`, pruned); err != nil {
		t.Fatal(err)
	}
	if _, err := f.owner.Exec(`DELETE FROM change_publication WHERE sequence <= (SELECT retention_floor FROM change_publication_state)`); err != nil {
		t.Fatal(err)
	}
	marked := lostAt("audit")
	if marked == nil || !marked.After(*first) || lostAt("late") != nil {
		t.Fatalf("after retention: audit %v, late %v", marked, lostAt("late"))
	}
	// Claims and retries leave the mark where the deletion set it.
	for range 2 {
		claim, ok, err := store.Claim(ctx, "audit", tenantCreated, time.Minute)
		if err != nil || !ok || claim.Event.TenantID != kept {
			t.Fatalf("claim after the deletions = %+v %t %v", claim, ok, err)
		}
		if err := store.Retry(ctx, claim, plugindomain.FailureFailed, 0); err != nil {
			t.Fatal(err)
		}
	}
	statuses, err := store.Statuses(ctx)
	if err != nil || len(statuses) != 2 || statuses[0].Plugin != "audit" || statuses[0].HistoryLostAt == nil || !statuses[0].HistoryLostAt.Equal(*marked) || statuses[1].HistoryLostAt != nil {
		t.Fatalf("statuses = %+v %v", statuses, err)
	}
}

// A collection grant never reaches a plugin, even one that subscribes to
// its type past the manifest check.
func TestPluginEventStoreNeverDeliversCollectionGrants(t *testing.T) {
	f := newPlatformStoreFixture(t)
	ctx := t.Context()
	tenancy := NewTenancyStore(journalPool(t, f, "rag_provisioner"))
	store := NewPluginEventStore(journalPool(t, f, "rag_app"))
	if err := store.Subscribe(ctx, "grants"); err != nil {
		t.Fatal(err)
	}
	const tenant = "95000000-0000-0000-0000-000000000051"
	createJournalTenant(t, tenancy, tenant, "events-grants")
	if _, err := f.owner.Exec(`UPDATE change_publication SET event_type = 'collection_grant.given.v1', resource_type = 'collection_grant' WHERE tenant_id = $1`, tenant); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := store.Claim(ctx, "grants", []string{"collection_grant.given.v1"}, time.Minute); ok || err != nil {
		t.Fatalf("a collection grant was claimed: %t %v", ok, err)
	}
	var behind bool
	if err := f.owner.QueryRow(`SELECT c.sequence < max(p.sequence) FROM plugin_event_cursors c, change_publication p WHERE c.plugin_name = 'grants' AND p.tenant_id = $1 GROUP BY c.sequence`, tenant).Scan(&behind); err != nil || behind {
		t.Fatalf("the cursor stayed behind the grant: %t %v", behind, err)
	}
}

func TestPluginEventFeedStaysOutOfReachOfTheApplicationRole(t *testing.T) {
	f := newPlatformStoreFixture(t)
	app := journalPool(t, f, "rag_app")
	for _, query := range []string{`SELECT count(*) FROM change_publication`, `SELECT horizon FROM change_publication_state`} {
		if _, err := app.Exec(t.Context(), query); !pgCode(err, "42501") {
			t.Fatalf("%s: %v, want 42501", query, err)
		}
	}
}

// blockingPlugin holds every delivery until release is closed and counts
// the calls.
type blockingPlugin struct {
	calls   atomic.Int32
	started chan struct{}
	release chan struct{}
}

func (p *blockingPlugin) Subscription(string) (plugindomain.Subscription, bool) {
	return plugindomain.Subscription{EventTypes: tenantCreated, Platform: true}, true
}

func (p *blockingPlugin) DeliverEvent(ctx context.Context, _ string, _ bool, _ plugindomain.Event) error {
	if p.calls.Add(1) == 1 {
		close(p.started)
	}
	select {
	case <-p.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

type noActivity struct{}

func (noActivity) Active(context.Context, string, string) (bool, error) { return false, nil }

// Two replicas, each with its own pool and dispatcher, deliver one event
// once while the first call is held open.
func TestPluginEventDispatchersOfTwoReplicasDeliverOnce(t *testing.T) {
	f := newPlatformStoreFixture(t)
	ctx := t.Context()
	tenancy := NewTenancyStore(journalPool(t, f, "rag_provisioner"))
	plugin := &blockingPlugin{started: make(chan struct{}), release: make(chan struct{})}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	var dispatchers []*pluginservice.Dispatcher
	for range 2 {
		dispatcher, err := pluginservice.NewDispatcher(NewPluginEventStore(journalPool(t, f, "rag_app")), plugin, noActivity{}, logger, pluginservice.DispatcherOptions{Timeout: 10 * time.Second, MaxAttempts: 3})
		if err != nil {
			t.Fatal(err)
		}
		if err := NewPluginEventStore(journalPool(t, f, "rag_app")).Subscribe(ctx, "audit"); err != nil {
			t.Fatal(err)
		}
		dispatchers = append(dispatchers, dispatcher)
	}
	createJournalTenant(t, tenancy, "95000000-0000-0000-0000-000000000051", "events-replicas")
	results := make(chan bool, 1)
	go func() {
		worked, err := dispatchers[0].Step(ctx, "audit")
		if err != nil {
			t.Error(err)
		}
		results <- worked
	}()
	<-plugin.started
	if worked, err := dispatchers[1].Step(ctx, "audit"); worked || err != nil {
		t.Fatalf("the second replica stepped: %t %v", worked, err)
	}
	close(plugin.release)
	if !<-results {
		t.Fatal("the first replica found nothing")
	}
	if worked, err := dispatchers[1].Step(ctx, "audit"); worked || err != nil {
		t.Fatalf("a delivered event was delivered again: %t %v", worked, err)
	}
	if calls := plugin.calls.Load(); calls != 1 {
		t.Fatalf("calls = %d, want 1", calls)
	}
}
