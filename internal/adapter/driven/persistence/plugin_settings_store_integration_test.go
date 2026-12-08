//go:build integration

package persistence

import (
	"bytes"
	"errors"
	"os"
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

func TestPluginInstanceSettingsAreSharedSealedAndApart(t *testing.T) {
	f := newPlatformStoreFixture(t)
	ctx := t.Context()
	app := journalPool(t, f, "rag_app")
	owner := journalPool(t, f, "rag")
	provision := journalPool(t, f, "rag_provisioner")
	const tenant = "93000000-0000-0000-0000-00000000000a"
	if _, err := NewTenancyStore(provision).EnsureTenant(ctx, journalActor, domain.Tenant{ID: tenant, Slug: "instance", Name: "Instance", Status: domain.StatusActive}, nil); err != nil {
		t.Fatal(err)
	}
	store, err := NewPluginSettingsStore(app, bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}

	if config, err := store.InstanceConfig(ctx, "billing"); err != nil || config != "{}" {
		t.Fatalf("default instance config = %q, %v", config, err)
	}
	for _, write := range []struct{ plugin, config string }{{"billing", `{"plan": "a"}`}, {"other", `{"plan": "o"}`}, {"billing", `{"plan": "b"}`}} {
		if err := store.SaveInstanceConfig(ctx, write.plugin, write.config); err != nil {
			t.Fatal(err)
		}
	}
	if config, err := store.InstanceConfig(ctx, "billing"); err != nil || config != `{"plan": "b"}` {
		t.Fatalf("instance config = %q, %v", config, err)
	}
	var invalid *domain.ValidationError
	if err := store.SaveInstanceConfig(ctx, "billing", `{"a": "`+strings.Repeat("x", maxPluginConfigSize)+`"}`); !errors.As(err, &invalid) {
		t.Fatalf("oversized instance config: %v", err)
	}
	if err := store.SaveInstanceConfig(ctx, "billing", `{"n": 1e200000}`); !errors.As(err, &invalid) {
		t.Fatalf("instance config with a number jsonb cannot store: %v", err)
	}
	if err := store.SaveConfig(ctx, tenant, "billing", `{"n": 1e200000}`); !errors.As(err, &invalid) {
		t.Fatalf("tenant config with a number jsonb cannot store: %v", err)
	}

	// The same plugin and key at tenant and instance level stay apart.
	if err := store.SetInstanceSecret(ctx, "billing", "token", "instance-value"); err != nil {
		t.Fatal(err)
	}
	if err := store.SetSecret(ctx, tenant, "billing", "token", "tenant-value"); err != nil {
		t.Fatal(err)
	}
	if value, found, err := store.InstanceSecret(ctx, "billing", "token"); err != nil || !found || value != "instance-value" {
		t.Fatalf("instance secret = %q %v %v", value, found, err)
	}
	if value, found, err := store.Secret(ctx, tenant, "billing", "token"); err != nil || !found || value != "tenant-value" {
		t.Fatalf("tenant secret = %q %v %v", value, found, err)
	}
	if _, found, err := store.InstanceSecret(ctx, "other", "token"); err != nil || found {
		t.Fatalf("another plugin's instance secret: found=%v err=%v", found, err)
	}

	// A sealed value moved to another plugin, key or level no longer opens.
	if _, err := owner.Exec(ctx, `INSERT INTO plugin_instance_secrets (plugin_name, key, sealed) SELECT 'other', 'token', sealed FROM plugin_instance_secrets WHERE plugin_name='billing' AND key='token'`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.InstanceSecret(ctx, "other", "token"); err == nil {
		t.Fatal("an instance secret copied to another plugin opened")
	}
	if _, err := owner.Exec(ctx, `UPDATE plugin_instance_secrets SET sealed=(SELECT sealed FROM plugin_secrets WHERE tenant_id=$1 AND plugin_name='billing' AND key='token') WHERE plugin_name='billing' AND key='token'`, tenant); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.InstanceSecret(ctx, "billing", "token"); err == nil {
		t.Fatal("a tenant secret opened as an instance secret")
	}
	if err := store.DeleteInstanceSecret(ctx, "billing", "token"); err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteInstanceSecret(ctx, "billing", "missing"); err != nil {
		t.Fatal(err)
	}
	if _, found, err := store.InstanceSecret(ctx, "billing", "token"); err != nil || found {
		t.Fatalf("deleted instance secret: found=%v err=%v", found, err)
	}

	disabled, err := NewPluginSettingsStore(app, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := disabled.InstanceSecret(ctx, "billing", "token"); !errors.Is(err, ErrSecretsDisabled) {
		t.Fatalf("instance secret without a key: %v", err)
	}
	if err := disabled.SetInstanceSecret(ctx, "billing", "token", "v"); !errors.Is(err, ErrSecretsDisabled) {
		t.Fatalf("instance secret write without a key: %v", err)
	}

	// The down migration refuses while instance settings remain.
	tx, err := owner.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	down, err := migrations.Files.ReadFile("000038_plugin_instance_settings.down.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, string(down)); err == nil || !strings.Contains(err.Error(), "plugin instance settings exist") {
		t.Fatalf("down migration with rows: %v", err)
	}
}

func TestPluginInstanceSettingsMigrationRoundTrip(t *testing.T) {
	databaseURL := os.Getenv("RAG_TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("RAG_TEST_DATABASE_URL is not set")
	}
	f := newPlatformStoreFixture(t)
	ctx := t.Context()
	engine, _, err := newMigrationEngine(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = engine.Close() })
	owner := journalPool(t, f, "rag")
	tables := func() int {
		var count int
		if err := owner.QueryRow(ctx, `SELECT count(*) FROM pg_tables WHERE schemaname='public' AND tablename IN ('plugin_instance_configs','plugin_instance_secrets')`).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	// Later migrations are rolled back first, so the round trip covers 000038.
	if version, _, err := engine.Version(); err != nil {
		t.Fatal(err)
	} else if version > 38 {
		if err := engine.Steps(38 - int(version)); err != nil {
			t.Fatalf("roll back to 000038: %v", err)
		}
	}
	for step, want := range []int{0, 2} {
		direction := -1
		if step == 1 {
			direction = 1
		}
		if err := engine.Steps(direction); err != nil {
			t.Fatalf("migration step %d: %v", direction, err)
		}
		if version, _, _ := engine.Version(); version != uint(37+step) {
			t.Fatalf("version = %d, want %d", version, 37+step)
		}
		if got := tables(); got != want {
			t.Fatalf("instance tables at %d = %d, want %d", 37+step, got, want)
		}
	}
	store, err := NewPluginSettingsStore(journalPool(t, f, "rag_app"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SaveInstanceConfig(ctx, "billing", `{"a": 1}`); err != nil {
		t.Fatalf("the application role cannot write after up, down, up: %v", err)
	}
}
