package service

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/beewii/rag/internal/core/plugins/domain"
)

const (
	tenant    = "00000000-0000-0000-0000-000000000001"
	other     = "00000000-0000-0000-0000-000000000002"
	user      = "00000000-0000-0000-0000-000000000011"
	principal = "00000000-0000-0000-0000-000000000021"
)

type fakeStore struct {
	mu          sync.Mutex
	activations []domain.Activation
	// byTenant, when set, answers the activations of the tenants it lists.
	byTenant  map[string][]domain.Activation
	offers    []domain.Offer
	withdrawn []string
	err       error
	changeErr error
	changed   bool
	calls     []string
}

func (f *fakeStore) Offers(context.Context) ([]domain.Offer, error) { return f.offers, f.err }

func (f *fakeStore) ReplaceOffer(_ context.Context, _ domain.PlatformActor, offer domain.Offer, expected int64) ([]string, error) {
	f.calls = append(f.calls, "offer "+offer.Plugin+" "+strings.Join(offer.TenantIDs, ","))
	return f.withdrawn, f.changeErr
}

func (f *fakeStore) OfferToAllTenants(_ context.Context, plugin string) error {
	f.calls = append(f.calls, "offer all "+plugin)
	return f.changeErr
}

func (f *fakeStore) Activations(_ context.Context, tenantID string) ([]domain.Activation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if activations, ok := f.byTenant[tenantID]; ok {
		return activations, f.err
	}
	return f.activations, f.err
}

func (f *fakeStore) Enable(_ context.Context, actor domain.TenantActor, plugin string) (bool, error) {
	f.calls = append(f.calls, "enable "+plugin+" "+actor.TenantID)
	return f.changed, f.changeErr
}

func (f *fakeStore) Disable(_ context.Context, actor domain.TenantActor, plugin string) (bool, error) {
	f.calls = append(f.calls, "disable "+plugin+" "+actor.TenantID)
	return f.changed, f.changeErr
}

type fakeHooks struct {
	err   error
	calls []string
	// canceled records whether a disable hook saw a canceled context.
	canceled bool
}

func (f *fakeHooks) OnEnable(_ context.Context, plugin, tenantID string) error {
	f.calls = append(f.calls, "on_enable "+plugin+" "+tenantID)
	return f.err
}

func (f *fakeHooks) OnDisable(ctx context.Context, plugin, tenantID string) error {
	f.calls = append(f.calls, "on_disable "+plugin+" "+tenantID)
	f.canceled = f.canceled || ctx.Err() != nil
	return f.err
}

func (f *fakeHooks) OnTenantPurge(_ context.Context, tenantID string, plugins []string) {
	f.calls = append(f.calls, "on_purge "+tenantID+" "+strings.Join(plugins, ","))
}

func newService(t *testing.T, store *fakeStore, hooks *fakeHooks) (*Service, *bytes.Buffer) {
	t.Helper()
	var logs bytes.Buffer
	service, err := New(store, hooks, slog.New(slog.NewTextHandler(&logs, nil)))
	if err != nil {
		t.Fatal(err)
	}
	return service, &logs
}

func TestNewRequiresItsDependencies(t *testing.T) {
	if _, err := New(nil, &fakeHooks{}, slog.New(slog.DiscardHandler)); err == nil {
		t.Fatal("a service without a store was built")
	}
}

func TestEnableRunsTheHookBeforeTheStore(t *testing.T) {
	actor := domain.TenantActor{TenantID: tenant, UserID: user}
	offered := []domain.Activation{{Plugin: "reports", Offered: true}}
	for name, test := range map[string]struct {
		activations []domain.Activation
		hookErr     error
		storeErr    error
		want        error
		calls       []string
	}{
		"offered":     {activations: offered, calls: []string{"on_enable reports " + tenant, "enable reports " + tenant}},
		"active":      {activations: []domain.Activation{{Plugin: "reports", Offered: true, Enabled: true}}},
		"not offered": {activations: []domain.Activation{{Plugin: "reports", Enabled: true, Recorded: true}}, want: domain.ErrNotOffered},
		"unknown":     {want: domain.ErrNotOffered},
		// The hook refused: the store is never asked, the plugin stays off.
		"hook fails": {activations: offered, hookErr: errors.New("refused"), want: domain.ErrHook, calls: []string{"on_enable reports " + tenant}},
		// The offer was withdrawn during the hook: the store refuses.
		"withdrawn meanwhile": {activations: offered, storeErr: domain.ErrNotOffered, want: domain.ErrNotOffered, calls: []string{"on_enable reports " + tenant, "enable reports " + tenant}},
	} {
		t.Run(name, func(t *testing.T) {
			store := &fakeStore{activations: test.activations, changeErr: test.storeErr, changed: true}
			hooks := &fakeHooks{err: test.hookErr}
			service, _ := newService(t, store, hooks)
			err := service.Enable(context.Background(), actor, "reports")
			if !errors.Is(err, test.want) || (test.want == nil && err != nil) {
				t.Fatalf("err = %v, want %v", err, test.want)
			}
			if calls := append(slices.Clone(hooks.calls), store.calls...); !slices.Equal(calls, test.calls) {
				t.Fatalf("calls = %v, want %v", calls, test.calls)
			}
		})
	}
}

func TestDisableTellsThePluginOnceCommitted(t *testing.T) {
	actor := domain.TenantActor{TenantID: tenant, UserID: user}
	store := &fakeStore{changed: true}
	hooks := &fakeHooks{err: errors.New("down")}
	service, logs := newService(t, store, hooks)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	// A failed hook, on a request already gone, leaves the change made.
	if err := service.Disable(ctx, actor, "reports"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(hooks.calls, []string{"on_disable reports " + tenant}) || hooks.canceled || !strings.Contains(logs.String(), "plugin disable hook failed") {
		t.Fatalf("hooks %v canceled=%v logs %s", hooks.calls, hooks.canceled, logs)
	}
	// Disabling a plugin that is off tells nobody.
	store.changed, hooks.calls = false, nil
	if err := service.Disable(context.Background(), actor, "reports"); err != nil || len(hooks.calls) != 0 {
		t.Fatalf("no-op disable: %v %v", err, hooks.calls)
	}
	store.changeErr = domain.ErrFrozen
	if err := service.Disable(context.Background(), actor, "reports"); !errors.Is(err, domain.ErrFrozen) || len(hooks.calls) != 0 {
		t.Fatalf("frozen tenant: %v %v", err, hooks.calls)
	}
	var invalid *domain.ValidationError
	if err := service.Disable(context.Background(), domain.TenantActor{TenantID: "nope"}, "reports"); !errors.As(err, &invalid) {
		t.Fatalf("invalid tenant: %v", err)
	}
}

func TestSetOfferDisablesTheWithdrawnTenants(t *testing.T) {
	store := &fakeStore{withdrawn: []string{other}}
	hooks := &fakeHooks{}
	service, _ := newService(t, store, hooks)
	offer := domain.Offer{Plugin: "reports", TenantIDs: []string{tenant, " " + tenant}}
	if err := service.SetOffer(context.Background(), domain.PlatformActor{PrincipalID: principal}, offer, 2); err != nil {
		t.Fatal(err)
	}
	service.withdrawals.Wait()
	if !slices.Equal(store.calls, []string{"offer reports " + tenant}) || !slices.Equal(hooks.calls, []string{"on_disable reports " + other}) {
		t.Fatalf("store %v hooks %v", store.calls, hooks.calls)
	}
	// A stale revision changes nothing and tells nobody.
	store.calls, hooks.calls, store.changeErr = nil, nil, domain.ErrRevisionConflict
	err := service.SetOffer(context.Background(), domain.PlatformActor{PrincipalID: principal}, offer, 1)
	service.withdrawals.Wait()
	if !errors.Is(err, domain.ErrRevisionConflict) || len(hooks.calls) != 0 {
		t.Fatalf("conflict: %v %v", err, hooks.calls)
	}
	var invalid *domain.ValidationError
	for _, test := range []struct {
		actor domain.PlatformActor
		offer domain.Offer
	}{
		{domain.PlatformActor{PrincipalID: principal}, domain.Offer{Plugin: "reports", TenantIDs: []string{"not-a-uuid"}}},
		{domain.PlatformActor{PrincipalID: principal}, domain.Offer{Plugin: "Reports"}},
		{domain.PlatformActor{PrincipalID: principal}, domain.Offer{Plugin: "reports", Revision: -1}},
		{domain.PlatformActor{}, domain.Offer{Plugin: "reports", AllTenants: true}},
	} {
		if err := service.SetOffer(context.Background(), test.actor, test.offer, 0); !errors.As(err, &invalid) {
			t.Errorf("%+v: %v", test, err)
		}
	}
}

func TestActiveNeedsAnOfferAndAnActivation(t *testing.T) {
	store := &fakeStore{activations: []domain.Activation{
		{Plugin: "on", Offered: true, Enabled: true},
		{Plugin: "withdrawn", Enabled: true, Recorded: true},
		{Plugin: "offered", Offered: true},
	}}
	service, _ := newService(t, store, &fakeHooks{})
	for plugin, want := range map[string]bool{"on": true, "withdrawn": false, "offered": false, "missing": false} {
		if active, err := service.Active(context.Background(), tenant, plugin); err != nil || active != want {
			t.Errorf("%s: %v %v, want %v", plugin, active, err, want)
		}
	}
	store.err = errors.New("down")
	if _, err := service.Active(context.Background(), tenant, "on"); err == nil {
		t.Fatal("a failed read was active")
	}
}

func TestNotifyTenantPurgeNeverHoldsThePurge(t *testing.T) {
	store := &fakeStore{activations: []domain.Activation{
		{Plugin: "enabled", Offered: true, Enabled: true, Recorded: true},
		{Plugin: "withdrawn", Recorded: true},
		{Plugin: "offered", Offered: true},
	}}
	hooks := &fakeHooks{}
	service, logs := newService(t, store, hooks)
	service.NotifyTenantPurge(context.Background(), tenant)
	if !slices.Equal(hooks.calls, []string{"on_purge " + tenant + " enabled,withdrawn"}) {
		t.Fatalf("hooks = %v", hooks.calls)
	}
	// Without the history, platform plugins still hear of it.
	store.err, hooks.calls = errors.New("down"), nil
	service.NotifyTenantPurge(context.Background(), tenant)
	if !slices.Equal(hooks.calls, []string{"on_purge " + tenant + " "}) || !strings.Contains(logs.String(), "list the plugins of a purged tenant") {
		t.Fatalf("hooks = %v, logs %s", hooks.calls, logs)
	}
}

// A withdrawal answers once committed: its hooks never hold the request.
func TestSetOfferAnswersBeforeTheWithdrawalHooks(t *testing.T) {
	store := &fakeStore{withdrawn: []string{tenant, other}}
	release := make(chan struct{})
	hooks := &blockingHooks{release: release}
	service, err := New(store, hooks, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	if err := service.SetOffer(ctx, domain.PlatformActor{PrincipalID: principal}, domain.Offer{Plugin: "reports", AllTenants: true}, 1); err != nil {
		t.Fatal(err)
	}
	// The request is gone before any hook ran; the hooks still run, in order.
	cancel()
	close(release)
	service.withdrawals.Wait()
	if !slices.Equal(hooks.calls, []string{"on_disable reports " + tenant, "on_disable reports " + other}) || hooks.canceled {
		t.Fatalf("hooks = %v, canceled=%v", hooks.calls, hooks.canceled)
	}
}

// blockingHooks reports each disable hook on started, then holds it until
// release is closed.
type blockingHooks struct {
	fakeHooks
	started chan string
	release chan struct{}
}

func (b *blockingHooks) OnDisable(ctx context.Context, plugin, tenantID string) error {
	if b.started != nil {
		b.started <- tenantID
	}
	<-b.release
	return b.fakeHooks.OnDisable(ctx, plugin, tenantID)
}

// A withdrawal hook queued behind slower ones is skipped once a later offer
// and enable turned the plugin on again for that tenant.
func TestWithdrawalSkipsATenantActiveAgain(t *testing.T) {
	store := &fakeStore{withdrawn: []string{tenant, other}}
	release := make(chan struct{})
	hooks := &blockingHooks{started: make(chan string, 1), release: release}
	service, err := New(store, hooks, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	if err := service.SetOffer(context.Background(), domain.PlatformActor{PrincipalID: principal}, domain.Offer{Plugin: "reports"}, 1); err != nil {
		t.Fatal(err)
	}
	// While the first tenant's hook runs, the second is offered and enabled
	// again.
	if first := <-hooks.started; first != tenant {
		t.Fatalf("first hook for %s", first)
	}
	store.mu.Lock()
	store.byTenant = map[string][]domain.Activation{other: {{Plugin: "reports", Offered: true, Enabled: true, Recorded: true}}}
	store.mu.Unlock()
	close(release)
	service.withdrawals.Wait()
	if want := []string{"on_disable reports " + tenant}; !slices.Equal(hooks.calls, want) {
		t.Fatalf("hooks = %v, want %v", hooks.calls, want)
	}
	// A failed read skips the hook rather than risk a stale one.
	hooks.calls, hooks.started = nil, nil
	store.mu.Lock()
	store.activations, store.err = nil, errors.New("down")
	store.mu.Unlock()
	if err := service.SetOffer(context.Background(), domain.PlatformActor{PrincipalID: principal}, domain.Offer{Plugin: "reports"}, 2); err != nil {
		t.Fatal(err)
	}
	service.withdrawals.Wait()
	if len(hooks.calls) != 0 {
		t.Fatalf("hooks after a failed read: %v", hooks.calls)
	}
}

func TestOfferToAllTenantsOffersEachPlugin(t *testing.T) {
	store := &fakeStore{}
	service, _ := newService(t, store, &fakeHooks{})
	if err := service.OfferToAllTenants(context.Background(), []string{"reports", "audit"}); err != nil {
		t.Fatal(err)
	}
	if want := []string{"offer all reports", "offer all audit"}; !slices.Equal(store.calls, want) {
		t.Fatalf("calls = %v, want %v", store.calls, want)
	}
	store.calls = nil
	if err := service.OfferToAllTenants(context.Background(), []string{"reports", "Bad"}); err == nil || len(store.calls) != 1 {
		t.Fatalf("a malformed name: error = %v, calls = %v", err, store.calls)
	}
	store.calls, store.changeErr = nil, errors.New("down")
	if err := service.OfferToAllTenants(context.Background(), []string{"reports", "audit"}); !errors.Is(err, store.changeErr) || len(store.calls) != 1 {
		t.Fatalf("a store failure: error = %v, calls = %v", err, store.calls)
	}
}
