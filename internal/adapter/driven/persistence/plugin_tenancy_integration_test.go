//go:build integration

package persistence

import (
	"database/sql"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	authdomain "github.com/beewii/rag/internal/core/auth/domain"
	platformdomain "github.com/beewii/rag/internal/core/platform/domain"
	tenantdomain "github.com/beewii/rag/internal/core/tenancy/domain"
)

const pluginRequestID = "0123456789abcdef0123456789abcdef"

var pluginActor = platformdomain.PluginActor("billing", pluginRequestID)

// published lists the event types of the change feed for a tenant, in
// sequence order.
func published(t *testing.T, owner *sql.DB, tenantID string) []string {
	t.Helper()
	rows, err := owner.Query(`SELECT event_type FROM change_publication WHERE tenant_id = $1 ORDER BY sequence`, tenantID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var types []string
	for rows.Next() {
		var value string
		if err := rows.Scan(&value); err != nil {
			t.Fatal(err)
		}
		types = append(types, value)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return types
}

func tenantState(t *testing.T, owner *sql.DB, tenantID string) (deleted, disabled bool, limit int64, version time.Time) {
	t.Helper()
	if err := owner.QueryRow(`SELECT deleted_at IS NOT NULL, disabled_at IS NOT NULL, max_active_members, updated_at FROM tenants WHERE id = $1`, tenantID).
		Scan(&deleted, &disabled, &limit, &version); err != nil {
		t.Fatal(err)
	}
	return deleted, disabled, limit, version
}

// A plugin creates a tenant as itself: every bootstrap fact names its URI
// and shares the request ID, and no principal is linked.
func TestPlatformStorePluginCreatesATenantAsItself(t *testing.T) {
	fixture := newPlatformStoreFixture(t)
	created, err := fixture.store.CreateTenant(t.Context(), pluginActor, platformdomain.CreateTenant{
		Slug: "acme", Name: "Acme", Domain: "acme.localhost", OwnerEmail: fixture.actor.Email,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := readBootstrapRowCounts(t, fixture.owner); got != (bootstrapRowCounts{
		tenants: 1, domains: 1, users: 1, organizations: 1, memberships: 1, outbox: 1, platformEvents: 2, tenancyEvents: 3,
	}) {
		t.Fatalf("bootstrap row counts=%+v", got)
	}
	var linked bool
	if err := fixture.owner.QueryRow(`SELECT principal_id IS NOT NULL FROM users WHERE tenant_id = $1`, created.ID).Scan(&linked); err != nil || linked {
		t.Fatalf("owner linked to a principal=%t %v", linked, err)
	}
	var platformFacts, otherPlatformFacts int
	if err := fixture.owner.QueryRow(`SELECT count(*) FILTER (WHERE actor_uri = $1 AND actor_principal_id IS NULL AND request_id = $2), count(*) FILTER (WHERE actor_uri IS DISTINCT FROM $1)
		FROM platform_events`, pluginActor.URI, pluginRequestID).Scan(&platformFacts, &otherPlatformFacts); err != nil {
		t.Fatal(err)
	}
	if platformFacts != 2 || otherPlatformFacts != 0 {
		t.Fatalf("platform facts by the plugin=%d, others=%d", platformFacts, otherPlatformFacts)
	}
	var tenancyFacts int
	withTenantQueryRow(t, fixture.owner, created.ID, `SELECT count(*) FROM tenancy_events
		WHERE tenant_id = $1 AND actor_uri = $2 AND actor_user_id IS NULL AND request_id = $3`, []any{created.ID, pluginActor.URI, pluginRequestID}, &tenancyFacts)
	if tenancyFacts != 3 {
		t.Fatalf("tenancy facts by the plugin=%d", tenancyFacts)
	}

	// The human path still links the administrator's own account.
	human, err := fixture.store.CreateTenant(t.Context(), platformdomain.Actor{PrincipalID: fixture.actor.ID, PlatformRole: fixture.actor.PlatformRole}, platformdomain.CreateTenant{
		Slug: "own", Name: "Own", OwnerEmail: fixture.actor.Email,
	})
	if err != nil {
		t.Fatal(err)
	}
	var principalID string
	if err := fixture.owner.QueryRow(`SELECT principal_id FROM users WHERE tenant_id = $1`, human.ID).Scan(&principalID); err != nil || principalID != fixture.actor.ID {
		t.Fatalf("human owner principal=%q %v", principalID, err)
	}
	if _, err := fixture.store.CreateTenant(t.Context(), pluginActor, platformdomain.CreateTenant{Slug: "acme", Name: "Again", OwnerEmail: "x@example.com"}); !errors.Is(err, platformdomain.ErrConflict) {
		t.Fatalf("duplicate slug error=%v", err)
	}

	// The application role records plugin actors only, never another URI.
	tx, err := fixture.store.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	if _, err := tx.Exec(t.Context(), `SELECT set_config('app.tenant_id', $1, true)`, created.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), `SELECT record_plugin_tenancy_event($1, 'spiffe://control-plane.test/rag', $2, 'account.created', 'account', $1::text)`, created.ID, pluginRequestID); err == nil {
		t.Fatal("the application role recorded a provisioner actor")
	}
	if _, err := fixture.store.pool.Exec(t.Context(), `INSERT INTO platform_events (actor_uri, action, subject_type, subject_id, request_id) VALUES ('spiffe://control-plane.test/rag', 'tenant.created', 'tenant', $1, $2)`, created.ID, pluginRequestID); err == nil {
		t.Fatal("the application role recorded a provisioner actor in the platform audit")
	}
}

func withTenantQueryRow(t *testing.T, db *sql.DB, tenantID, query string, args []any, dest ...any) {
	t.Helper()
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(`SELECT set_config('app.tenant_id', $1, true)`, tenantID); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(query, args...).Scan(dest...); err != nil {
		t.Fatal(err)
	}
}

// A plugin suspends a tenant, sets its limit off the change feed, schedules
// its deletion and takes it back before the purge: the tenant stays
// suspended and can then be reactivated.
func TestPlatformStorePluginTenantLifecycle(t *testing.T) {
	for _, variable := range []string{"RAG_TEST_DATABASE_URL", "RAG_TEST_RESTRICTED_DATABASE_URL"} {
		t.Run(variable, func(t *testing.T) {
			databaseURL := os.Getenv(variable)
			if databaseURL == "" {
				t.Skipf("%s is not set", variable)
			}
			fixture := newPlatformStoreFixtureAt(t, databaseURL)
			ctx := t.Context()
			store, owner := fixture.store, fixture.owner
			created, err := store.CreateTenant(ctx, pluginActor, platformdomain.CreateTenant{Slug: "acme", Name: "Acme", OwnerEmail: "owner@acme.example"})
			if err != nil {
				t.Fatal(err)
			}
			tenant := created.ID

			if err := store.SetTenantStatus(ctx, pluginActor, tenant, platformdomain.StatusSuspended); err != nil {
				t.Fatal(err)
			}
			_, _, _, version := tenantState(t, owner, tenant)
			for range 2 {
				if err := store.SetTenantLimits(ctx, pluginActor, tenant, 4294967295); err != nil {
					t.Fatal(err)
				}
			}
			if err := store.SetTenantStatus(ctx, pluginActor, tenant, platformdomain.StatusActive); err != nil {
				t.Fatal(err)
			}
			if err := store.SetTenantStatus(ctx, pluginActor, tenant, platformdomain.StatusSuspended); err != nil {
				t.Fatal(err)
			}
			var limitFacts int
			var sequenced bool
			if err := owner.QueryRow(`SELECT count(*), bool_or(sequence IS NOT NULL) FROM platform_events WHERE action = 'tenant.limits_changed' AND actor_uri = $1`, pluginActor.URI).Scan(&limitFacts, &sequenced); err != nil || limitFacts != 1 || sequenced {
				t.Fatalf("limit facts=%d sequenced=%t %v", limitFacts, sequenced, err)
			}
			if _, _, limit, _ := tenantState(t, owner, tenant); limit != 4294967295 {
				t.Fatalf("limit=%d", limit)
			}
			if _, err := owner.Exec(`UPDATE tenants SET max_active_members = 4294967296 WHERE id = $1`, tenant); err == nil {
				t.Fatal("a limit above uint32 was stored")
			}
			// The limit is no part of the representation: the status changes
			// after it are published, with no gap in the sequence.
			var gaps int
			if err := owner.QueryRow(`SELECT count(*) FROM (SELECT sequence - lag(sequence) OVER (ORDER BY sequence) AS step FROM change_publication) s WHERE step <> 1`).Scan(&gaps); err != nil || gaps != 0 {
				t.Fatalf("feed gaps=%d %v", gaps, err)
			}
			events := published(t, owner, tenant)
			if strings.Contains(strings.Join(events, ","), "limits") {
				t.Fatalf("limit published: %v", events)
			}
			if tail := events[len(events)-3:]; strings.Join(tail, ",") != "tenant.status_changed.v1,tenant.status_changed.v1,tenant.status_changed.v1" {
				t.Fatalf("feed tail=%v", tail)
			}
			if _, _, _, after := tenantState(t, owner, tenant); !after.After(version) {
				t.Fatal("status changes kept the version")
			}

			// Deletion: idempotent, frozen, attributed to the plugin.
			for range 2 {
				if err := store.ScheduleTenantDeletion(ctx, pluginActor, tenant, time.Hour); err != nil {
					t.Fatal(err)
				}
			}
			if deleted, disabled, _, _ := tenantState(t, owner, tenant); !deleted || !disabled {
				t.Fatalf("deleted=%t disabled=%t", deleted, disabled)
			}
			var deletionActor string
			if err := owner.QueryRow(`SELECT actor_uri FROM resource_deletions WHERE resource_type = 'tenant' AND tenant_id = $1`, tenant).Scan(&deletionActor); err != nil || deletionActor != pluginActor.URI {
				t.Fatalf("deletion actor=%q %v", deletionActor, err)
			}
			if err := store.SetTenantLimits(ctx, pluginActor, tenant, 1); !errors.Is(err, platformdomain.ErrConflict) {
				t.Fatalf("limits of a deleted tenant error=%v", err)
			}
			if err := store.SetTenantStatus(ctx, pluginActor, tenant, platformdomain.StatusActive); !errors.Is(err, platformdomain.ErrConflict) {
				t.Fatalf("reactivation of a deleted tenant error=%v", err)
			}
			if _, err := owner.Exec(`SELECT confirm_resource_export('tenant', $1, $1, $2, 'urn:test:operator', $3)`, tenant, strings.Repeat("a", 64), pluginRequestID); err != nil {
				t.Fatal(err)
			}

			// Cancel before the purge: suspended, nothing pending, then
			// reactivated by the plugin.
			before := published(t, owner, tenant)
			for range 2 {
				if err := store.CancelTenantDeletion(ctx, pluginActor, tenant); err != nil {
					t.Fatal(err)
				}
			}
			if deleted, disabled, _, _ := tenantState(t, owner, tenant); deleted || !disabled {
				t.Fatalf("after cancel deleted=%t disabled=%t", deleted, disabled)
			}
			var pending int
			if err := owner.QueryRow(`SELECT count(*) FROM resource_deletions WHERE tenant_id = $1`, tenant).Scan(&pending); err != nil || pending != 0 {
				t.Fatalf("pending deletions=%d %v", pending, err)
			}
			if after := published(t, owner, tenant); len(after) != len(before)+1 || after[len(after)-1] != "tenant.status_changed.v1" {
				t.Fatalf("feed after cancel=%v", after[len(before):])
			}
			if err := store.SetTenantStatus(ctx, pluginActor, tenant, platformdomain.StatusActive); err != nil {
				t.Fatalf("reactivate a cancelled deletion: %v", err)
			}

			// The application role names a plugin or nobody.
			for _, statement := range []string{
				`SELECT schedule_tenant_deletion($1, 'spiffe://control-plane.test/rag', '` + pluginRequestID + `', 3600)`,
				`SELECT cancel_tenant_deletion($1, 'spiffe://control-plane.test/rag', '` + pluginRequestID + `')`,
			} {
				if _, err := store.pool.Exec(ctx, statement, tenant); err == nil {
					t.Fatalf("%s accepted a provisioner actor", statement)
				}
			}
			if deleted, _, _, _ := tenantState(t, owner, tenant); deleted {
				t.Fatal("a provisioner actor scheduled the deletion")
			}

			// Once the purge is due, the worker may be erasing plugin data:
			// cancelling is refused and changes nothing. A purge that wins
			// then leaves nothing to cancel.
			if err := store.ScheduleTenantDeletion(ctx, pluginActor, tenant, time.Hour); err != nil {
				t.Fatal(err)
			}
			for _, statement := range []string{
				`SELECT confirm_resource_export('tenant', $1, $1, '` + strings.Repeat("b", 64) + `', 'urn:test:operator', '` + pluginRequestID + `')`,
				`UPDATE resource_deletions SET purge_after = deleted_at WHERE tenant_id = $1`,
			} {
				if _, err := owner.Exec(statement, tenant); err != nil {
					t.Fatalf("%s: %v", statement, err)
				}
			}
			due := published(t, owner, tenant)
			if err := store.CancelTenantDeletion(ctx, pluginActor, tenant); !errors.Is(err, platformdomain.ErrPurgeDue) {
				t.Fatalf("cancel of a due purge error=%v", err)
			}
			if deleted, _, _, _ := tenantState(t, owner, tenant); !deleted || len(published(t, owner, tenant)) != len(due) {
				t.Fatal("a refused cancel changed the tenant")
			}
			if _, err := owner.Exec(`SELECT purge_resource('tenant', $1, $1)`, tenant); err != nil {
				t.Fatal(err)
			}
			for name, err := range map[string]error{
				"cancel":   store.CancelTenantDeletion(ctx, pluginActor, tenant),
				"schedule": store.ScheduleTenantDeletion(ctx, pluginActor, tenant, time.Hour),
				"limits":   store.SetTenantLimits(ctx, pluginActor, tenant, 1),
			} {
				if !errors.Is(err, platformdomain.ErrNotFound) {
					t.Errorf("%s of a purged tenant error=%v", name, err)
				}
			}
		})
	}
}

// The deletion functions serve the application role for whole tenants only,
// and no plugin role.
func TestTenantDeletionFunctionsAreGrantedNarrowly(t *testing.T) {
	fixture := newPlatformStoreFixture(t)
	for _, test := range []struct {
		role, function string
		want           bool
	}{
		{"rag_app", "schedule_tenant_deletion(uuid,text,text,bigint)", true},
		{"rag_app", "cancel_tenant_deletion(uuid,text,text)", true},
		{"rag_app", "cancel_resource_deletion(text,uuid,uuid,text,text)", false},
		{"rag_app", "record_plugin_tenancy_event(uuid,text,text,text,text,text)", true},
		{"rag_provisioner", "record_plugin_tenancy_event(uuid,text,text,text,text,text)", false},
		{"rag_plugin_platform", "record_plugin_tenancy_event(uuid,text,text,text,text,text)", false},
		{"rag_app", "schedule_resource_deletion(text,uuid,uuid,text,text,bigint)", false},
		{"rag_provisioner", "cancel_tenant_deletion(uuid,text,text)", false},
		{"rag_plugin", "schedule_tenant_deletion(uuid,text,text,bigint)", false},
		{"rag_plugin", "cancel_tenant_deletion(uuid,text,text)", false},
		{"rag_plugin_platform", "cancel_resource_deletion(text,uuid,uuid,text,text)", false},
		{"public", "cancel_resource_deletion(text,uuid,uuid,text,text)", false},
	} {
		var granted bool
		if err := fixture.owner.QueryRow(`SELECT has_function_privilege($1, $2::regprocedure, 'EXECUTE')`, test.role, "public."+test.function).Scan(&granted); err != nil {
			t.Fatal(err)
		}
		if granted != test.want {
			t.Errorf("%s EXECUTE %s=%t, want %t", test.role, test.function, granted, test.want)
		}
	}
}

type memberLimitFixture struct {
	platformStoreFixture
	tenancy *TenancyStore
	users   *UserStore
	tenant  string
	ownerID string
}

func newMemberLimitFixture(t *testing.T) memberLimitFixture {
	t.Helper()
	fixture := newPlatformStoreFixture(t)
	created, err := fixture.store.CreateTenant(t.Context(), pluginActor, platformdomain.CreateTenant{Slug: "limited", Name: "Limited", OwnerEmail: "owner@limited.example"})
	if err != nil {
		t.Fatal(err)
	}
	var ownerID string
	if err := fixture.owner.QueryRow(`SELECT id FROM users WHERE tenant_id = $1`, created.ID).Scan(&ownerID); err != nil {
		t.Fatal(err)
	}
	provisioner, err := Open(t.Context(), roleDatabaseURL(t, fixture.databaseURL, "rag_provisioner", "rag_provisioner"), 2)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(provisioner.Close)
	return memberLimitFixture{platformStoreFixture: fixture, tenancy: NewTenancyStore(fixture.store.pool), users: NewUserStore(provisioner), tenant: created.ID, ownerID: ownerID}
}

func (f memberLimitFixture) ownerActor() tenantdomain.Actor {
	return tenantdomain.Actor{TenantID: f.tenant, UserID: f.ownerID, TenantRole: tenantdomain.TenantRoleOwner}
}

func (f memberLimitFixture) createAccount(t *testing.T, email string) (tenantdomain.Account, error) {
	t.Helper()
	return f.tenancy.CreateAccount(t.Context(), f.ownerActor(), tenantdomain.AccountCreation{TenantID: f.tenant, Email: email, TenantRole: tenantdomain.TenantRoleMember})
}

func (f memberLimitFixture) provision(t *testing.T, id string, status authdomain.AccountStatus) error {
	t.Helper()
	_, err := f.users.EnsureUser(t.Context(), authdomain.ProvisioningActor{URI: "spiffe://control-plane.test/rag", RequestID: pluginRequestID},
		authdomain.AccountProvisioning{TenantID: f.tenant, UserID: id, Email: id + "@limited.example", TenantRole: "member", Status: status}, nil)
	return err
}

func (f memberLimitFixture) counts(t *testing.T) (users, outbox, events int) {
	t.Helper()
	withTenantQueryRow(t, f.owner, f.tenant, `SELECT (SELECT count(*) FROM users WHERE tenant_id = $1), (SELECT count(*) FROM access_email_outbox WHERE tenant_id = $1), (SELECT count(*) FROM tenancy_events WHERE tenant_id = $1)`,
		[]any{f.tenant}, &users, &outbox, &events)
	return users, outbox, events
}

// An active member under an unknown tenant is still a missing parent.
func TestMemberLimitLeavesAnUnknownTenantToItsForeignKey(t *testing.T) {
	fixture := newMemberLimitFixture(t)
	fixture.tenant = "95000000-0000-4000-8000-0000000000ee"
	if err := fixture.provision(t, "95000000-0000-4000-8000-0000000000e1", authdomain.AccountActive); !errors.Is(err, authdomain.ErrNotFound) {
		t.Fatalf("active member of an unknown tenant error=%v", err)
	}
}

// The console and the provisioning API refuse to activate an account beyond
// the limit, below, at and above it, without any plugin running, and a
// refused write leaves nothing behind.
func TestMemberLimitRefusesActivationsBeyondIt(t *testing.T) {
	fixture := newMemberLimitFixture(t)
	ctx := t.Context()
	const second, third = "95000000-0000-4000-8000-000000000002", "95000000-0000-4000-8000-000000000003"
	if err := fixture.store.SetTenantLimits(ctx, pluginActor, fixture.tenant, 3); err != nil {
		t.Fatal(err)
	}
	// Below the limit: the owner and one more.
	member, err := fixture.createAccount(t, "member@limited.example")
	if err != nil {
		t.Fatalf("create below the limit: %v", err)
	}
	if err := fixture.provision(t, second, authdomain.AccountActive); err != nil {
		t.Fatalf("provision at the limit: %v", err)
	}
	// At the limit: no new active account, through either path.
	users, outbox, events := fixture.counts(t)
	if _, err := fixture.createAccount(t, "late@limited.example"); !errors.Is(err, tenantdomain.ErrMemberLimit) {
		t.Fatalf("console create at the limit error=%v", err)
	}
	if err := fixture.provision(t, third, authdomain.AccountActive); !errors.Is(err, tenantdomain.ErrMemberLimit) {
		t.Fatalf("provisioning create at the limit error=%v", err)
	}
	if u, o, e := fixture.counts(t); u != users || o != outbox || e != events {
		t.Fatalf("a refused write left rows: users %d->%d outbox %d->%d events %d->%d", users, u, outbox, o, events, e)
	}
	// A suspended account, an unchanged active one and a suspension pass.
	if err := fixture.provision(t, third, authdomain.AccountSuspended); err != nil {
		t.Fatalf("provision a suspended account at the limit: %v", err)
	}
	if err := fixture.provision(t, second, authdomain.AccountActive); err != nil {
		t.Fatalf("repeat an active account at the limit: %v", err)
	}
	if _, err := fixture.tenancy.SetAccountStatus(ctx, fixture.ownerActor(), member.UserID, tenantdomain.StatusSuspended); err != nil {
		t.Fatal(err)
	}
	// A freed place goes to the first reactivation only.
	if err := fixture.provision(t, third, authdomain.AccountActive); err != nil {
		t.Fatalf("reactivate into a freed place: %v", err)
	}
	if _, err := fixture.tenancy.SetAccountStatus(ctx, fixture.ownerActor(), member.UserID, tenantdomain.StatusActive); !errors.Is(err, tenantdomain.ErrMemberLimit) {
		t.Fatalf("console reactivation at the limit error=%v", err)
	}
	// Above the limit after lowering it: nobody is suspended, active
	// accounts still change, no account becomes active.
	if err := fixture.store.SetTenantLimits(ctx, pluginActor, fixture.tenant, 1); err != nil {
		t.Fatal(err)
	}
	var active int
	withTenantQueryRow(t, fixture.owner, fixture.tenant, `SELECT count(*) FROM users WHERE tenant_id = $1 AND disabled_at IS NULL`, []any{fixture.tenant}, &active)
	if active != 3 {
		t.Fatalf("active after lowering the limit=%d", active)
	}
	if _, err := fixture.tenancy.SetAccountTenantRole(ctx, fixture.ownerActor(), second, tenantdomain.TenantRoleOwner); err != nil {
		t.Fatalf("change an active account above the limit: %v", err)
	}
	if err := fixture.provision(t, third, authdomain.AccountSuspended); err != nil {
		t.Fatalf("suspend above the limit: %v", err)
	}
	if err := fixture.provision(t, third, authdomain.AccountActive); !errors.Is(err, tenantdomain.ErrMemberLimit) {
		t.Fatalf("reactivation above the limit error=%v", err)
	}
	// 0 removes the limit.
	if err := fixture.store.SetTenantLimits(ctx, pluginActor, fixture.tenant, 0); err != nil {
		t.Fatal(err)
	}
	if err := fixture.provision(t, third, authdomain.AccountActive); err != nil {
		t.Fatalf("reactivation without a limit: %v", err)
	}
	if _, err := fixture.tenancy.SetAccountStatus(ctx, fixture.ownerActor(), member.UserID, tenantdomain.StatusActive); err != nil {
		t.Fatalf("console reactivation without a limit: %v", err)
	}
	// Last-owner protection still applies at any limit.
	if err := fixture.store.SetTenantLimits(ctx, pluginActor, fixture.tenant, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.tenancy.SetAccountTenantRole(ctx, fixture.ownerActor(), second, tenantdomain.TenantRoleMember); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.tenancy.SetAccountStatus(ctx, fixture.ownerActor(), fixture.ownerID, tenantdomain.StatusSuspended); !errors.Is(err, tenantdomain.ErrLastOwner) {
		t.Fatalf("suspend the last owner error=%v", err)
	}
}

// Two writers racing for the last place: exactly one wins, and another
// tenant keeps its own count.
func TestMemberLimitSerializesTheLastPlace(t *testing.T) {
	fixture := newMemberLimitFixture(t)
	ctx := t.Context()
	other, err := fixture.store.CreateTenant(ctx, pluginActor, platformdomain.CreateTenant{Slug: "other", Name: "Other", OwnerEmail: "owner@other.example"})
	if err != nil {
		t.Fatal(err)
	}
	for _, tenant := range []string{fixture.tenant, other.ID} {
		if err := fixture.store.SetTenantLimits(ctx, pluginActor, tenant, 2); err != nil {
			t.Fatal(err)
		}
	}
	for attempt := range 5 {
		const racer = "95000000-0000-4000-8000-0000000000f1"
		email := "racer@limited.example"
		var wg sync.WaitGroup
		errs := make([]error, 2)
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, errs[0] = fixture.tenancy.CreateAccount(ctx, fixture.ownerActor(), tenantdomain.AccountCreation{TenantID: fixture.tenant, Email: email, TenantRole: tenantdomain.TenantRoleMember})
		}()
		go func() {
			defer wg.Done()
			_, errs[1] = fixture.users.EnsureUser(ctx, authdomain.ProvisioningActor{URI: "spiffe://control-plane.test/rag", RequestID: pluginRequestID},
				authdomain.AccountProvisioning{TenantID: fixture.tenant, UserID: racer, Email: "provisioned@limited.example", TenantRole: "member", Status: authdomain.AccountActive}, nil)
		}()
		wg.Wait()
		won := 0
		for _, err := range errs {
			switch {
			case err == nil:
				won++
			case !errors.Is(err, tenantdomain.ErrMemberLimit):
				t.Fatalf("attempt %d: %v", attempt, err)
			}
		}
		if won != 1 {
			t.Fatalf("attempt %d: %d writers took the last place: %v", attempt, won, errs)
		}
		tx, err := fixture.owner.Begin()
		if err != nil {
			t.Fatal(err)
		}
		for _, statement := range []string{
			`SELECT set_config('app.tenant_id', $1::text, true), $2::text`,
			`DELETE FROM access_email_outbox WHERE tenant_id = $1 AND user_id IN (SELECT id FROM users WHERE tenant_id = $1 AND id <> $2)`,
			`DELETE FROM tenancy_events WHERE tenant_id = $1 AND subject_type = 'account' AND subject_id <> $2::text`,
			`DELETE FROM users WHERE tenant_id = $1 AND id <> $2`,
		} {
			if _, err := tx.Exec(statement, fixture.tenant, fixture.ownerID); err != nil {
				t.Fatalf("%s: %v", statement, err)
			}
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	var otherOwner string
	if err := fixture.owner.QueryRow(`SELECT id FROM users WHERE tenant_id = $1`, other.ID).Scan(&otherOwner); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.tenancy.CreateAccount(ctx, tenantdomain.Actor{TenantID: other.ID, UserID: otherOwner, TenantRole: tenantdomain.TenantRoleOwner},
		tenantdomain.AccountCreation{TenantID: other.ID, Email: "member@other.example", TenantRole: tenantdomain.TenantRoleMember}); err != nil {
		t.Fatalf("another tenant below its limit: %v", err)
	}
}

// Rolling back 000043 refuses to drop a configured limit, and 000042 to drop
// the actor of a plugin's facts; once cleared, both roll back and up again.
func TestPluginTenancyMigrationsRollBack(t *testing.T) {
	fixture := newPlatformStoreFixture(t)
	ctx := t.Context()
	engine, owner, err := newMigrationEngine(ctx, fixture.databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = engine.Close() })
	for {
		version, _, err := engine.Version()
		if err != nil {
			t.Fatal(err)
		}
		if version <= 43 {
			break
		}
		if err := engine.Steps(-1); err != nil {
			t.Fatalf("roll back to 43: %v", err)
		}
	}
	created, err := fixture.store.CreateTenant(ctx, pluginActor, platformdomain.CreateTenant{Slug: "rollback", Name: "Rollback", OwnerEmail: "owner@rollback.example"})
	if err != nil {
		t.Fatal(err)
	}
	if err := fixture.store.SetTenantLimits(ctx, pluginActor, created.ID, 5); err != nil {
		t.Fatal(err)
	}
	if err := engine.Steps(-1); err == nil || !strings.Contains(err.Error(), "tenant member limits exist; migration 000043 cannot be rolled back") {
		t.Fatalf("rollback over a limit = %v", err)
	}
	if _, err := owner.Exec(`UPDATE schema_migrations SET version=43, dirty=false WHERE dirty AND version=42`); err != nil {
		t.Fatal(err)
	}
	if _, err := owner.Exec(`UPDATE tenants SET max_active_members = 0`); err != nil {
		t.Fatal(err)
	}
	if err := engine.Steps(-1); err != nil {
		t.Fatalf("roll back 000043: %v", err)
	}
	var column bool
	if err := owner.QueryRow(`SELECT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_name = 'tenants' AND column_name = 'max_active_members')`).Scan(&column); err != nil || column {
		t.Fatalf("limit column after rollback=%t %v", column, err)
	}
	if err := engine.Steps(-1); err == nil || !strings.Contains(err.Error(), "platform events of plugins exist; migration 000042 cannot be rolled back") {
		t.Fatalf("rollback over plugin facts = %v", err)
	}
	if _, err := owner.Exec(`UPDATE schema_migrations SET version=42, dirty=false WHERE dirty AND version=41`); err != nil {
		t.Fatal(err)
	}
	if _, err := owner.Exec(`DELETE FROM platform_events WHERE actor_uri IS NOT NULL`); err != nil {
		t.Fatal(err)
	}
	if err := engine.Steps(-1); err != nil {
		t.Fatalf("roll back 000042: %v", err)
	}
	var function bool
	if err := owner.QueryRow(`SELECT to_regproc('public.cancel_resource_deletion') IS NOT NULL OR to_regproc('public.schedule_tenant_deletion') IS NOT NULL`).Scan(&function); err != nil || function {
		t.Fatalf("functions after rollback=%t %v", function, err)
	}
	if err := engine.Steps(2); err != nil {
		t.Fatalf("migrate to 43 again: %v", err)
	}
	if err := fixture.store.SetTenantLimits(ctx, pluginActor, created.ID, 2); err != nil {
		t.Fatalf("limits after migrating again: %v", err)
	}
}
