//go:build integration

package persistence

import (
	"bytes"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/beewii/rag/internal/adapter/driven/persistence/migrations"
	"github.com/beewii/rag/internal/core/tenancy/domain"
)

func TestPluginSettingsStoreIsolationSealingAndLifecycle(t *testing.T) {
	f := newPlatformStoreFixture(t)
	ctx := t.Context()
	provision := journalPool(t, f, "rag_provisioner")
	app := journalPool(t, f, "rag_app")
	owner := journalPool(t, f, "rag")
	worker := journalPool(t, f, "rag_webhook")
	const (
		tenantA = "92000000-0000-0000-0000-00000000000a"
		tenantB = "92000000-0000-0000-0000-00000000000b"
		unknown = "92000000-0000-0000-0000-00000000000c"
	)
	tenancy := NewTenancyStore(provision)
	for _, id := range []string{tenantA, tenantB} {
		if _, err := tenancy.EnsureTenant(ctx, journalActor, domain.Tenant{ID: id, Slug: "plugins-" + id[len(id)-1:], Name: "Plugins", Status: domain.StatusActive}, nil); err != nil {
			t.Fatal(err)
		}
	}
	store, err := NewPluginSettingsStore(app, bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}

	// Configuration: a default, then values kept apart by tenant and plugin.
	if config, err := store.Config(ctx, tenantA, "example"); err != nil || config != "{}" {
		t.Fatalf("default config = %q, %v", config, err)
	}
	for _, write := range []struct{ tenant, plugin, config string }{
		{tenantA, "example", `{"greeting": "a"}`},
		{tenantB, "example", `{"greeting": "b"}`},
		{tenantA, "other", `{"greeting": "other"}`},
	} {
		if err := store.SaveConfig(ctx, write.tenant, write.plugin, write.config); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.SaveConfig(ctx, tenantA, "example", `{"greeting": "updated"}`); err != nil {
		t.Fatal(err)
	}
	if config, err := store.Config(ctx, tenantA, "example"); err != nil || config != `{"greeting": "updated"}` {
		t.Fatalf("config = %q, %v", config, err)
	}
	if config, err := store.Config(ctx, tenantB, "example"); err != nil || config != `{"greeting": "b"}` {
		t.Fatalf("other tenant config = %q, %v", config, err)
	}

	// Secrets: sealed at rest, kept apart by tenant, plugin and key.
	if err := store.SetSecret(ctx, tenantA, "example", "token", "s3cret-a"); err != nil {
		t.Fatal(err)
	}
	if err := store.SetSecret(ctx, tenantB, "example", "token", "s3cret-b"); err != nil {
		t.Fatal(err)
	}
	if value, found, err := store.Secret(ctx, tenantA, "example", "token"); err != nil || !found || value != "s3cret-a" {
		t.Fatalf("secret = %q %v %v", value, found, err)
	}
	if _, found, err := store.Secret(ctx, tenantA, "other", "token"); err != nil || found {
		t.Fatalf("another plugin read the secret: found=%v err=%v", found, err)
	}
	var sealed []byte
	if err := owner.QueryRow(ctx, `SELECT sealed FROM plugin_secrets WHERE tenant_id=$1 AND key='token'`, tenantA).Scan(&sealed); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(sealed, []byte("s3cret")) {
		t.Fatal("secret stored in clear")
	}

	// Row-level security: a tenant context sees its own rows only.
	var visible int
	if err := withTenantReadOnly(ctx, app, tenantB, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT (SELECT count(*) FROM plugin_configs) + (SELECT count(*) FROM plugin_secrets)`).Scan(&visible)
	}); err != nil || visible != 2 {
		t.Fatalf("tenant B sees %d rows, want its own 2: %v", visible, err)
	}

	// A row moved to another plugin or key no longer opens.
	if _, err := owner.Exec(ctx, `UPDATE plugin_secrets SET plugin_name='other' WHERE tenant_id=$1 AND plugin_name='example' AND key='token'`, tenantA); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.Secret(ctx, tenantA, "other", "token"); err == nil || !strings.Contains(err.Error(), "open plugin secret") {
		t.Fatalf("swapped row opened: %v", err)
	}
	if _, err := owner.Exec(ctx, `UPDATE plugin_secrets SET plugin_name='example', key='moved' WHERE tenant_id=$1 AND key='token'`, tenantA); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.Secret(ctx, tenantA, "example", "moved"); err == nil {
		t.Fatal("row moved to another key opened")
	}
	if err := store.DeleteSecret(ctx, tenantA, "example", "moved"); err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteSecret(ctx, tenantA, "example", "missing"); err != nil {
		t.Fatalf("deleting a missing secret: %v", err)
	}

	// A store without a key refuses secrets but keeps configuration.
	withoutKey, err := NewPluginSettingsStore(app, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := withoutKey.SetSecret(ctx, tenantA, "example", "token", "v"); !errors.Is(err, ErrSecretsDisabled) {
		t.Fatalf("secret without a key: %v", err)
	}

	// An unknown tenant is reported as not found by every call.
	if err := store.SaveConfig(ctx, unknown, "example", `{}`); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("unknown tenant write: %v", err)
	}
	if _, err := store.Config(ctx, unknown, "example"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("unknown tenant config read: %v", err)
	}
	if _, _, err := store.Secret(ctx, unknown, "example", "token"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("unknown tenant secret read: %v", err)
	}
	if err := store.DeleteSecret(ctx, unknown, "example", "token"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("unknown tenant secret delete: %v", err)
	}

	// The 64 KiB bound applies to the document as jsonb returns it, so a
	// document read back can always be saved again.
	var invalid *domain.ValidationError
	pairs := make([]string, 0, 8000)
	for index := 0; len(strings.Join(pairs, ",")) < 60000; index++ {
		pairs = append(pairs, `"k`+strconv.Itoa(index)+`":1`)
	}
	if err := store.SaveConfig(ctx, tenantA, "example", "{"+strings.Join(pairs, ",")+"}"); !errors.As(err, &invalid) {
		t.Fatalf("a compact document rendered above 64 KiB: %v", err)
	}
	if err := store.SaveConfig(ctx, tenantA, "example", "{"+strings.Join(pairs[:len(pairs)/2], ",")+"}"); err != nil {
		t.Fatal(err)
	}
	stored, err := store.Config(ctx, tenantA, "example")
	if err != nil || len(stored) > 64<<10 {
		t.Fatalf("stored config is %d bytes: %v", len(stored), err)
	}
	if err := store.SaveConfig(ctx, tenantA, "example", stored); err != nil {
		t.Fatalf("saving back a read config: %v", err)
	}
	if err := store.SaveConfig(ctx, tenantA, "example", `{"a": "\u0000"}`); !errors.As(err, &invalid) {
		t.Fatalf("a NUL escape jsonb refuses: %v", err)
	}
	if err := store.SaveConfig(ctx, tenantA, "example", `{"greeting": "updated"}`); err != nil {
		t.Fatal(err)
	}

	// The down migration refuses while settings remain.
	down, err := migrations.Files.ReadFile("000036_plugin_settings.down.sql")
	if err != nil {
		t.Fatal(err)
	}
	tx, err := owner.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Rolled back before any check: an open transaction would hold its
	// connection and block the pool cleanup.
	_, downErr := tx.Exec(ctx, string(down))
	_ = tx.Rollback(ctx)
	if downErr == nil || !strings.Contains(downErr.Error(), "plugin settings exist") {
		t.Fatalf("down migration with rows: %v", downErr)
	}

	// A tenant pending deletion keeps its settings readable but frozen, and
	// the purge removes them with the tenant.
	life := NewLifecycleStore(provision)
	deletion, err := life.ScheduleDeletion(ctx, journalActor, "tenant", tenantB, tenantB, nil, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SaveConfig(ctx, tenantB, "example", `{}`); !errors.Is(err, domain.ErrDeleted) {
		t.Fatalf("write to a tenant pending deletion: %v", err)
	}
	if err := store.DeleteSecret(ctx, tenantB, "example", "token"); !errors.Is(err, domain.ErrDeleted) {
		t.Fatalf("secret delete for a tenant pending deletion: %v", err)
	}
	if err := store.DeleteSecret(ctx, tenantB, "example", "missing"); !errors.Is(err, domain.ErrDeleted) {
		t.Fatalf("missing secret delete for a tenant pending deletion: %v", err)
	}
	if _, found, err := store.Secret(ctx, tenantB, "example", "token"); err != nil || !found {
		t.Fatalf("secret read of a tenant pending deletion: found=%v err=%v", found, err)
	}
	if config, err := store.Config(ctx, tenantB, "example"); err != nil || config != `{"greeting": "b"}` {
		t.Fatalf("read of a tenant pending deletion = %q, %v", config, err)
	}
	if _, err := life.ConfirmExport(ctx, journalActor, "tenant", tenantB, tenantB, &domain.WriteCondition{UpdatedAtMicros: []int64{deletion.DeletedAt.UnixMicro()}}, strings.Repeat("c", 64)); err != nil {
		t.Fatal(err)
	}
	if _, err := owner.Exec(ctx, `UPDATE resource_deletions SET deleted_at=clock_timestamp()-interval '2 hours',purge_after=clock_timestamp()-interval '1 hour' WHERE tenant_id=$1`, tenantB); err != nil {
		t.Fatal(err)
	}
	if count, err := NewLifecycleStore(worker).PurgeDue(ctx); err != nil || count != 1 {
		t.Fatalf("tenant purge = %d, %v", count, err)
	}
	var remaining int
	if err := owner.QueryRow(ctx, `SELECT (SELECT count(*) FROM plugin_configs WHERE tenant_id=$1) + (SELECT count(*) FROM plugin_secrets WHERE tenant_id=$1)`, tenantB).Scan(&remaining); err != nil || remaining != 0 {
		t.Fatalf("purged tenant keeps %d plugin rows: %v", remaining, err)
	}
	if config, err := store.Config(ctx, tenantA, "example"); err != nil || config != `{"greeting": "updated"}` {
		t.Fatalf("purge crossed tenants: %q, %v", config, err)
	}
}
