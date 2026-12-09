package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/beewii/rag/internal/core/plugins/domain"
)

const (
	tenantA = "00000000-0000-4000-8000-00000000000a"
	tenantB = "00000000-0000-4000-8000-00000000000b"
)

// memoryEvents is a feed and the position of one plugin in it.
type memoryEvents struct {
	mu        sync.Mutex
	events    []domain.Event
	position  int64
	attempts  int
	leases    int
	failed    []string
	failures  []domain.Failure
	delays    []time.Duration
	released  []time.Duration
	delivered []bool
}

func (m *memoryEvents) Subscribe(context.Context, string) error { return nil }

func (m *memoryEvents) Claim(_ context.Context, plugin string, types []string, _ time.Duration) (domain.EventClaim, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, event := range m.events {
		if event.Sequence > m.position && slices.Contains(types, event.Type) {
			m.leases++
			return domain.EventClaim{Plugin: plugin, Lease: fmt.Sprint(m.leases), Attempts: m.attempts, Event: event}, true, nil
		}
	}
	return domain.EventClaim{}, false, nil
}

func (m *memoryEvents) Complete(_ context.Context, claim domain.EventClaim, delivered bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.position, m.attempts = claim.Event.Sequence, 0
	m.delivered = append(m.delivered, delivered)
	return nil
}

func (m *memoryEvents) Retry(_ context.Context, _ domain.EventClaim, failure domain.Failure, delay time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.attempts++
	m.failures = append(m.failures, failure)
	m.delays = append(m.delays, delay)
	return nil
}

func (m *memoryEvents) Release(_ context.Context, _ domain.EventClaim, delay time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.released = append(m.released, delay)
	return nil
}

func (m *memoryEvents) Fail(_ context.Context, claim domain.EventClaim, failure domain.Failure) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.position, m.attempts = claim.Event.Sequence, 0
	m.failed = append(m.failed, claim.Event.ID)
	m.failures = append(m.failures, failure)
	return nil
}

func (m *memoryEvents) Statuses(context.Context) ([]domain.EventStatus, error) { return nil, nil }

// scriptedPlugin answers each delivery with the next error of its script,
// then succeeds, and records the IDs it is given.
type scriptedPlugin struct {
	mu           sync.Mutex
	subscription domain.Subscription
	script       []error
	seen         []string
	deliver      func(context.Context) error
}

func (p *scriptedPlugin) Subscription(string) (domain.Subscription, bool) {
	return p.subscription, p.subscription.EventTypes != nil
}

func (p *scriptedPlugin) DeliverEvent(ctx context.Context, _ string, platform bool, event domain.Event) error {
	p.mu.Lock()
	if platform != p.subscription.Platform {
		p.mu.Unlock()
		return fmt.Errorf("delivered as platform=%t: %w", platform, domain.ErrPluginUnavailable)
	}
	p.seen = append(p.seen, event.ID)
	var err error
	if len(p.script) > 0 {
		err, p.script = p.script[0], p.script[1:]
	}
	deliver := p.deliver
	p.mu.Unlock()
	if deliver != nil {
		return deliver(ctx)
	}
	return err
}

type activeTenants struct {
	mu     sync.Mutex
	active map[string]bool
	err    error
	block  bool
}

func (a *activeTenants) Active(ctx context.Context, tenantID, _ string) (bool, error) {
	a.mu.Lock()
	block := a.block
	a.mu.Unlock()
	if block {
		<-ctx.Done()
		return false, ctx.Err()
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.active[tenantID], a.err
}

func newTestDispatcher(t *testing.T, store *memoryEvents, plugin *scriptedPlugin, activity *activeTenants, maxAttempts int) *Dispatcher {
	t.Helper()
	dispatcher, err := NewDispatcher(store, plugin, activity, slog.New(slog.NewTextHandler(io.Discard, nil)), DispatcherOptions{Timeout: time.Second, MaxAttempts: maxAttempts})
	if err != nil {
		t.Fatal(err)
	}
	return dispatcher
}

func feed(tenant string, ids ...string) []domain.Event {
	events := make([]domain.Event, len(ids))
	for i, id := range ids {
		events[i] = domain.Event{ID: id, Sequence: int64(i + 1), Type: "member.updated.v1", TenantID: tenant}
	}
	return events
}

// drain runs steps until the store has nothing due or limit steps ran.
func drain(t *testing.T, dispatcher *Dispatcher, limit int) {
	t.Helper()
	for range limit {
		worked, err := dispatcher.Step(t.Context(), "sample")
		if err != nil {
			t.Fatal(err)
		}
		if !worked {
			return
		}
	}
	t.Fatalf("still working after %d steps", limit)
}

func TestDispatcherRedeliversAFailedEventBeforeTheNext(t *testing.T) {
	store := &memoryEvents{events: feed(tenantA, "a", "b")}
	plugin := &scriptedPlugin{subscription: domain.Subscription{EventTypes: []string{"member.updated.v1"}}, script: []error{errors.New("busy")}}
	drain(t, newTestDispatcher(t, store, plugin, &activeTenants{active: map[string]bool{tenantA: true}}, 3), 10)
	if !slices.Equal(plugin.seen, []string{"a", "a", "b"}) {
		t.Fatalf("deliveries = %v, want a a b", plugin.seen)
	}
	if !slices.Equal(store.delays, []time.Duration{5 * time.Second}) || !slices.Equal(store.failures, []domain.Failure{domain.FailureFailed}) {
		t.Fatalf("retries = %v %v", store.delays, store.failures)
	}
	if !slices.Equal(store.delivered, []bool{true, true}) || store.position != 2 {
		t.Fatalf("completions = %v at %d", store.delivered, store.position)
	}
}

func TestDispatcherRecordsAnExhaustedEventAndMovesOn(t *testing.T) {
	store := &memoryEvents{events: feed(tenantA, "a", "b")}
	failing := errors.New("refused")
	plugin := &scriptedPlugin{subscription: domain.Subscription{EventTypes: []string{"member.updated.v1"}}, script: []error{failing, failing, failing}}
	drain(t, newTestDispatcher(t, store, plugin, &activeTenants{active: map[string]bool{tenantA: true}}, 3), 10)
	if !slices.Equal(plugin.seen, []string{"a", "a", "a", "b"}) {
		t.Fatalf("deliveries = %v", plugin.seen)
	}
	if !slices.Equal(store.failed, []string{"a"}) || !slices.Equal(store.delays, []time.Duration{5 * time.Second, 10 * time.Second}) {
		t.Fatalf("failed %v after delays %v", store.failed, store.delays)
	}
	if !slices.Equal(store.delivered, []bool{true}) || store.position != 2 {
		t.Fatalf("completions = %v at %d", store.delivered, store.position)
	}
}

func TestRetryDelayDoublesFromFiveSecondsToFifteenMinutes(t *testing.T) {
	for attempts, want := range map[int]time.Duration{1: 5 * time.Second, 2: 10 * time.Second, 3: 20 * time.Second, 8: 640 * time.Second, 9: 15 * time.Minute, 50: 15 * time.Minute} {
		if got := RetryDelay(attempts); got != want {
			t.Errorf("RetryDelay(%d) = %s, want %s", attempts, got, want)
		}
	}
}

func TestDispatcherSkipsTheEventsOfInactiveTenants(t *testing.T) {
	store := &memoryEvents{events: []domain.Event{
		{ID: "a", Sequence: 1, Type: "member.updated.v1", TenantID: tenantA},
		{ID: "b", Sequence: 2, Type: "member.updated.v1", TenantID: tenantB},
		{ID: "c", Sequence: 3, Type: "member.updated.v1", TenantID: tenantA},
	}}
	activity := &activeTenants{active: map[string]bool{tenantA: true}}
	plugin := &scriptedPlugin{subscription: domain.Subscription{EventTypes: []string{"member.updated.v1"}}}
	drain(t, newTestDispatcher(t, store, plugin, activity, 3), 10)
	if !slices.Equal(plugin.seen, []string{"a", "c"}) || !slices.Equal(store.delivered, []bool{true, false, true}) {
		t.Fatalf("deliveries = %v, completions = %v", plugin.seen, store.delivered)
	}
}

func TestDispatcherRereadsTheActivationBeforeARetry(t *testing.T) {
	store := &memoryEvents{events: feed(tenantA, "a")}
	activity := &activeTenants{active: map[string]bool{tenantA: true}}
	plugin := &scriptedPlugin{subscription: domain.Subscription{EventTypes: []string{"member.updated.v1"}}, script: []error{errors.New("busy")}}
	dispatcher := newTestDispatcher(t, store, plugin, activity, 3)
	if _, err := dispatcher.Step(t.Context(), "sample"); err != nil {
		t.Fatal(err)
	}
	activity.mu.Lock()
	activity.active[tenantA] = false
	activity.mu.Unlock()
	drain(t, dispatcher, 5)
	if !slices.Equal(plugin.seen, []string{"a"}) || !slices.Equal(store.delivered, []bool{false}) {
		t.Fatalf("a disabled tenant got %v, completions %v", plugin.seen, store.delivered)
	}
}

func TestDispatcherKeepsTheEventWhenTheActivationCannotBeRead(t *testing.T) {
	store := &memoryEvents{events: feed(tenantA, "a")}
	plugin := &scriptedPlugin{subscription: domain.Subscription{EventTypes: []string{"member.updated.v1"}}}
	dispatcher := newTestDispatcher(t, store, plugin, &activeTenants{err: errors.New("database down")}, 3)
	if worked, err := dispatcher.Step(t.Context(), "sample"); !worked || err == nil {
		t.Fatalf("Step = %t, %v", worked, err)
	}
	if len(plugin.seen) != 0 || store.position != 0 || store.attempts != 0 || !slices.Equal(store.released, []time.Duration{5 * time.Second}) {
		t.Fatalf("seen %v, position %d, attempts %d, released %v", plugin.seen, store.position, store.attempts, store.released)
	}
}

// A stalled activation read ends with the delivery deadline, inside the
// lease: the plugin is never called once another replica may own the event.
func TestDispatcherBoundsTheActivationReadByTheDeliveryDeadline(t *testing.T) {
	store := &memoryEvents{events: feed(tenantA, "a")}
	plugin := &scriptedPlugin{subscription: domain.Subscription{EventTypes: []string{"member.updated.v1"}}}
	dispatcher, err := NewDispatcher(store, plugin, &activeTenants{block: true}, slog.New(slog.NewTextHandler(io.Discard, nil)), DispatcherOptions{Timeout: 20 * time.Millisecond, MaxAttempts: 3})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		if worked, err := dispatcher.Step(t.Context(), "sample"); !worked || !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("Step = %t, %v", worked, err)
		}
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the activation read outlived the delivery deadline")
	}
	if len(plugin.seen) != 0 || store.attempts != 0 || !slices.Equal(store.released, []time.Duration{5 * time.Second}) {
		t.Fatalf("seen %v, attempts %d, released %v", plugin.seen, store.attempts, store.released)
	}
}

// At shutdown, the cancelled activation read is not reported, but a release
// that failed is.
func TestDispatcherReportsAFailedReleaseAtShutdown(t *testing.T) {
	store := &failingRelease{memoryEvents: memoryEvents{events: feed(tenantA, "a")}}
	plugin := &scriptedPlugin{subscription: domain.Subscription{EventTypes: []string{"member.updated.v1"}}}
	dispatcher, err := NewDispatcher(store, plugin, &activeTenants{block: true}, slog.New(slog.NewTextHandler(io.Discard, nil)), DispatcherOptions{Timeout: time.Minute, MaxAttempts: 3})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(10*time.Millisecond, cancel)
	if _, err := dispatcher.Step(ctx, "sample"); !errors.Is(err, errReleaseFailed) || errors.Is(err, context.Canceled) {
		t.Fatalf("Step = %v", err)
	}
}

var errReleaseFailed = errors.New("release failed")

type failingRelease struct{ memoryEvents }

func (*failingRelease) Release(context.Context, domain.EventClaim, time.Duration) error {
	return errReleaseFailed
}

func TestDispatcherDeliversEveryTenantToAPlatformPlugin(t *testing.T) {
	store := &memoryEvents{events: []domain.Event{
		{ID: "a", Sequence: 1, Type: "tenant.created.v1", TenantID: tenantA},
		{ID: "b", Sequence: 2, Type: "tenant.created.v1", TenantID: tenantB},
	}}
	plugin := &scriptedPlugin{subscription: domain.Subscription{EventTypes: []string{"tenant.created.v1"}, Platform: true}}
	drain(t, newTestDispatcher(t, store, plugin, &activeTenants{err: errors.New("never read")}, 3), 10)
	if !slices.Equal(plugin.seen, []string{"a", "b"}) {
		t.Fatalf("deliveries = %v", plugin.seen)
	}
}

func TestDispatcherClassifiesFailures(t *testing.T) {
	for _, test := range []struct {
		name    string
		deliver func(context.Context) error
		want    domain.Failure
	}{
		{"error", func(context.Context) error { return errors.New("refused") }, domain.FailureFailed},
		{"unavailable", func(context.Context) error { return fmt.Errorf("process exited: %w", domain.ErrPluginUnavailable) }, domain.FailureUnavailable},
		{"timeout", func(ctx context.Context) error { <-ctx.Done(); return errors.New("deadline") }, domain.FailureTimeout},
	} {
		t.Run(test.name, func(t *testing.T) {
			store := &memoryEvents{events: feed(tenantA, "a")}
			plugin := &scriptedPlugin{subscription: domain.Subscription{EventTypes: []string{"member.updated.v1"}, Platform: true}, deliver: test.deliver}
			dispatcher, err := NewDispatcher(store, plugin, &activeTenants{}, slog.New(slog.NewTextHandler(io.Discard, nil)), DispatcherOptions{Timeout: 20 * time.Millisecond, MaxAttempts: 3})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := dispatcher.Step(t.Context(), "sample"); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(store.failures, []domain.Failure{test.want}) {
				t.Fatalf("failures = %v, want %s", store.failures, test.want)
			}
		})
	}
}

func TestDispatcherMovesPastATypeThePluginNoLongerTakes(t *testing.T) {
	store := &memoryEvents{events: feed(tenantA, "a")}
	plugin := &scriptedPlugin{subscription: domain.Subscription{EventTypes: []string{"member.updated.v1"}, Platform: true}, script: []error{fmt.Errorf("restarted: %w", domain.ErrNotSubscribed)}}
	drain(t, newTestDispatcher(t, store, plugin, &activeTenants{}, 3), 5)
	if !slices.Equal(store.delivered, []bool{false}) || len(store.failures) != 0 {
		t.Fatalf("completions = %v, failures = %v", store.delivered, store.failures)
	}
}

func TestDispatcherReleasesTheEventOnShutdown(t *testing.T) {
	store := &memoryEvents{events: feed(tenantA, "a")}
	ctx, cancel := context.WithCancel(t.Context())
	plugin := &scriptedPlugin{subscription: domain.Subscription{EventTypes: []string{"member.updated.v1"}, Platform: true}, deliver: func(context.Context) error {
		cancel()
		return context.Canceled
	}}
	if _, err := newTestDispatcher(t, store, plugin, &activeTenants{}, 3).Step(ctx, "sample"); err != nil {
		t.Fatal(err)
	}
	if store.attempts != 0 || store.position != 0 || !slices.Equal(store.released, []time.Duration{0}) {
		t.Fatalf("attempts %d, position %d, released %v", store.attempts, store.position, store.released)
	}
}

func TestDispatcherWaitsForALoadedSubscriber(t *testing.T) {
	store := &memoryEvents{events: feed(tenantA, "a")}
	worked, err := newTestDispatcher(t, store, &scriptedPlugin{}, &activeTenants{}, 3).Step(t.Context(), "sample")
	if worked || err != nil || store.leases != 0 {
		t.Fatalf("Step = %t, %v after %d claims", worked, err, store.leases)
	}
}

func TestDispatcherRunStopsWithItsContext(t *testing.T) {
	store := &memoryEvents{events: feed(tenantA, "a", "b")}
	plugin := &scriptedPlugin{subscription: domain.Subscription{EventTypes: []string{"member.updated.v1"}, Platform: true}}
	dispatcher, err := NewDispatcher(store, plugin, &activeTenants{}, slog.New(slog.NewTextHandler(io.Discard, nil)), DispatcherOptions{Timeout: time.Second, MaxAttempts: 3, Poll: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- dispatcher.Run(ctx, "sample") }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		store.mu.Lock()
		position := store.position
		store.mu.Unlock()
		if position == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("events not delivered")
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run = %v", err)
	}
}
