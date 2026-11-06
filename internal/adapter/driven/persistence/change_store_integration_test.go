//go:build integration

package persistence

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/kvitrvn/go-saas/internal/core/tenancy/domain"
)

func TestChangeFeedPagingIdentityAndRetention(t *testing.T) {
	f := newPlatformStoreFixture(t)
	pool := journalPool(t, f, "go_saas_provisioner")
	feed, tenants := NewChangeStore(pool), NewTenancyStore(pool)
	ctx := t.Context()
	source, err := feed.Source(ctx)
	if err != nil || !strings.HasPrefix(source, "urn:uuid:") {
		t.Fatalf("source=%q err=%v", source, err)
	}
	second := NewChangeStore(journalPool(t, f, "go_saas_provisioner"))
	if again, err := second.Source(ctx); err != nil || again != source {
		t.Fatal("replicas changed source")
	}
	app := NewChangeStore(journalPool(t, f, "go_saas_app"))
	if _, err := app.Source(ctx); err == nil {
		t.Fatal("public role read feed identity")
	}
	if position, err := feed.CaptureChangePosition(ctx); err != nil || position != 0 {
		t.Fatal("nonempty initial position")
	}
	if page, err := feed.ReadChanges(ctx, 0, 1); err != nil || page.Items == nil || len(page.Items) != 0 || page.HasMore || page.NextSequence != 0 {
		t.Fatalf("empty page=%+v error=%v", page, err)
	}
	const tenantID = "92000000-0000-0000-0000-000000000001"
	tenant := domain.Tenant{ID: tenantID, Slug: "feed", Name: "Initial", Status: domain.StatusActive}
	for _, name := range []string{"First", "Second", "Third"} {
		tenant.Name = name
		if _, err := tenants.EnsureTenant(ctx, journalActor, tenant, nil); err != nil {
			t.Fatal(err)
		}
	}
	first, err := feed.ReadChanges(ctx, 0, 1)
	if err != nil || len(first.Items) != 1 || !first.HasMore || first.NextSequence != 1 {
		t.Fatalf("first=%+v %v", first, err)
	}
	last, err := feed.ReadChanges(ctx, first.NextSequence, 1000)
	if err != nil || len(last.Items) != 2 || last.HasMore || last.NextSequence != 3 {
		t.Fatalf("last=%+v %v", last, err)
	}
	repeated, err := second.ReadChanges(ctx, 0, 100)
	if err != nil || len(repeated.Items) != 3 || repeated.Items[0].ID != first.Items[0].ID {
		t.Fatal("replay identity changed")
	}
	if _, err := feed.ReadChanges(ctx, 4, 10); !errors.Is(err, domain.ErrInvalidChangePosition) {
		t.Fatalf("future position=%v", err)
	}
	if _, err := f.owner.Exec(`SELECT prune_change_history(now(),now())`); err != nil {
		t.Fatal(err)
	}
	if _, err := feed.ReadChanges(ctx, first.NextSequence, 10); !errors.Is(err, domain.ErrChangeHistoryExpired) {
		t.Fatalf("lost history not expired: %v", err)
	}
	page, err := feed.ReadChanges(ctx, last.NextSequence, 1)
	if err != nil || len(page.Items) != 0 || page.NextSequence != 3 {
		t.Fatalf("retained boundary=%+v %v", page, err)
	}
	if horizon, err := feed.CaptureChangePosition(ctx); err != nil || horizon != 3 {
		t.Fatal("empty table lost horizon")
	}
	tenant.Name = "After retention"
	if _, err := tenants.EnsureTenant(ctx, journalActor, tenant, nil); err != nil {
		t.Fatal(err)
	}
	if page, err := feed.ReadChanges(ctx, 3, 1); err != nil || len(page.Items) != 1 || page.NextSequence != 4 {
		t.Fatalf("post-retention page=%+v %v", page, err)
	}
	engine, db, err := newMigrationEngine(ctx, f.databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	defer engine.Close()
	if err := migrateTestTo(engine, 9); err != nil {
		t.Fatal(err)
	}
	if err := engine.Up(); err != nil {
		t.Fatal(err)
	}
	if next, err := feed.Source(ctx); err != nil || next == source {
		t.Fatal("recreated identity reused old feed")
	}
}

func TestChangePageSnapshotSurvivesConcurrentPruning(t *testing.T) {
	f := newPlatformStoreFixture(t)
	pool := journalPool(t, f, "go_saas_provisioner")
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	tenants, feed := NewTenancyStore(pool), NewChangeStore(pool)
	if _, err := tenants.EnsureTenant(ctx, journalActor, domain.Tenant{ID: "92000000-0000-0000-0000-000000000001", Slug: "prune", Name: "Prune", Status: domain.StatusActive}, nil); err != nil {
		t.Fatal(err)
	}
	maintenance, err := f.owner.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer maintenance.Rollback()
	if _, err := maintenance.ExecContext(ctx, `LOCK TABLE change_publication IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	type result struct {
		page domain.ChangePage
		err  error
	}
	results := make(chan result, 1)
	go func() { p, e := feed.ReadChanges(ctx, 0, 10); results <- result{p, e} }()
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		var waiting int
		if err := f.owner.QueryRowContext(ctx, `SELECT count(*) FROM pg_stat_activity WHERE wait_event_type='Lock' AND query LIKE 'SELECT sequence,id,event_type%'`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting > 0 {
			break
		}
		select {
		case r := <-results:
			t.Fatalf("page did not wait for publication lock: %+v", r)
		case <-ctx.Done():
			t.Fatal("reader never established snapshot")
		case <-ticker.C:
		}
	}
	if _, err := maintenance.ExecContext(ctx, `SELECT prune_change_history(now(),now())`); err != nil {
		t.Fatal(err)
	}
	if err := maintenance.Commit(); err != nil {
		t.Fatal(err)
	}
	r := <-results
	if r.err != nil || len(r.page.Items) != 1 || r.page.NextSequence != 1 {
		t.Fatalf("snapshot skipped pruned event: %+v %v", r.page, r.err)
	}
	if _, err := feed.ReadChanges(ctx, 0, 10); !errors.Is(err, domain.ErrChangeHistoryExpired) {
		t.Fatalf("next snapshot failed to expire: %v", err)
	}
}

func TestChangeFeedUpgradePreservesResourcesWithoutBackfillingHistory(t *testing.T) {
	f := newPlatformStoreFixture(t)
	ctx := t.Context()
	engine, db, err := newMigrationEngine(ctx, f.databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	defer engine.Close()
	if err := migrateTestTo(engine, 7); err != nil {
		t.Fatal(err)
	}
	const tenantID = "92000000-0000-0000-0000-000000000001"
	const orgID = "92000000-0000-0000-0000-000000000002"
	const memberID = "92000000-0000-0000-0000-000000000003"
	tx, err := f.owner.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT set_config('app.tenant_id',$1,true)`, tenantID); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{
		`INSERT INTO tenants(id,slug,name,disabled_at,updated_at) VALUES($1,'legacy','Legacy','2020-01-01','2020-01-01')`,
		`INSERT INTO tenant_domains(tenant_id,hostname,disabled_at,updated_at) VALUES($1,'legacy.localhost','2020-01-01','2020-01-01')`,
		`INSERT INTO organizations(tenant_id,id,slug,name,disabled_at,updated_at) VALUES($1,'` + orgID + `','legacy','Legacy','2020-01-01','2020-01-01')`,
		`INSERT INTO users(tenant_id,id,email,tenant_role,disabled_at,updated_at) VALUES($1,'` + memberID + `','legacy@example.test','member','2020-01-01','2020-01-01')`,
		`INSERT INTO organization_memberships(tenant_id,organization_id,user_id,role,disabled_at,updated_at) VALUES($1,'` + orgID + `','` + memberID + `','member','2020-01-01','2020-01-01')`,
	} {
		if _, err := tx.ExecContext(ctx, query, tenantID); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := engine.Up(); err != nil {
		t.Fatal(err)
	}
	pool := journalPool(t, f, "go_saas_provisioner")
	feed, reads := NewChangeStore(pool), NewProvisioningReadStore(pool)
	if position, err := feed.CaptureChangePosition(ctx); err != nil || position != 0 {
		t.Fatalf("upgrade invented replay history: %d, %v", position, err)
	}
	page := domain.ReadPage{Limit: 100}
	legacyTime := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	tenants, err := reads.ListProvisioningTenants(ctx, page)
	if err != nil || len(tenants) != 1 || tenants[0].Status != domain.StatusSuspended || !tenants[0].UpdatedAt.Equal(legacyTime) {
		t.Fatalf("legacy tenants: %+v %v", tenants, err)
	}
	domains, err := reads.ListProvisioningDomains(ctx, tenantID, page)
	if err != nil || len(domains) != 1 || domains[0].Status != domain.StatusSuspended || !domains[0].UpdatedAt.Equal(legacyTime) {
		t.Fatalf("legacy domains: %+v %v", domains, err)
	}
	orgs, err := reads.ListProvisioningOrganizations(ctx, tenantID, page)
	if err != nil || len(orgs) != 1 || orgs[0].Status != domain.StatusSuspended || !orgs[0].UpdatedAt.Equal(legacyTime) {
		t.Fatalf("legacy organizations: %+v %v", orgs, err)
	}
	members, err := reads.ListProvisioningMembers(ctx, tenantID, page)
	if err != nil || len(members) != 1 || members[0].Status != domain.StatusSuspended || !members[0].UpdatedAt.Equal(legacyTime) {
		t.Fatalf("legacy members: %+v %v", members, err)
	}
	memberships, err := reads.ListProvisioningMemberships(ctx, tenantID, orgID, page)
	if err != nil || len(memberships) != 1 || memberships[0].Status != domain.StatusSuspended || !memberships[0].UpdatedAt.Equal(legacyTime) {
		t.Fatalf("legacy memberships: %+v %v", memberships, err)
	}
	tenant := tenants[0]
	tenant.Name = "Changed after upgrade"
	if _, err := NewTenancyStore(pool).EnsureTenant(ctx, journalActor, tenant, &domain.WriteCondition{UpdatedAtMicros: []int64{legacyTime.UnixMicro()}}); err != nil {
		t.Fatal(err)
	}
	changes, err := feed.ReadChanges(ctx, 0, 100)
	if err != nil || len(changes.Items) != 1 || changes.Items[0].Type != "tenant.updated.v1" || changes.NextSequence != 1 {
		t.Fatalf("post-upgrade replay: %+v %v", changes, err)
	}
}
