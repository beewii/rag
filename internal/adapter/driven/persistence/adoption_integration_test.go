//go:build integration

package persistence

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/kvitrvn/go-saas/internal/adapter/driven/persistence/migrations"
	auth "github.com/kvitrvn/go-saas/internal/core/auth/domain"
	"github.com/kvitrvn/go-saas/internal/core/tenancy/domain"
)

func TestAdoptionExportAndLeafDeletion(t *testing.T) {
	f := newPlatformStoreFixture(t)
	pool := journalPool(t, f, "go_saas_provisioner")
	ctx := t.Context()
	store := NewTenancyStore(pool)
	const tenant = "90000000-0000-0000-0000-000000000061"
	const org = "90000000-0000-0000-0000-000000000062"
	const member = "90000000-0000-0000-0000-000000000063"
	const other = "90000000-0000-0000-0000-000000000064"
	if _, err := store.EnsureTenant(ctx, journalActor, domain.Tenant{ID: tenant, Slug: "adoption", Name: "Adoption", Status: domain.StatusActive}, nil); err != nil {
		t.Fatal(err)
	}
	host, err := store.EnsureTenantDomain(ctx, journalActor, domain.TenantDomain{TenantID: tenant, Hostname: "adoption.test", Status: domain.StatusActive}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.EnsureOrganization(ctx, journalActor, domain.Organization{ID: org, TenantID: tenant, Slug: "home", Name: "Home", Status: domain.StatusActive}, nil); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{member, other} {
		identity := &auth.ExternalIdentity{Issuer: "https://issuer.test", Subject: id}
		if _, err := NewUserStore(pool).EnsureUser(ctx, auth.ProvisioningActor(journalActor), auth.AccountProvisioning{TenantID: tenant, UserID: id, Email: id + "@example.test", DisplayName: "Export name", TenantRole: "owner", Status: auth.AccountActive, Identity: identity}, nil); err != nil {
			t.Fatal(err)
		}
	}
	membership := domain.OrganizationMembership{TenantID: tenant, OrganizationID: org, UserID: member, Role: domain.OrganizationRoleOwner, Status: domain.StatusActive}
	if _, err := store.EnsureOrganizationMembership(ctx, journalActor, membership, nil); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	count, err := NewProvisioningReadStore(pool).Export(ctx, &output)
	if err != nil || count != 6 {
		t.Fatalf("export count=%d err=%v", count, err)
	}
	if strings.Contains(output.String(), "principal_id") || strings.Contains(output.String(), "secrets") || !strings.Contains(output.String(), "identity") {
		t.Fatal("export identity boundary")
	}
	for _, line := range bytes.Split(bytes.TrimSpace(output.Bytes()), []byte{'\n'}) {
		if !json.Valid(line) {
			t.Fatal("invalid export line")
		}
	}
	if err := store.DeleteMembership(ctx, journalActor, tenant, org, member, nil); !errors.Is(err, domain.ErrLastOwner) {
		t.Fatalf("last owner=%v", err)
	}
	membership.UserID = other
	if _, err := store.EnsureOrganizationMembership(ctx, journalActor, membership, nil); err != nil {
		t.Fatal(err)
	}
	before, err := NewChangeStore(pool).CaptureChangePosition(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteDomain(ctx, journalActor, tenant, host.Hostname, &domain.WriteCondition{UpdatedAtMicros: []int64{0}}); !errors.Is(err, domain.ErrPreconditionFailed) {
		t.Fatalf("stale delete=%v", err)
	}
	if err := store.DeleteDomain(ctx, journalActor, tenant, host.Hostname, &domain.WriteCondition{UpdatedAtMicros: []int64{host.UpdatedAt.UnixMicro()}}); err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteDomain(ctx, journalActor, tenant, host.Hostname, nil); err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteDomain(ctx, journalActor, tenant, host.Hostname, &domain.WriteCondition{Any: true}); !errors.Is(err, domain.ErrPreconditionFailed) {
		t.Fatal("missing conditional delete", err)
	}
	if err := store.DeleteMembership(ctx, journalActor, tenant, org, member, nil); err != nil {
		t.Fatal(err)
	}
	facts, err := NewChangeStore(pool).ReadChanges(ctx, before, 100)
	if err != nil || len(facts.Items) != 2 || facts.Items[0].Type != "tenant_domain.deleted.v1" || facts.Items[1].Type != "organization_membership.deleted.v1" {
		t.Fatalf("deletion facts=%+v err=%v", facts, err)
	}
	if _, err := NewProvisioningReadStore(pool).ReadDomain(ctx, tenant, host.Hostname); !errors.Is(err, domain.ErrNotFound) {
		t.Fatal("deleted domain visible", err)
	}
	if _, err := store.EnsureTenantDomain(ctx, journalActor, host, nil); err != nil {
		t.Fatal("hostname not reusable", err)
	}
	if _, err := store.EnsureOrganizationMembership(ctx, journalActor, domain.OrganizationMembership{TenantID: tenant, OrganizationID: org, UserID: member, Role: domain.OrganizationRoleMember, Status: domain.StatusSuspended}, nil); err != nil {
		t.Fatal("membership not reusable", err)
	}
	// A failure in the audit path must leave the leaf in place.
	broken := journalActor
	broken.RequestID = "invalid"
	if err := store.DeleteDomain(ctx, broken, tenant, host.Hostname, nil); err == nil {
		t.Fatal("invalid audit accepted")
	}
	if _, err := NewProvisioningReadStore(pool).ReadDomain(ctx, tenant, host.Hostname); err != nil {
		t.Fatal("failed journal deleted domain", err)
	}
	// Cross-tenant requests cannot delete another tenant's global hostname.
	if err := store.DeleteDomain(ctx, journalActor, other, host.Hostname, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := NewProvisioningReadStore(pool).ReadDomain(ctx, tenant, host.Hostname); err != nil {
		t.Fatal(err)
	}
	owner := journalPool(t, f, "go_saas")
	if _, err := owner.Exec(ctx, `INSERT INTO webhook_subscriptions(id,url,status,secrets,last_sequence) VALUES($1,'https://receiver.test','active',ARRAY['private'],0)`, tenant); err != nil {
		t.Fatal(err)
	}
	if err := RequireDetachedWebhooks(ctx, pool); err == nil {
		t.Fatal("residual subscriptions ignored")
	}
	if err := DetachWebhooks(ctx, pool); err == nil {
		t.Fatal("provisioner performed owner-only cleanup")
	}
	if err := DetachWebhooks(ctx, owner); err != nil {
		t.Fatal(err)
	}
	if err := RequireDetachedWebhooks(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if _, err := NewProvisioningReadStore(pool).ReadMember(ctx, tenant, member); err != nil {
		t.Fatal("detach removed member", err)
	}
	// Concurrent deletion of two owners must leave exactly one active owner.
	membership.UserID = member
	if _, err := store.EnsureOrganizationMembership(ctx, journalActor, membership, nil); err != nil {
		t.Fatal(err)
	}
	start, results := make(chan struct{}), make(chan error, 2)
	for _, id := range []string{member, other} {
		go func() {
			<-start
			results <- store.DeleteMembership(ctx, journalActor, tenant, org, id, nil)
		}()
	}
	close(start)
	first, second := <-results, <-results
	if !((first == nil && errors.Is(second, domain.ErrLastOwner)) || (second == nil && errors.Is(first, domain.ErrLastOwner))) {
		t.Fatalf("concurrent owner deletion: %v, %v", first, second)
	}
	tx, err := owner.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	for _, direction := range []string{"down", "up"} {
		data, err := migrations.Files.ReadFile("000015_leaf_resource_deletion." + direction + ".sql")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, string(data)); err != nil {
			t.Fatal(err)
		}
	}
}

func TestExportFailureKeepsDatabaseUnchanged(t *testing.T) {
	f := newPlatformStoreFixture(t)
	pool := journalPool(t, f, "go_saas_provisioner")
	sentinel := errors.New("disk full")
	_, err := NewTenancyStore(pool).EnsureTenant(t.Context(), journalActor, domain.Tenant{ID: "90000000-0000-0000-0000-000000000071", Slug: "export", Name: "Export", Status: domain.StatusSuspended}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewProvisioningReadStore(pool).Export(t.Context(), failingExportWriter{sentinel}); !errors.Is(err, sentinel) {
		t.Fatal(err)
	}
	// A subsequent operation succeeds on the pooled connection after rollback.
	if err := withTenant(t.Context(), pool, "90000000-0000-0000-0000-000000000071", func(tx pgx.Tx) error {
		var count int
		return tx.QueryRow(t.Context(), `SELECT count(*) FROM users`).Scan(&count)
	}); err != nil {
		t.Fatal(err)
	}
}

type failingExportWriter struct{ err error }

func (w failingExportWriter) Write([]byte) (int, error) { return 0, w.err }

func TestExportSnapshotSurvivesConcurrentMutation(t *testing.T) {
	f := newPlatformStoreFixture(t)
	pool := journalPool(t, f, "go_saas_provisioner")
	store := NewTenancyStore(pool)
	const tenant = "90000000-0000-0000-0000-000000000075"
	const org = "90000000-0000-0000-0000-000000000076"
	ctx := t.Context()
	if _, err := store.EnsureTenant(ctx, journalActor, domain.Tenant{ID: tenant, Slug: "snapshot", Name: "Snapshot", Status: domain.StatusActive}, nil); err != nil {
		t.Fatal(err)
	}
	item := domain.Organization{ID: org, TenantID: tenant, Slug: "home", Name: "Before mutation", Status: domain.StatusActive}
	if _, err := store.EnsureOrganization(ctx, journalActor, item, nil); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	changed := false
	_, err := NewProvisioningReadStore(pool).Export(ctx, exportWriterFunc(func(data []byte) (int, error) {
		if !changed {
			changed = true
			item.Name = "After mutation"
			if _, err := store.EnsureOrganization(ctx, journalActor, item, nil); err != nil {
				return 0, err
			}
		}
		return output.Write(data)
	}))
	if err != nil || !strings.Contains(output.String(), "Before mutation") || strings.Contains(output.String(), "After mutation") {
		t.Fatalf("inconsistent snapshot: %v %s", err, &output)
	}
}

type exportWriterFunc func([]byte) (int, error)

func (f exportWriterFunc) Write(data []byte) (int, error) { return f(data) }
