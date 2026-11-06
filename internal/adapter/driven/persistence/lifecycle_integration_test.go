//go:build integration

package persistence

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/kvitrvn/go-saas/internal/adapter/driven/persistence/migrations"
	auth "github.com/kvitrvn/go-saas/internal/core/auth/domain"
	platform "github.com/kvitrvn/go-saas/internal/core/platform/domain"
	"github.com/kvitrvn/go-saas/internal/core/tenancy/domain"
)

func TestResourceLifecycleRetentionExportAndPurge(t *testing.T) {
	f := newPlatformStoreFixture(t)
	ctx := t.Context()
	provision := journalPool(t, f, "go_saas_provisioner")
	owner := journalPool(t, f, "go_saas")
	worker := journalPool(t, f, "go_saas_webhook")
	life := NewLifecycleStore(provision)
	store := NewTenancyStore(provision)
	reads := NewProvisioningReadStore(provision)
	tenant, err := f.store.CreateTenant(ctx, platform.Actor{PrincipalID: f.actor.ID, PlatformRole: "admin:platform"}, platform.CreateTenant{Slug: "lifecycle", Name: "Lifecycle", Domain: "lifecycle.test", OwnerEmail: f.actor.Email})
	if err != nil {
		t.Fatal(err)
	}
	const member = "70000000-0000-0000-0000-000000000001"
	if _, err := NewUserStore(provision).EnsureUser(ctx, auth.ProvisioningActor(journalActor), auth.AccountProvisioning{TenantID: tenant.ID, UserID: member, Email: "erase@example.test", TenantRole: "member", Status: auth.AccountActive}, nil); err != nil {
		t.Fatal(err)
	}
	var org, firstOwner string
	if err := owner.QueryRow(ctx, `SELECT id FROM organizations WHERE tenant_id=$1`, tenant.ID).Scan(&org); err != nil {
		t.Fatal(err)
	}
	if err := owner.QueryRow(ctx, `SELECT id FROM users WHERE tenant_id=$1 AND tenant_role='owner'`, tenant.ID).Scan(&firstOwner); err != nil {
		t.Fatal(err)
	}
	if _, err := life.ScheduleDeletion(ctx, journalActor, "member", tenant.ID, firstOwner, nil, time.Hour); !errors.Is(err, domain.ErrLastOwner) {
		t.Fatalf("owner removal: %v", err)
	}
	// A member who acted on another resource leaves a sanitized actor, not a broken FK.
	if err := withTenant(ctx, owner, tenant.ID, func(tx pgx.Tx) error {
		return RecordResourceEvent(ctx, tx, ResourceEvent{TenantID: tenant.ID, ActorUserID: member, RequestID: journalActor.RequestID, Action: "organization.status_changed", ResourceType: "organization", SubjectID: org})
	}); err != nil {
		t.Fatal(err)
	}
	d, err := life.ScheduleDeletion(ctx, journalActor, "member", tenant.ID, member, nil, time.Hour+500*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if d.PurgeAfter.Sub(d.DeletedAt) < time.Hour+500*time.Millisecond {
		t.Fatal("retention rounded down")
	}
	repeated, err := life.ScheduleDeletion(ctx, journalActor, "member", tenant.ID, member, nil, time.Hour+500*time.Millisecond)
	if err != nil || !repeated.DeletedAt.Equal(d.DeletedAt) {
		t.Fatal("non-idempotent delete", err)
	}
	m, err := reads.ReadMember(ctx, tenant.ID, member)
	if err != nil || m.Status != domain.StatusDeleted {
		t.Fatalf("deleted view: %+v %v", m, err)
	}
	if _, err := NewUserStore(provision).EnsureUser(ctx, auth.ProvisioningActor(journalActor), auth.AccountProvisioning{TenantID: tenant.ID, UserID: member, Email: "changed@example.test", TenantRole: "member", Status: auth.AccountActive}, nil); !errors.Is(err, domain.ErrDeleted) {
		t.Fatalf("resurrection: %v", err)
	}
	if err := store.DeleteMembership(ctx, journalActor, tenant.ID, org, member, nil); err != nil {
		t.Fatal(err)
	} // absent is an idempotent no-op
	if count, err := NewLifecycleStore(worker).PurgeDue(ctx); err != nil || count != 0 {
		t.Fatalf("unconfirmed purge=%d %v", count, err)
	}
	if _, err := life.ConfirmExport(ctx, journalActor, "member", tenant.ID, member, &domain.WriteCondition{UpdatedAtMicros: []int64{0}}, strings.Repeat("a", 64)); !errors.Is(err, domain.ErrPreconditionFailed) {
		t.Fatal("stale confirmation", err)
	}
	condition := &domain.WriteCondition{UpdatedAtMicros: []int64{d.DeletedAt.UnixMicro()}}
	if _, err := life.ConfirmExport(ctx, journalActor, "member", tenant.ID, member, condition, strings.Repeat("a", 64)); err != nil {
		t.Fatal(err)
	}
	if _, err := life.ConfirmExport(ctx, journalActor, "member", tenant.ID, member, condition, strings.Repeat("b", 64)); !errors.Is(err, domain.ErrConflict) {
		t.Fatal("replaced receipt", err)
	}
	if count, err := NewLifecycleStore(worker).PurgeDue(ctx); err != nil || count != 0 {
		t.Fatalf("early purge=%d %v", count, err)
	}
	// Maintenance role can advance only the test fixture's clock boundary.
	if _, err := owner.Exec(ctx, `UPDATE resource_deletions SET deleted_at=clock_timestamp()-interval '2 hours',purge_after=clock_timestamp()-interval '1 hour' WHERE resource_id=$1`, member); err != nil {
		t.Fatal(err)
	}
	if _, err := provision.Exec(ctx, `SELECT purge_resource('member',$1,$2)`, tenant.ID, member); err == nil {
		t.Fatal("provisioner purged")
	}
	if count, err := NewLifecycleStore(worker).PurgeDue(ctx); err != nil || count != 1 {
		t.Fatalf("member purge=%d %v", count, err)
	}
	if _, err := reads.ReadMember(ctx, tenant.ID, member); !errors.Is(err, domain.ErrNotFound) {
		t.Fatal("member survived", err)
	}
	var sanitized bool
	if err := owner.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM tenancy_events WHERE actor_uri='urn:go-saas:actor:erased')`).Scan(&sanitized); err != nil || !sanitized {
		t.Fatal("actor not sanitized", err)
	}

	// Global authentication references and already materialized webhook bytes
	// must disappear with the tenant, while the base-origin principal survives.
	if _, err := owner.Exec(ctx, `INSERT INTO sessions(principal_id,hostname,active_tenant_id,provider_id,token_hash,expires_at) VALUES($1,'lifecycle.test',$2,'oidc',decode('11','hex'),now()+interval '1 hour'),($1,'base.test',$2,'oidc',decode('22','hex'),now()+interval '1 hour')`, f.actor.ID, tenant.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := owner.Exec(ctx, `INSERT INTO session_handoffs(principal_id,target_hostname,active_tenant_id,provider_id,token_hash,browser_binding_hash,expires_at) VALUES($1,'lifecycle.test',$2,'oidc',decode('33','hex'),decode('44','hex'),now()+interval '1 hour')`, f.actor.ID, tenant.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := owner.Exec(ctx, `INSERT INTO auth_requests(target_hostname,target_tenant_id,provider_id,start_token_hash,browser_binding_hash,expires_at) VALUES('lifecycle.test',$1,'oidc',decode('55','hex'),decode('66','hex'),now()+interval '1 hour')`, tenant.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := owner.Exec(ctx, `INSERT INTO webhook_subscriptions(id,url,status,secrets,last_sequence) VALUES($1,'https://receiver.test','active',ARRAY['secret'],0)`, tenant.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := owner.Exec(ctx, `INSERT INTO webhook_deliveries(subscription_id,event_id,sequence,event_at,body) SELECT $1,id,sequence,occurred_at,convert_to(jsonb_build_object('data',jsonb_build_object('key',resource_key))::text,'UTF8') FROM change_publication WHERE tenant_id=$1 LIMIT 1`, tenant.ID); err != nil {
		t.Fatal(err)
	}
	const otherTenant = "70000000-0000-0000-0000-000000000009"
	if _, err := store.EnsureTenant(ctx, journalActor, domain.Tenant{ID: otherTenant, Slug: "preserved", Name: "Preserved", Status: domain.StatusActive}, nil); err != nil {
		t.Fatal(err)
	}
	// Parent deletion freezes descendants and retains them for export.
	td, err := life.ScheduleDeletion(ctx, journalActor, "tenant", tenant.ID, tenant.ID, nil, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.EnsureOrganization(ctx, journalActor, domain.Organization{ID: org, TenantID: tenant.ID, Slug: "home", Name: "changed", Status: domain.StatusActive}, nil); !errors.Is(err, domain.ErrDeleted) {
		t.Fatal("changed frozen subtree", err)
	}
	if _, err := NewTenancyStore(journalPool(t, f, "go_saas_app")).ResolveActiveTenantByHostname(ctx, "lifecycle.test"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatal("deleted tenant accessible", err)
	}
	var export bytes.Buffer
	if _, err := reads.Export(ctx, &export); err != nil || !strings.Contains(export.String(), `"status": "deleted"`) {
		t.Fatal("deleted resource missing from export", err)
	}
	tx, err := owner.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	down, err := migrations.Files.ReadFile("000016_resource_lifecycle.down.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, string(down)); err == nil {
		t.Fatal("rollback accepted pending deletion")
	}
	_ = tx.Rollback(ctx)
	// Inject a product FK and hook. Failure must preserve every foundation row.
	if _, err := owner.Exec(ctx, `CREATE TABLE lifecycle_product_fixture(tenant_id uuid REFERENCES tenants(id))`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = owner.Exec(context.Background(), `DROP TABLE IF EXISTS lifecycle_product_fixture`) })
	if _, err := owner.Exec(ctx, `INSERT INTO lifecycle_product_fixture VALUES($1)`, tenant.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := life.ConfirmExport(ctx, journalActor, "tenant", tenant.ID, tenant.ID, &domain.WriteCondition{UpdatedAtMicros: []int64{td.DeletedAt.UnixMicro()}}, strings.Repeat("c", 64)); err != nil {
		t.Fatal(err)
	}
	if _, err := owner.Exec(ctx, `UPDATE resource_deletions SET deleted_at=clock_timestamp()-interval '2 hours',purge_after=clock_timestamp()-interval '1 hour' WHERE tenant_id=$1`, tenant.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := NewLifecycleStore(worker).PurgeDue(ctx); err == nil {
		t.Fatal("purge ignored product FK")
	}
	if _, err := reads.ReadTenant(ctx, tenant.ID); err != nil {
		t.Fatal("failed purge removed root", err)
	}
	if _, err := owner.Exec(ctx, `CREATE OR REPLACE FUNCTION purge_product_resources(kind text,scope uuid,target uuid) RETURNS void LANGUAGE plpgsql SET search_path=pg_catalog AS $$ BEGIN DELETE FROM public.lifecycle_product_fixture WHERE tenant_id=scope; END $$`); err != nil {
		t.Fatal(err)
	}
	if count, err := NewLifecycleStore(worker).PurgeDue(ctx); err != nil || count != 1 {
		t.Fatalf("tenant purge=%d %v", count, err)
	}
	if _, err := reads.ReadTenant(ctx, tenant.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatal("tenant survived", err)
	}
	var facts int
	if err := owner.QueryRow(ctx, `SELECT count(*) FROM change_publication WHERE tenant_id=$1 AND event_type<>'tenant.purged.v1'`, tenant.ID).Scan(&facts); err != nil || facts != 0 {
		t.Fatal("old publication survived", facts, err)
	}
	if err := owner.QueryRow(ctx, `SELECT count(*) FROM change_publication WHERE tenant_id=$1 AND event_type='tenant.purged.v1'`, tenant.ID).Scan(&facts); err != nil || facts != 1 {
		t.Fatal("terminal event missing", facts, err)
	}

	var remaining int
	for _, query := range []string{`SELECT count(*) FROM sessions WHERE hostname='lifecycle.test' OR active_tenant_id=$1`, `SELECT count(*) FROM session_handoffs WHERE active_tenant_id=$1`, `SELECT count(*) FROM auth_requests WHERE target_tenant_id=$1`, `SELECT count(*) FROM webhook_deliveries WHERE subscription_id=$1`, `SELECT count(*) FROM access_email_outbox WHERE tenant_id=$1`} {
		if err := owner.QueryRow(ctx, query, tenant.ID).Scan(&remaining); err != nil || remaining != 0 {
			t.Fatalf("purge reference remains: %d %v", remaining, err)
		}
	}
	if err := owner.QueryRow(ctx, `SELECT count(*) FROM sessions WHERE hostname='base.test' AND active_tenant_id IS NULL`).Scan(&remaining); err != nil || remaining != 1 {
		t.Fatal("base session not preserved", err)
	}
	if _, err := reads.ReadTenant(ctx, otherTenant); err != nil {
		t.Fatal("purge crossed tenant boundary", err)
	}
	if _, err := store.EnsureTenant(ctx, journalActor, domain.Tenant{ID: tenant.ID, Slug: "lifecycle", Name: "Reused", Status: domain.StatusActive}, nil); err != nil {
		t.Fatal("purged key not reusable", err)
	}
}
