//go:build integration

package persistence

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/beewii/rag/internal/adapter/driven/persistence/migrations"
	authdomain "github.com/beewii/rag/internal/core/auth/domain"
	platformdomain "github.com/beewii/rag/internal/core/platform/domain"
	plugindomain "github.com/beewii/rag/internal/core/plugins/domain"
	"github.com/beewii/rag/internal/core/tenancy/domain"
)

func TestPluginActivationStoreOffersAndActivations(t *testing.T) {
	f := newPlatformStoreFixture(t)
	ctx := t.Context()
	provision := journalPool(t, f, "rag_provisioner")
	app := journalPool(t, f, "rag_app")
	owner := journalPool(t, f, "rag")
	worker := journalPool(t, f, "rag_webhook")
	const (
		tenantA = "94000000-0000-0000-0000-00000000000a"
		tenantB = "94000000-0000-0000-0000-00000000000b"
		tenantC = "94000000-0000-0000-0000-00000000000c"
		unknown = "94000000-0000-0000-0000-0000000000ff"
		user    = "94000000-0000-0000-0000-000000000011"
	)
	tenancy := NewTenancyStore(provision)
	for _, id := range []string{tenantA, tenantB, tenantC} {
		if _, err := tenancy.EnsureTenant(ctx, journalActor, domain.Tenant{ID: id, Slug: "activation-" + id[len(id)-1:], Name: "Activation", Status: domain.StatusActive}, nil); err != nil {
			t.Fatal(err)
		}
	}
	store := NewPluginActivationStore(app)
	platform := plugindomain.PlatformActor{PrincipalID: f.actor.ID}
	actor := func(tenant string) plugindomain.TenantActor {
		return plugindomain.TenantActor{TenantID: tenant, UserID: user}
	}
	state := func(tenant string) map[string]plugindomain.Activation {
		t.Helper()
		activations, err := store.Activations(ctx, tenant)
		if err != nil {
			t.Fatal(err)
		}
		byPlugin := map[string]plugindomain.Activation{}
		for _, activation := range activations {
			byPlugin[activation.Plugin] = activation
		}
		return byPlugin
	}

	// Nothing is offered: enabling is refused and nothing is recorded.
	if _, err := store.Enable(ctx, actor(tenantA), "reports"); !errors.Is(err, plugindomain.ErrNotOffered) {
		t.Fatalf("enable before an offer: %v", err)
	}

	// Concurrent first offers from the same view: exactly one wins.
	var wg sync.WaitGroup
	results := make(chan error, 6)
	for range 6 {
		wg.Go(func() {
			_, err := store.ReplaceOffer(ctx, platform, plugindomain.Offer{Plugin: "reports", TenantIDs: []string{tenantA, tenantB}}, 0)
			results <- err
		})
	}
	wg.Wait()
	close(results)
	won := 0
	for err := range results {
		switch {
		case err == nil:
			won++
		case !errors.Is(err, plugindomain.ErrRevisionConflict):
			t.Fatal(err)
		}
	}
	if won != 1 {
		t.Fatalf("%d concurrent first offers won", won)
	}
	offers, err := store.Offers(ctx)
	if err != nil || len(offers) != 1 || offers[0].Revision != 1 || !slices.Equal(offers[0].TenantIDs, []string{tenantA, tenantB}) {
		t.Fatalf("offers = %+v, %v", offers, err)
	}
	if _, err := store.ReplaceOffer(ctx, platform, plugindomain.Offer{Plugin: "reports", AllTenants: true}, 0); !errors.Is(err, plugindomain.ErrRevisionConflict) {
		t.Fatalf("stale offer: %v", err)
	}
	if _, err := store.ReplaceOffer(ctx, platform, plugindomain.Offer{Plugin: "reports", TenantIDs: []string{unknown}}, 1); !errors.Is(err, plugindomain.ErrUnknownTenant) {
		t.Fatalf("offer to an unknown tenant: %v", err)
	}

	// Offered, off until enabled; enabled once records it, twice changes
	// nothing.
	if got := state(tenantA)["reports"]; !got.Offered || got.Enabled || got.Recorded {
		t.Fatalf("offered state = %+v", got)
	}
	for _, expected := range []bool{true, false} {
		if changed, err := store.Enable(ctx, actor(tenantA), "reports"); err != nil || changed != expected {
			t.Fatalf("enable = %v, %v, want %v", changed, err, expected)
		}
	}
	if _, err := store.Enable(ctx, actor(tenantB), "reports"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Enable(ctx, actor(tenantC), "reports"); !errors.Is(err, plugindomain.ErrNotOffered) {
		t.Fatalf("enable for an unlisted tenant: %v", err)
	}
	if got := state(tenantA)["reports"]; !got.Active() || !got.Recorded {
		t.Fatalf("enabled state = %+v", got)
	}
	if got, ok := state(tenantC)["reports"]; !ok || got.Offered || got.Recorded {
		t.Fatalf("unlisted state = %+v", got)
	}

	// Row security: a tenant sees its own activations and audit only.
	var visible int
	if err := withTenantReadOnly(ctx, app, tenantA, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT (SELECT count(*) FROM plugin_activations) + (SELECT count(*) FROM plugin_activation_events)`).Scan(&visible)
	}); err != nil || visible != 2 {
		t.Fatalf("tenant A sees %d rows, want its own 2: %v", visible, err)
	}
	if err := app.QueryRow(ctx, `SELECT count(*) FROM plugin_activations`).Scan(&visible); err != nil || visible != 0 {
		t.Fatalf("no tenant context sees %d activations: %v", visible, err)
	}

	// Disable, then enable again.
	for _, step := range []struct {
		enable  bool
		changed bool
	}{{false, true}, {false, false}, {true, true}} {
		var changed bool
		var err error
		if step.enable {
			changed, err = store.Enable(ctx, actor(tenantA), "reports")
		} else {
			changed, err = store.Disable(ctx, actor(tenantA), "reports")
		}
		if err != nil || changed != step.changed {
			t.Fatalf("step %+v: %v, %v", step, changed, err)
		}
	}

	// Withdrawing tenant B disables it there, in the same change, and
	// reports it; tenant A stays on.
	withdrawn, err := store.ReplaceOffer(ctx, platform, plugindomain.Offer{Plugin: "reports", TenantIDs: []string{tenantA}}, 1)
	if err != nil || !slices.Equal(withdrawn, []string{tenantB}) {
		t.Fatalf("withdrawn = %v, %v", withdrawn, err)
	}
	if got := state(tenantB)["reports"]; got.Offered || got.Enabled || !got.Recorded {
		t.Fatalf("withdrawn state = %+v", got)
	}
	if got := state(tenantA)["reports"]; !got.Active() {
		t.Fatalf("kept tenant = %+v", got)
	}
	// Offered again, the plugin stays off until the tenant enables it.
	if _, err := store.ReplaceOffer(ctx, platform, plugindomain.Offer{Plugin: "reports", AllTenants: true}, 2); err != nil {
		t.Fatal(err)
	}
	if got := state(tenantB)["reports"]; !got.Offered || got.Enabled {
		t.Fatalf("offered again = %+v", got)
	}
	if got := state(tenantC)["reports"]; !got.Offered {
		t.Fatalf("an offer to all tenants misses C: %+v", got)
	}

	var actions []string
	if err := withTenantReadOnly(ctx, app, tenantB, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT action || ' ' || actor_id::text FROM plugin_activation_events ORDER BY occurred_at, action`)
		if err != nil {
			return err
		}
		actions, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	}); err != nil || !slices.Equal(actions, []string{"enabled " + user, "withdrawn " + f.actor.ID}) {
		t.Fatalf("tenant B audit = %v, %v", actions, err)
	}
	var tenancyFacts int
	if err := owner.QueryRow(ctx, `SELECT count(*) FROM tenancy_events WHERE subject_type LIKE '%plugin%' OR action LIKE '%plugin%'`).Scan(&tenancyFacts); err != nil || tenancyFacts != 0 {
		t.Fatalf("activation audit reached tenancy_events: %d, %v", tenancyFacts, err)
	}

	// An enable and a withdrawal racing on the same offer: the tenant ends
	// either withdrawn and off, or offered; never on without the offer.
	for round := range 5 {
		revision := int64(3 + 2*round)
		if _, err := store.Disable(ctx, actor(tenantC), "reports"); err != nil {
			t.Fatal(err)
		}
		var race sync.WaitGroup
		race.Go(func() { _, _ = store.Enable(ctx, actor(tenantC), "reports") })
		race.Go(func() {
			if _, err := store.ReplaceOffer(ctx, platform, plugindomain.Offer{Plugin: "reports", TenantIDs: []string{tenantA}}, revision); err != nil {
				t.Error(err)
			}
		})
		race.Wait()
		if got := state(tenantC)["reports"]; got.Enabled || got.Offered {
			t.Fatalf("round %d: C = %+v", round, got)
		}
		if _, err := store.ReplaceOffer(ctx, platform, plugindomain.Offer{Plugin: "reports", AllTenants: true}, revision+1); err != nil {
			t.Fatal(err)
		}
	}

	// plugin_activated_tenants answers the plugin role it names only.
	if _, err := owner.Exec(ctx, `SELECT plugin_activated_tenants()`); err != nil {
		t.Fatalf("owner call: %v", err)
	}
	if _, err := app.Exec(ctx, `SELECT plugin_activated_tenants()`); err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Fatalf("the application ran plugin_activated_tenants: %v", err)
	}

	// The down migration refuses while offers or activations remain.
	down, err := migrations.Files.ReadFile("000040_plugin_activation.down.sql")
	if err != nil {
		t.Fatal(err)
	}
	tx, err := owner.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_, downErr := tx.Exec(ctx, string(down))
	_ = tx.Rollback(ctx)
	if downErr == nil || !strings.Contains(downErr.Error(), "plugin offers or activations exist") {
		t.Fatalf("down migration with rows: %v", downErr)
	}

	// A tenant pending deletion is frozen: no change of its own, and a
	// withdrawal leaves its row, the offer alone turning the plugin off.
	if _, err := store.Enable(ctx, actor(tenantB), "reports"); err != nil {
		t.Fatal(err)
	}
	life := NewLifecycleStore(provision)
	deletion, err := life.ScheduleDeletion(ctx, journalActor, "tenant", tenantB, tenantB, nil, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Disable(ctx, actor(tenantB), "reports"); !errors.Is(err, plugindomain.ErrFrozen) {
		t.Fatalf("disable for a frozen tenant: %v", err)
	}
	if _, err := store.Enable(ctx, actor(tenantB), "other"); !errors.Is(err, plugindomain.ErrFrozen) {
		t.Fatalf("enable for a frozen tenant: %v", err)
	}
	offers, err = store.Offers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	withdrawn, err = store.ReplaceOffer(ctx, platform, plugindomain.Offer{Plugin: "reports", TenantIDs: []string{tenantA}}, offers[0].Revision)
	if err != nil || len(withdrawn) != 0 {
		t.Fatalf("withdrawal with a frozen tenant: %v, %v", withdrawn, err)
	}
	if got := state(tenantB)["reports"]; got.Active() || !got.Enabled || !got.Recorded {
		t.Fatalf("frozen tenant = %+v", got)
	}

	// The purge notice runs before the tenant purge, and the purge removes
	// the activations with the tenant.
	if _, err := life.ConfirmExport(ctx, journalActor, "tenant", tenantB, tenantB, &domain.WriteCondition{UpdatedAtMicros: []int64{deletion.DeletedAt.UnixMicro()}}, strings.Repeat("c", 64)); err != nil {
		t.Fatal(err)
	}
	if _, err := owner.Exec(ctx, `UPDATE resource_deletions SET deleted_at=clock_timestamp()-interval '2 hours',purge_after=clock_timestamp()-interval '1 hour' WHERE tenant_id=$1`, tenantB); err != nil {
		t.Fatal(err)
	}
	// The tenant holds activation and audit rows before its purge, so the
	// count after it proves the cascade.
	var before int
	if err := owner.QueryRow(ctx, `SELECT (SELECT count(*) FROM plugin_activations WHERE tenant_id=$1) + (SELECT count(*) FROM plugin_activation_events WHERE tenant_id=$1)`, tenantB).Scan(&before); err != nil || before == 0 {
		t.Fatalf("tenant B holds %d plugin rows before its purge: %v", before, err)
	}
	// Tenant C is due too, after B: another worker purges it while B is
	// notified, so C is neither notified nor purged twice.
	deletionC, err := life.ScheduleDeletion(ctx, journalActor, "tenant", tenantC, tenantC, nil, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := life.ConfirmExport(ctx, journalActor, "tenant", tenantC, tenantC, &domain.WriteCondition{UpdatedAtMicros: []int64{deletionC.DeletedAt.UnixMicro()}}, strings.Repeat("d", 64)); err != nil {
		t.Fatal(err)
	}
	if _, err := owner.Exec(ctx, `UPDATE resource_deletions SET deleted_at=clock_timestamp()-interval '2 hours',purge_after=clock_timestamp()-interval '30 minutes' WHERE tenant_id=$1`, tenantC); err != nil {
		t.Fatal(err)
	}
	purge := NewLifecycleStore(worker)
	var noticed []string
	purge.BeforeTenantPurge(func(ctx context.Context, tenant string) {
		if tenant == tenantB {
			var removed bool
			if err := worker.QueryRow(ctx, `SELECT purge_resource('tenant', $1, $1)`, tenantC).Scan(&removed); err != nil || !removed {
				t.Errorf("concurrent purge of C: %v, %v", removed, err)
			}
		}
		recorded := []string{}
		for plugin, activation := range state(tenant) {
			if activation.Recorded {
				recorded = append(recorded, plugin)
			}
		}
		noticed = append(noticed, tenant+" "+strings.Join(recorded, ","))
	})
	if count, err := purge.PurgeDue(ctx); err != nil || count != 1 {
		t.Fatalf("tenant purge = %d, %v", count, err)
	}
	if !slices.Equal(noticed, []string{tenantB + " reports"}) {
		t.Fatalf("purge notices = %v", noticed)
	}
	var remaining int
	if err := owner.QueryRow(ctx, `SELECT (SELECT count(*) FROM plugin_offer_tenants WHERE tenant_id=$1) + (SELECT count(*) FROM plugin_activations WHERE tenant_id=$1) + (SELECT count(*) FROM plugin_activation_events WHERE tenant_id=$1)`, tenantB).Scan(&remaining); err != nil || remaining != 0 {
		t.Fatalf("purged tenant keeps %d plugin rows: %v", remaining, err)
	}
	if got := state(tenantA)["reports"]; !got.Active() {
		t.Fatalf("purge crossed tenants: %+v", got)
	}
}

// The member purge erases the member from the activation audit and keeps the
// platform withdrawals.
func TestMemberPurgeErasesThePluginActivationActor(t *testing.T) {
	f := newPlatformStoreFixture(t)
	ctx := t.Context()
	provision := journalPool(t, f, "rag_provisioner")
	app := journalPool(t, f, "rag_app")
	owner := journalPool(t, f, "rag")
	worker := journalPool(t, f, "rag_webhook")
	tenant, err := f.store.CreateTenant(ctx, platformdomain.Actor{PrincipalID: f.actor.ID, PlatformRole: "admin:platform"}, platformdomain.CreateTenant{Slug: "erasure", Name: "Erasure", Domain: "erasure.test", OwnerEmail: f.actor.Email})
	if err != nil {
		t.Fatal(err)
	}
	const member, other = "95000000-0000-0000-0000-000000000001", "95000000-0000-0000-0000-000000000002"
	for _, id := range []string{member, other} {
		if _, err := NewUserStore(provision).EnsureUser(ctx, authdomain.ProvisioningActor(journalActor), authdomain.AccountProvisioning{TenantID: tenant.ID, UserID: id, Email: id[len(id)-1:] + "@example.test", TenantRole: "member", Status: authdomain.AccountActive}, nil); err != nil {
			t.Fatal(err)
		}
	}
	store := NewPluginActivationStore(app)
	platform := plugindomain.PlatformActor{PrincipalID: f.actor.ID}
	if _, err := store.ReplaceOffer(ctx, platform, plugindomain.Offer{Plugin: "reports", AllTenants: true}, 0); err != nil {
		t.Fatal(err)
	}
	steps := []func() error{
		func() error {
			_, err := store.Enable(ctx, plugindomain.TenantActor{TenantID: tenant.ID, UserID: member}, "reports")
			return err
		},
		func() error {
			_, err := store.Disable(ctx, plugindomain.TenantActor{TenantID: tenant.ID, UserID: other}, "reports")
			return err
		},
		func() error {
			_, err := store.Enable(ctx, plugindomain.TenantActor{TenantID: tenant.ID, UserID: member}, "reports")
			return err
		},
		func() error {
			_, err := store.ReplaceOffer(ctx, platform, plugindomain.Offer{Plugin: "reports"}, 1)
			return err
		},
	}
	for _, step := range steps {
		if err := step(); err != nil {
			t.Fatal(err)
		}
	}
	life := NewLifecycleStore(provision)
	deletion, err := life.ScheduleDeletion(ctx, journalActor, "member", tenant.ID, member, nil, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := life.ConfirmExport(ctx, journalActor, "member", tenant.ID, member, &domain.WriteCondition{UpdatedAtMicros: []int64{deletion.DeletedAt.UnixMicro()}}, strings.Repeat("e", 64)); err != nil {
		t.Fatal(err)
	}
	if _, err := owner.Exec(ctx, `UPDATE resource_deletions SET deleted_at=clock_timestamp()-interval '2 hours',purge_after=clock_timestamp()-interval '1 hour' WHERE resource_id=$1`, member); err != nil {
		t.Fatal(err)
	}
	if count, err := NewLifecycleStore(worker).PurgeDue(ctx); err != nil || count != 1 {
		t.Fatalf("member purge = %d, %v", count, err)
	}
	var actions []string
	if err := withTenantReadOnly(ctx, app, tenant.ID, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT action || ' ' || COALESCE(actor_id::text, 'erased') FROM plugin_activation_events ORDER BY occurred_at, id`)
		if err != nil {
			return err
		}
		actions, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	}); err != nil {
		t.Fatal(err)
	}
	slices.Sort(actions)
	want := []string{"disabled " + other, "enabled erased", "enabled erased", "withdrawn " + f.actor.ID}
	slices.Sort(want)
	if !slices.Equal(actions, want) {
		t.Fatalf("audit after the member purge = %v, want %v", actions, want)
	}
}

func TestOfferToAllTenantsWidensOnlyANarrowerOffer(t *testing.T) {
	f := newPlatformStoreFixture(t)
	ctx := t.Context()
	provision := journalPool(t, f, "rag_provisioner")
	app := journalPool(t, f, "rag_app")
	const tenantA, tenantB = "96000000-0000-0000-0000-00000000000a", "96000000-0000-0000-0000-00000000000b"
	for _, id := range []string{tenantA, tenantB} {
		if _, err := NewTenancyStore(provision).EnsureTenant(ctx, journalActor, domain.Tenant{ID: id, Slug: "managed-" + id[len(id)-1:], Name: "Managed", Status: domain.StatusActive}, nil); err != nil {
			t.Fatal(err)
		}
	}
	store := NewPluginActivationStore(app)
	platform := plugindomain.PlatformActor{PrincipalID: f.actor.ID}
	offer := func(plugin string) plugindomain.Offer {
		t.Helper()
		offers, err := store.Offers(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, offer := range offers {
			if offer.Plugin == plugin {
				return offer
			}
		}
		t.Fatalf("no offer of %s", plugin)
		return plugindomain.Offer{}
	}
	var updatedBy *string
	updater := func(plugin string) *string {
		t.Helper()
		if err := app.QueryRow(ctx, `SELECT updated_by::text FROM plugin_offers WHERE plugin_name = $1`, plugin).Scan(&updatedBy); err != nil {
			t.Fatal(err)
		}
		return updatedBy
	}

	// A first offer, without an actor, on every replica at once.
	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for range 4 {
		wg.Go(func() { errs <- store.OfferToAllTenants(ctx, "reports") })
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if got := offer("reports"); !got.AllTenants || got.Revision != 1 || updater("reports") != nil {
		t.Fatalf("first offer = %+v, updated by %v", got, updatedBy)
	}
	if _, err := store.Enable(ctx, plugindomain.TenantActor{TenantID: tenantB, UserID: f.actor.ID}, "reports"); err != nil {
		t.Fatalf("enable an implicit offer: %v", err)
	}

	// An offer to every tenant stays as the platform recorded it.
	if _, err := store.ReplaceOffer(ctx, platform, plugindomain.Offer{Plugin: "reports", AllTenants: true}, 1); err != nil {
		t.Fatal(err)
	}
	if err := store.OfferToAllTenants(ctx, "reports"); err != nil {
		t.Fatal(err)
	}
	if got := offer("reports"); got.Revision != 2 || updater("reports") == nil {
		t.Fatalf("an offer to every tenant changed: %+v, updated by %v", got, updatedBy)
	}

	// A narrower one is widened: its tenant list goes, its revision moves on.
	if _, err := store.ReplaceOffer(ctx, platform, plugindomain.Offer{Plugin: "audit", TenantIDs: []string{tenantA}}, 0); err != nil {
		t.Fatal(err)
	}
	if err := store.OfferToAllTenants(ctx, "audit"); err != nil {
		t.Fatal(err)
	}
	if got := offer("audit"); !got.AllTenants || len(got.TenantIDs) != 0 || got.Revision != 2 || updater("audit") != nil {
		t.Fatalf("widened offer = %+v, updated by %v", got, updatedBy)
	}
	activations, err := store.Activations(ctx, tenantB)
	if err != nil {
		t.Fatal(err)
	}
	for _, activation := range activations {
		if !activation.Offered {
			t.Fatalf("not offered to every tenant: %+v", activation)
		}
	}
}
