//go:build integration

package persistence

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	authdomain "github.com/kvitrvn/go-saas/internal/core/auth/domain"
	platformdomain "github.com/kvitrvn/go-saas/internal/core/platform/domain"
	"github.com/kvitrvn/go-saas/internal/core/tenancy/domain"
)

var journalActor = domain.ProvisioningActor{URI: "spiffe://control.example/provisioner", RequestID: "0123456789abcdef0123456789abcdef"}

func journalPool(t *testing.T, fixture platformStoreFixture, role string) *pgxpool.Pool {
	t.Helper()
	pool, err := Open(t.Context(), roleDatabaseURL(t, fixture.databaseURL, role, role), 4)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func TestProvisioningJournalAtomicityAndIdempotence(t *testing.T) {
	f := newPlatformStoreFixture(t)
	pool := journalPool(t, f, "go_saas_provisioner")
	tenants, users := NewTenancyStore(pool), NewUserStore(pool)
	ctx := t.Context()
	const tenantID = "90000000-0000-0000-0000-000000000001"
	const orgID = "90000000-0000-0000-0000-000000000002"
	const userID = "90000000-0000-0000-0000-000000000003"
	tenant := domain.Tenant{ID: tenantID, Slug: "journal", Name: "Private tenant name", Status: domain.StatusActive}
	host := domain.TenantDomain{TenantID: tenantID, Hostname: "journal.example.test", Status: domain.StatusActive}
	org := domain.Organization{TenantID: tenantID, ID: orgID, Slug: "workspace", Name: "Private organization name", Status: domain.StatusActive}
	member := authdomain.AccountProvisioning{TenantID: tenantID, UserID: userID, Email: "private@example.test", DisplayName: "Private name", TenantRole: "member", Status: authdomain.AccountActive}
	membership := domain.OrganizationMembership{TenantID: tenantID, OrganizationID: orgID, UserID: userID, Role: domain.OrganizationRoleMember, Status: domain.StatusActive}
	cases := []struct {
		resource, key string
		write         func() (time.Time, error)
		change        func()
	}{
		{"tenant", `{"tenant_id":"` + tenantID + `"}`, func() (time.Time, error) {
			v, e := tenants.EnsureTenant(ctx, journalActor, tenant, nil)
			return v.UpdatedAt, e
		}, func() { tenant.Name = "Changed tenant" }},
		{"tenant_domain", `{"tenant_id":"` + tenantID + `","hostname":"journal.example.test"}`, func() (time.Time, error) {
			v, e := tenants.EnsureTenantDomain(ctx, journalActor, host, nil)
			return v.UpdatedAt, e
		}, func() { host.Status = domain.StatusSuspended }},
		{"organization", `{"tenant_id":"` + tenantID + `","organization_id":"` + orgID + `"}`, func() (time.Time, error) {
			v, e := tenants.EnsureOrganization(ctx, journalActor, org, nil)
			return v.UpdatedAt, e
		}, func() { org.Name = "Changed organization"; org.Status = domain.StatusSuspended }},
		{"member", `{"tenant_id":"` + tenantID + `","member_id":"` + userID + `"}`, func() (time.Time, error) {
			v, e := users.EnsureUser(ctx, authdomain.ProvisioningActor(journalActor), member, nil)
			return v.UpdatedAt, e
		}, func() { member.DisplayName = "Changed member"; member.Status = authdomain.AccountSuspended }},
		{"organization_membership", `{"tenant_id":"` + tenantID + `","organization_id":"` + orgID + `","member_id":"` + userID + `"}`, func() (time.Time, error) {
			v, e := tenants.EnsureOrganizationMembership(ctx, journalActor, membership, nil)
			return v.UpdatedAt, e
		}, func() { membership.Role = domain.OrganizationRoleAdmin; membership.Status = domain.StatusSuspended }},
	}
	for _, tc := range cases {
		t.Run(tc.resource, func(t *testing.T) {
			for i, action := range []string{"created", "created", "updated", "updated"} {
				if i == 2 {
					tc.change()
				}
				var version time.Time
				if i == 0 {
					type result struct {
						version time.Time
						err     error
					}
					results := make(chan result, 4)
					start := make(chan struct{})
					for range 4 {
						go func() { <-start; v, e := tc.write(); results <- result{v, e} }()
					}
					close(start)
					var firstErr error
					for range 4 {
						got := <-results
						if got.err != nil && firstErr == nil {
							firstErr = got.err
						}
						version = got.version
					}
					if firstErr != nil {
						t.Fatal(firstErr)
					}
				} else {
					var err error
					version, err = tc.write()
					if err != nil {
						t.Fatal(err)
					}
				}
				want := 1
				if i >= 2 {
					want = 2
				}
				var count int
				if err := pool.QueryRow(ctx, `SELECT count(*) FROM change_publication WHERE resource_type=$1`, tc.resource).Scan(&count); err != nil || count != want {
					t.Fatalf("events=%d want=%d err=%v", count, want, err)
				}
				var matches bool
				if err := pool.QueryRow(ctx, `SELECT event_type=$2 AND resource_key=$3::jsonb AND etag=$4 AND request_id=$5 FROM change_publication WHERE resource_type=$1 ORDER BY sequence DESC LIMIT 1`, tc.resource, tc.resource+"."+action+".v1", tc.key, fmt.Sprintf(`W/"u-%d"`, version.UnixMicro()), journalActor.RequestID).Scan(&matches); err != nil || !matches {
					t.Fatalf("publication mismatch: %v", err)
				}
			}
		})
	}
	var count int
	if err := f.owner.QueryRow(`SELECT count(*) FROM tenancy_events e JOIN change_publication p USING(id, sequence, request_id) WHERE actor_uri=$1 AND actor_user_id IS NULL`, journalActor.URI).Scan(&count); err != nil || count != 10 {
		t.Fatalf("audit/publication count=%d error=%v", count, err)
	}
	// Fail publication after the resource and audit INSERTs: all three must roll back.
	if _, err := f.owner.Exec(`CREATE FUNCTION reject_publication() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'injected publication failure'; END $$; CREATE TRIGGER reject_publication BEFORE INSERT ON change_publication FOR EACH ROW EXECUTE FUNCTION reject_publication()`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = f.owner.Exec(`DROP TRIGGER IF EXISTS reject_publication ON change_publication; DROP FUNCTION IF EXISTS reject_publication()`)
	})
	for _, tc := range cases {
		t.Run(tc.resource+"/rollback", func(t *testing.T) {
			// Return all resources to their original state; this is an effective write.
			tenant.Name = "Private tenant name"
			host.Status = domain.StatusActive
			org.Name = "Private organization name"
			org.Status = domain.StatusActive
			member.DisplayName = "Private name"
			member.Status = authdomain.AccountActive
			membership.Role = domain.OrganizationRoleMember
			membership.Status = domain.StatusActive
			var before, after string
			snapshot := `SELECT jsonb_build_array((SELECT jsonb_agg(t) FROM tenants t),(SELECT jsonb_agg(d) FROM tenant_domains d),(SELECT jsonb_agg(o) FROM organizations o),(SELECT jsonb_agg(u) FROM users u),(SELECT jsonb_agg(m) FROM organization_memberships m),(SELECT jsonb_agg(e ORDER BY sequence) FROM tenancy_events e),(SELECT jsonb_agg(p ORDER BY sequence) FROM change_publication p))::text`
			if err := f.owner.QueryRow(snapshot).Scan(&before); err != nil {
				t.Fatal(err)
			}
			if _, err := tc.write(); err == nil {
				t.Fatal("publication failure did not abort mutation")
			}
			if err := f.owner.QueryRow(snapshot).Scan(&after); err != nil || before != after {
				t.Fatalf("rollback changed stored state: %v", err)
			}
		})
	}
}

func TestChangeHorizonWaitsForLowerSequences(t *testing.T) {
	f := newPlatformStoreFixture(t)
	pool := journalPool(t, f, "go_saas_provisioner")
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	store := NewTenancyStore(pool)
	const tenantID = "90000000-0000-0000-0000-000000000001"
	if _, err := store.EnsureTenant(ctx, journalActor, domain.Tenant{ID: tenantID, Slug: "horizon", Name: "Horizon", Status: domain.StatusActive}, nil); err != nil {
		t.Fatal(err)
	}
	horizon := func() int64 {
		t.Helper()
		var value int64
		if err := pool.QueryRow(ctx, `SELECT refresh_change_horizon()`).Scan(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	previous := horizon()
	for _, rollback := range []bool{false, true} {
		t.Run(fmt.Sprintf("rollback=%v", rollback), func(t *testing.T) {
			first, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer first.Rollback(ctx)
			insert := func(tx pgx.Tx) int64 {
				t.Helper()
				if _, err := tx.Exec(ctx, `SELECT set_config('app.tenant_id',$1,true)`, tenantID); err != nil {
					t.Fatal(err)
				}
				var n int64
				if err := tx.QueryRow(ctx, `INSERT INTO tenancy_events (tenant_id,actor_uri,request_id,action,subject_type,subject_id) VALUES ($1,$2,$3,'tenant.updated','tenant',$1::uuid::text) RETURNING sequence`, tenantID, journalActor.URI, journalActor.RequestID).Scan(&n); err != nil {
					t.Fatal(err)
				}
				return n
			}
			low := insert(first)
			second, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer second.Rollback(ctx)
			high := insert(second)
			if high <= low {
				t.Fatal("sequence not increasing")
			}
			if err := second.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			// Higher is committed, but neither it nor an unsettled gap may move the cursor.
			if got := horizon(); got != previous {
				t.Fatalf("horizon advanced with lower transaction open: %d", got)
			}
			page, err := NewChangeStore(pool).ReadChanges(ctx, previous, 10)
			if err != nil || len(page.Items) != 0 || page.NextSequence != previous || page.HasMore {
				t.Fatalf("feed exposed unsettled sequence: %+v %v", page, err)
			}
			if rollback {
				err = first.Rollback(ctx)
			} else {
				err = first.Commit(ctx)
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := horizon(); got != high {
				t.Fatalf("settled horizon=%d want=%d", got, high)
			}
			var visible int
			if err := pool.QueryRow(ctx, `SELECT count(*) FROM change_publication WHERE sequence>$1 AND sequence<=$2`, previous, high).Scan(&visible); err != nil {
				t.Fatal(err)
			}
			want := 2
			if rollback {
				want = 1
			}
			if visible != want {
				t.Fatalf("visible=%d want=%d", visible, want)
			}
			previous = high
		})
	}
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT refresh_change_horizon()`); err == nil {
		t.Fatal("stale snapshot isolation accepted")
	}
}

func TestJournalLocalFactsPermissionsRetentionAndRollback(t *testing.T) {
	f := newPlatformStoreFixture(t)
	provision := journalPool(t, f, "go_saas_provisioner")
	app := journalPool(t, f, "go_saas_app")
	ctx := t.Context()
	created, err := f.store.CreateTenant(ctx, platformdomain.Actor{PrincipalID: f.actor.ID, PlatformRole: "admin:platform", RequestID: journalActor.RequestID}, platformdomain.CreateTenant{Slug: "local", Name: "Local", Domain: "local.example.test", OwnerEmail: "local@example.test"})
	if err != nil {
		t.Fatal(err)
	}
	var userID, orgID string
	if err := f.owner.QueryRow(`SELECT id FROM users WHERE tenant_id=$1`, created.ID).Scan(&userID); err != nil {
		t.Fatal(err)
	}
	if err := f.owner.QueryRow(`SELECT id FROM organizations WHERE tenant_id=$1`, created.ID).Scan(&orgID); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := provision.QueryRow(ctx, `SELECT count(*) FROM change_publication WHERE request_id=$1`, journalActor.RequestID).Scan(&count); err != nil || count != 5 {
		t.Fatalf("bootstrap events=%d err=%v", count, err)
	}
	// Two local facts refer to one resulting representation, without being merged.
	console := NewTenancyStore(app)
	actor := domain.Actor{TenantID: created.ID, UserID: userID, TenantRole: domain.TenantRoleOwner, RequestID: journalActor.RequestID}
	otherUser := "90000000-0000-0000-0000-000000000003"
	users := NewUserStore(provision)
	if _, err := users.EnsureUser(ctx, authdomain.ProvisioningActor(journalActor), authdomain.AccountProvisioning{TenantID: created.ID, UserID: otherUser, Email: "other@example.test", TenantRole: "member", Status: authdomain.AccountActive}, nil); err != nil {
		t.Fatal(err)
	}
	membership := domain.OrganizationMembership{TenantID: created.ID, OrganizationID: orgID, UserID: otherUser, Role: domain.OrganizationRoleMember, Status: domain.StatusActive}
	if _, err := console.SetOrganizationMembership(ctx, actor, domain.MembershipChange{Membership: membership, ManageOwners: true}); err != nil {
		t.Fatal(err)
	}
	membership.Role = domain.OrganizationRoleAdmin
	membership.Status = domain.StatusSuspended
	if _, err := console.SetOrganizationMembership(ctx, actor, domain.MembershipChange{Membership: membership, ManageOwners: true}); err != nil {
		t.Fatal(err)
	}
	var matches bool
	if err := provision.QueryRow(ctx, `SELECT count(*)=2 AND count(DISTINCT id)=2 AND count(DISTINCT etag)=1 FROM change_publication WHERE event_type IN ('organization_membership.role_changed.v1','organization_membership.status_changed.v1')`).Scan(&matches); err != nil || !matches {
		t.Fatalf("distinct local facts missing: %v", err)
	}
	if _, err := console.SetOrganizationMembership(ctx, actor, domain.MembershipChange{Membership: membership, ManageOwners: true}); err != nil {
		t.Fatal(err)
	}
	if err := provision.QueryRow(ctx, `SELECT count(*) FROM change_publication`).Scan(&count); err != nil || count != 9 {
		t.Fatalf("local no-op added event: %d %v", count, err)
	}
	events, err := console.ListEvents(ctx, created.ID, 100)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range events {
		if e.ActorURI == journalActor.URI && e.RequestID == journalActor.RequestID {
			found = true
		}
	}
	if !found {
		t.Fatal("URI actor not readable by tenant console")
	}
	for _, pool := range []*pgxpool.Pool{app, provision} {
		for _, query := range []string{`DELETE FROM change_publication`, `UPDATE change_publication_state SET horizon=999`, `SELECT nextval('change_event_sequence')`, `SELECT prune_change_history(now(),now())`, `INSERT INTO change_publication SELECT * FROM change_publication LIMIT 1`} {
			if _, err := pool.Exec(ctx, query); err == nil {
				t.Fatalf("forbidden operation succeeded: %s", query)
			}
		}
	}
	if _, err := app.Exec(ctx, `SELECT * FROM change_publication`); err == nil {
		t.Fatal("public role read global publication")
	}
	// Publication pruning is a prefix. An older timestamp behind a recent event
	// remains until the recent predecessor expires too.
	if _, err := f.owner.Exec(`UPDATE change_publication SET occurred_at=now()-interval '2 hours' WHERE sequence<>2`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.owner.Exec(`SELECT prune_change_history(now()-interval '1 hour',now()-interval '1 hour')`); err != nil {
		t.Fatal(err)
	}
	var floor int64
	if err := provision.QueryRow(ctx, `SELECT retention_floor FROM change_publication_state`).Scan(&floor); err != nil || floor != 1 {
		t.Fatalf("retention floor=%d err=%v", floor, err)
	}
	if err := provision.QueryRow(ctx, `SELECT count(*) FROM change_publication`).Scan(&count); err != nil || count != 8 {
		t.Fatalf("retained suffix count=%d err=%v", count, err)
	}
	if _, err := f.owner.Exec(`SELECT prune_change_history(now(),now())`); err != nil {
		t.Fatal(err)
	}
	if err := provision.QueryRow(ctx, `SELECT count(*) FROM change_publication`).Scan(&count); err != nil || count != 0 {
		t.Fatal("publication not pruned")
	}
	// A new CLI mutation remains readable; rollback removes only URI-attributed
	// audit rows and invalidates the whole publication sequence.
	cliActor := journalActor
	cliActor.URI = domain.ProvisioningCLIActor
	if _, err := NewTenancyStore(provision).EnsureTenant(ctx, cliActor, domain.Tenant{ID: created.ID, Slug: "local", Name: "Changed", Status: domain.StatusActive}, nil); err != nil {
		t.Fatal(err)
	}
	engine, db, err := newMigrationEngine(ctx, f.databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	defer engine.Close()
	if err := migrateTestTo(engine, 8); err != nil {
		t.Fatal(err)
	}
	if err := f.owner.QueryRow(`SELECT count(*) FROM tenancy_events`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("URI facts survived rollback: %d %v", count, err)
	}
	if err := engine.Up(); err != nil {
		t.Fatal(err)
	}
}
