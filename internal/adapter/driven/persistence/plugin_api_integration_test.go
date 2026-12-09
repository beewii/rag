//go:build integration

package persistence

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/golang-migrate/migrate/v4"
	"github.com/jackc/pgx/v5"

	plugindomain "github.com/beewii/rag/internal/core/plugins/domain"
	"github.com/beewii/rag/internal/core/tenancy/domain"
	"github.com/beewii/rag/pkg/pluginsdk"
)

// pluginAPIColumns freezes the columns of plugin_api_v1: a change here is an
// incompatible change, which belongs in plugin_api_v2.
var pluginAPIColumns = []string{
	"domains.tenant_id uuid", "domains.hostname text", "domains.status text",
	"members.tenant_id uuid", "members.id uuid", "members.role text", "members.status text",
	"memberships.tenant_id uuid", "memberships.organization_id uuid", "memberships.member_id uuid", "memberships.role text", "memberships.status text",
	"organizations.tenant_id uuid", "organizations.id uuid", "organizations.slug text", "organizations.name text", "organizations.status text",
	"platform_domains.tenant_id uuid", "platform_domains.hostname text", "platform_domains.status text",
	"platform_tenants.id uuid", "platform_tenants.slug text", "platform_tenants.name text", "platform_tenants.status text",
	"team_memberships.tenant_id uuid", "team_memberships.organization_id uuid", "team_memberships.team_id uuid", "team_memberships.member_id uuid", "team_memberships.status text",
	"teams.tenant_id uuid", "teams.organization_id uuid", "teams.id uuid", "teams.slug text", "teams.name text", "teams.status text",
	"tenants.id uuid", "tenants.slug text", "tenants.name text", "tenants.status text",
}

// The tenant views and the column that names the tenant of a row.
var pluginAPITenantViews = map[string]string{
	"tenants": "id", "domains": "tenant_id", "organizations": "tenant_id", "members": "tenant_id",
	"memberships": "tenant_id", "teams": "tenant_id", "team_memberships": "tenant_id",
}

// pluginRole creates the login rag_plugin_<name> in group and the schema
// plugin_<name> it owns, as an operator does, and returns a connection as
// that login.
func pluginRole(t *testing.T, admin *sql.DB, databaseURL, name, group string) *sql.DB {
	t.Helper()
	login := "rag_plugin_" + name
	role, schema := pgx.Identifier{login}.Sanitize(), pgx.Identifier{"plugin_" + name}.Sanitize()
	drop := func() error {
		if _, err := admin.Exec(`DROP SCHEMA IF EXISTS ` + schema + ` CASCADE`); err != nil {
			return err
		}
		_, err := admin.Exec(`DROP ROLE IF EXISTS ` + role)
		return err
	}
	if err := drop(); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`CREATE ROLE ` + role + ` LOGIN PASSWORD '` + login + `' IN ROLE ` + group,
		`CREATE SCHEMA ` + schema + ` AUTHORIZATION ` + role,
	} {
		if _, err := admin.Exec(statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	t.Cleanup(func() {
		if err := drop(); err != nil {
			t.Errorf("drop plugin role %s: %v", login, err)
		}
	})
	db := openRoleDB(t, databaseURL, login, login)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// pluginAPIAdmin returns a connection that may create roles: the owner of the
// main cluster is a superuser, the restricted cluster has its bootstrap
// superuser.
func pluginAPIAdmin(t *testing.T, databaseURL string, restricted bool, owner *sql.DB) *sql.DB {
	t.Helper()
	if !restricted {
		return owner
	}
	admin := openRoleDB(t, databaseURL, "postgres", "postgres")
	t.Cleanup(func() { _ = admin.Close() })
	return admin
}

func queryStrings(t *testing.T, db *sql.DB, query string, args ...any) []string {
	t.Helper()
	rows, err := db.Query(query, args...)
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	defer rows.Close()
	var values []string
	for rows.Next() {
		var value string
		if err := rows.Scan(&value); err != nil {
			t.Fatal(err)
		}
		values = append(values, value)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	slices.Sort(values)
	return values
}

// assertServedTenants checks that every tenant view shows the rows of the
// tenants want, and only them.
func assertServedTenants(t *testing.T, db *sql.DB, label string, want ...string) {
	t.Helper()
	slices.Sort(want)
	for view, column := range pluginAPITenantViews {
		got := queryStrings(t, db, `SELECT DISTINCT `+column+`::text FROM plugin_api_v1.`+view)
		if !slices.Equal(got, want) {
			t.Fatalf("%s: plugin_api_v1.%s shows tenants %v, want %v", label, view, got, want)
		}
	}
}

func TestPluginAPIViewsServeThePluginTenantsOnly(t *testing.T) {
	for _, variable := range indexClusterVariables {
		t.Run(variable, func(t *testing.T) {
			databaseURL := os.Getenv(variable)
			if databaseURL == "" {
				t.Skip(variable + " is not set")
			}
			testPluginAPIViews(t, databaseURL, variable == "RAG_TEST_RESTRICTED_DATABASE_URL")
		})
	}
}

func testPluginAPIViews(t *testing.T, databaseURL string, restricted bool) {
	f := newPlatformStoreFixtureAt(t, databaseURL)
	ctx := t.Context()
	admin := pluginAPIAdmin(t, databaseURL, restricted, f.owner)
	t.Cleanup(func() { dropIndexSchemas(f.owner) })
	// The roles exist before the tenants, so the index schemas of the tenants
	// are created after them.
	reports := pluginRole(t, admin, databaseURL, "team-reports", "rag_plugin")
	audit := pluginRole(t, admin, databaseURL, "audit", "rag_plugin")
	billing := pluginRole(t, admin, databaseURL, "billing", "rag_plugin_platform")

	const (
		tenantA = "95000000-0000-0000-0000-00000000000a"
		tenantB = "95000000-0000-0000-0000-00000000000b"
		tenantC = "95000000-0000-0000-0000-00000000000c"
		member  = "95000000-0000-0000-0000-000000000011"
	)
	tenancy := NewTenancyStore(journalPool(t, f, "rag_provisioner"))
	for _, tenant := range []string{tenantA, tenantB, tenantC} {
		suffix := tenant[len(tenant)-1:]
		if _, err := tenancy.EnsureTenant(ctx, journalActor, domain.Tenant{ID: tenant, Slug: "views-" + suffix, Name: "Views " + suffix, Status: domain.StatusActive}, nil); err != nil {
			t.Fatal(err)
		}
		if _, err := tenancy.EnsureTenantDomain(ctx, journalActor, domain.TenantDomain{TenantID: tenant, Hostname: "views-" + suffix + ".example.test", Status: domain.StatusActive}, nil); err != nil {
			t.Fatal(err)
		}
		organization := "95000000-0000-0000-0001-00000000000" + suffix
		user := "95000000-0000-0000-0002-00000000000" + suffix
		ensureTenantFixture(t, f.owner, tenant, organization, user, "views-"+suffix, "member-"+suffix+"@example.test")
		if err := withTenantSQL(ctx, f.owner, tenant, `
			WITH team AS (
				INSERT INTO teams (tenant_id, organization_id, slug, name)
				SELECT tenant_id, id, 'team', 'Team' FROM organizations WHERE tenant_id = current_setting('app.tenant_id')::uuid
				RETURNING tenant_id, organization_id, id
			)
			INSERT INTO team_memberships (tenant_id, organization_id, team_id, user_id)
			SELECT team.tenant_id, team.organization_id, team.id, m.user_id
			FROM team JOIN organization_memberships m USING (tenant_id, organization_id)`); err != nil {
			t.Fatal(err)
		}
	}
	if got := queryStrings(t, f.owner, `SELECT nspname FROM pg_namespace WHERE nspname ~ '^idx_'`); len(got) < 3 {
		t.Fatalf("index schemas = %v, want one per tenant", got)
	}

	store := NewPluginActivationStore(journalPool(t, f, "rag_app"))
	platform := plugindomain.PlatformActor{PrincipalID: f.actor.ID}
	actor := func(tenant string) plugindomain.TenantActor {
		return plugindomain.TenantActor{TenantID: tenant, UserID: member}
	}

	assertServedTenants(t, reports, "nothing offered")
	if _, err := store.ReplaceOffer(ctx, platform, plugindomain.Offer{Plugin: "team-reports", TenantIDs: []string{tenantA, tenantB}}, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ReplaceOffer(ctx, platform, plugindomain.Offer{Plugin: "audit", AllTenants: true}, 0); err != nil {
		t.Fatal(err)
	}
	assertServedTenants(t, reports, "offered, not enabled")
	for _, step := range []struct {
		plugin, tenant string
	}{{"team-reports", tenantA}, {"audit", tenantB}, {"audit", tenantC}} {
		if _, err := store.Enable(ctx, actor(step.tenant), step.plugin); err != nil {
			t.Fatal(err)
		}
	}
	assertServedTenants(t, reports, "enabled in A, offered in B", tenantA)
	assertServedTenants(t, audit, "enabled in B and C", tenantB, tenantC)

	// A tenant context the plugin sets itself opens nothing, not even a
	// tenant it serves.
	conn, err := reports.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, tenant := range []string{tenantA, tenantB} {
		if _, err := conn.ExecContext(ctx, `SELECT set_config('app.tenant_id', $1, false)`, tenant); err != nil {
			t.Fatal(err)
		}
		var rows int
		if err := conn.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM plugin_api_v1.tenants) + (SELECT count(*) FROM plugin_api_v1.members) + (SELECT count(*) FROM plugin_api_v1.organizations)`).Scan(&rows); err != nil || rows != 0 {
			t.Fatalf("rows with app.tenant_id=%s: %d, %v", tenant, rows, err)
		}
	}
	if _, err := conn.ExecContext(ctx, `RESET app.tenant_id`); err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()

	// The platform views show every tenant to a platform plugin only.
	if got := queryStrings(t, billing, `SELECT id::text FROM plugin_api_v1.platform_tenants`); !slices.Equal(got, []string{tenantA, tenantB, tenantC}) {
		t.Fatalf("platform tenants = %v", got)
	}
	if got := queryStrings(t, billing, `SELECT DISTINCT tenant_id::text FROM plugin_api_v1.platform_domains`); !slices.Equal(got, []string{tenantA, tenantB, tenantC}) {
		t.Fatalf("platform domains = %v", got)
	}
	for _, refused := range []struct {
		db    *sql.DB
		query string
	}{
		{billing, `SELECT 1 FROM plugin_api_v1.tenants`},
		{billing, `SELECT 1 FROM plugin_api_v1.members`},
		{reports, `SELECT 1 FROM plugin_api_v1.platform_tenants`},
		{reports, `SELECT 1 FROM plugin_api_v1.platform_domains`},
		{reports, `INSERT INTO plugin_api_v1.tenants (id, slug, name) VALUES (gen_random_uuid(), 'x', 'x')`},
		{reports, `UPDATE plugin_api_v1.organizations SET name = 'x'`},
		{reports, `DELETE FROM plugin_api_v1.members`},
		{reports, `SELECT 1 FROM public.users`},
		{reports, `SELECT 1 FROM public.tenants`},
		{reports, `SELECT 1 FROM public.sources`},
		{reports, `SELECT 1 FROM public.collection_grants`},
		{reports, `SELECT 1 FROM public.plugin_activations`},
		{reports, `SELECT 1 FROM public.plugin_secrets`},
		{billing, `SELECT public.plugin_activated_tenants()`},
		{reports, `SELECT 1 FROM ` + indexSchemaName(tenantA) + `.passages`},
		{reports, `CREATE TABLE plugin_api_v1.probe (id int)`},
		{billing, `SELECT 1 FROM public.tenant_domains`},
	} {
		if _, err := refused.db.Exec(refused.query); !pgCode(err, "42501") {
			t.Fatalf("%s: err=%v, want 42501", refused.query, err)
		}
	}

	// No plugin role holds any right outside its own schema and the views,
	// on any relation, schema or owner-run function, including the index
	// schemas created after it.
	for _, login := range []string{"rag_plugin_team-reports", "rag_plugin_audit", "rag_plugin_billing"} {
		own := "plugin_" + strings.TrimPrefix(login, "rag_plugin_")
		if got := queryStrings(t, f.owner, `
			SELECT n.nspname || '.' || c.relname FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
			WHERE n.nspname NOT IN ('pg_catalog', 'information_schema', 'plugin_api_v1', $2)
			  AND n.nspname !~ '^pg_toast'
			  AND has_table_privilege($1, c.oid, 'SELECT,INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER')`, login, own); len(got) != 0 {
			t.Fatalf("%s holds rights on %v", login, got)
		}
		if got := queryStrings(t, f.owner, `
			SELECT nspname FROM pg_namespace
			WHERE nspname NOT IN ('pg_catalog', 'information_schema', 'public', 'plugin_api_v1', $2)
			  AND (has_schema_privilege($1, oid, 'USAGE') OR has_schema_privilege($1, oid, 'CREATE'))`, login, own); len(got) != 0 {
			t.Fatalf("%s may use schemas %v", login, got)
		}
		if got := queryStrings(t, f.owner, `
			SELECT p.oid::regprocedure::text FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace
			WHERE n.nspname = 'public' AND p.prosecdef AND has_function_privilege($1, p.oid, 'EXECUTE')
			  AND NOT ($1 <> 'rag_plugin_billing' AND p.proname = 'plugin_activated_tenants')`, login); len(got) != 0 {
			t.Fatalf("%s may run owner functions %v", login, got)
		}
	}

	// Each plugin migrates its own schema, and reaches no other.
	notes := fstest.MapFS{
		"001_notes.up.sql":   {Data: []byte(`CREATE TABLE notes (tenant_id uuid NOT NULL, body text NOT NULL)`)},
		"001_notes.down.sql": {Data: []byte(`DROP TABLE notes`)},
	}
	for _, plugin := range []struct {
		db     *sql.DB
		schema string
	}{{reports, "plugin_team-reports"}, {audit, "plugin_audit"}} {
		migrator, err := pluginsdk.NewMigrator(plugin.db, plugin.schema, notes)
		if err != nil {
			t.Fatal(err)
		}
		for range 2 {
			if err := migrator.Up(ctx); err != nil {
				t.Fatalf("migrate %s: %v", plugin.schema, err)
			}
		}
		if version, err := migrator.Version(ctx); err != nil || version != 1 {
			t.Fatalf("%s version = %d, %v", plugin.schema, version, err)
		}
		if _, err := plugin.db.Exec(`INSERT INTO "`+plugin.schema+`".notes VALUES ($1, 'kept')`, tenantA); err != nil {
			t.Fatal(err)
		}
	}
	if migrator, err := pluginsdk.NewMigrator(reports, "plugin_audit", notes); err != nil {
		t.Fatal(err)
	} else if err := migrator.Up(ctx); err == nil || !strings.Contains(err.Error(), "not owned") {
		t.Fatalf("migrate another plugin's schema: %v", err)
	}
	for _, query := range []string{
		`SELECT 1 FROM plugin_audit.notes`,
		`INSERT INTO plugin_audit.notes VALUES (gen_random_uuid(), 'x')`,
		`CREATE TABLE plugin_audit.probe (id int)`,
		`DROP SCHEMA plugin_audit CASCADE`,
	} {
		if _, err := reports.Exec(query); !pgCode(err, "42501") {
			t.Fatalf("%s: err=%v, want 42501", query, err)
		}
	}

	// A rollback of the host migration keeps the plugin data, and the views
	// come back with it.
	engine, engineDB, err := newMigrationEngine(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = engine.Close(); _ = engineDB.Close() })
	latest, _, err := engine.Version()
	if err != nil || latest < 41 {
		t.Fatalf("migration version = %d, %v", latest, err)
	}
	after := int(latest) - 40
	// A plugin view over plugin_api_v1 stops the rollback of 000041 before
	// anything is dropped, leaving version 40 dirty; the recovery of
	// docs/operations/upgrading.md restores version 41.
	if _, err := reports.Exec(`CREATE VIEW "plugin_team-reports".organization_names AS SELECT name FROM plugin_api_v1.organizations`); err != nil {
		t.Fatal(err)
	}
	if err := engine.Steps(-after); err == nil || !strings.Contains(err.Error(), "depend") {
		t.Fatalf("roll back under a dependent plugin view: %v", err)
	}
	if got := queryStrings(t, reports, `SELECT name FROM "plugin_team-reports".organization_names`); len(got) != 1 {
		t.Fatalf("plugin view after a refused rollback = %v", got)
	}
	recovered, err := f.owner.Exec(`UPDATE schema_migrations SET version = 41, dirty = false WHERE version = 40 AND dirty`)
	if err != nil {
		t.Fatal(err)
	}
	if rows, err := recovered.RowsAffected(); err != nil || rows != 1 {
		t.Fatalf("recovered versions = %d, %v", rows, err)
	}
	if _, err := reports.Exec(`DROP VIEW "plugin_team-reports".organization_names`); err != nil {
		t.Fatal(err)
	}
	if err := engine.Steps(-1); err != nil {
		t.Fatalf("roll back to 000040: %v", err)
	}
	if got := queryStrings(t, f.owner, `SELECT nspname FROM pg_namespace WHERE nspname = 'plugin_api_v1'`); len(got) != 0 {
		t.Fatalf("plugin_api_v1 survives its rollback")
	}
	if err := engine.Steps(after); err != nil {
		t.Fatalf("apply 000041 and later again: %v", err)
	}
	if got := queryStrings(t, reports, `SELECT body FROM "plugin_team-reports".notes`); !slices.Equal(got, []string{"kept"}) {
		t.Fatalf("plugin data after a rollback = %v", got)
	}
	assertServedTenants(t, reports, "after a rollback", tenantA)

	// Disabling, then withdrawing the offer, closes the tenant again.
	if _, err := store.Disable(ctx, actor(tenantA), "team-reports"); err != nil {
		t.Fatal(err)
	}
	assertServedTenants(t, reports, "disabled")
	if _, err := store.Enable(ctx, actor(tenantA), "team-reports"); err != nil {
		t.Fatal(err)
	}
	assertServedTenants(t, reports, "enabled again", tenantA)
	if _, err := store.ReplaceOffer(ctx, platform, plugindomain.Offer{Plugin: "team-reports", TenantIDs: []string{tenantB}}, 1); err != nil {
		t.Fatal(err)
	}
	assertServedTenants(t, reports, "offer withdrawn from A")
	assertServedTenants(t, audit, "the other plugin keeps its tenants", tenantB, tenantC)

	// Uninstalling one plugin drops its schema only.
	t.Setenv(pluginsdk.LifecycleEnv, pluginsdk.LifecycleUninstall)
	migrator, err := pluginsdk.NewMigrator(reports, "plugin_team-reports", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := migrator.DropSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if got := queryStrings(t, f.owner, `SELECT nspname FROM pg_namespace WHERE nspname LIKE 'plugin\_%'`); !slices.Equal(got, []string{"plugin_api_v1", "plugin_audit", "plugin_billing"}) {
		t.Fatalf("schemas after uninstall = %v", got)
	}
	if got := queryStrings(t, audit, `SELECT body FROM plugin_audit.notes`); !slices.Equal(got, []string{"kept"}) {
		t.Fatalf("other plugin data after uninstall = %v", got)
	}
}

func TestPluginAPIViewsAreFrozenBarriers(t *testing.T) {
	f := newPlatformStoreFixture(t)
	got := queryStrings(t, f.owner, `
		SELECT table_name || '.' || column_name || ' ' || data_type
		FROM information_schema.columns WHERE table_schema = 'plugin_api_v1'`)
	want := slices.Clone(pluginAPIColumns)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("plugin_api_v1 columns = %v, want %v", got, want)
	}
	// Column order is part of the contract too.
	order := queryStrings(t, f.owner, `
		SELECT table_name || ':' || string_agg(column_name, ',' ORDER BY ordinal_position)
		FROM information_schema.columns WHERE table_schema = 'plugin_api_v1' GROUP BY table_name`)
	var wantOrder []string
	byView := map[string][]string{}
	var views []string
	for _, column := range pluginAPIColumns {
		view, rest, _ := strings.Cut(column, ".")
		name, _, _ := strings.Cut(rest, " ")
		if byView[view] == nil {
			views = append(views, view)
		}
		byView[view] = append(byView[view], name)
	}
	for _, view := range views {
		wantOrder = append(wantOrder, view+":"+strings.Join(byView[view], ","))
	}
	slices.Sort(wantOrder)
	if !slices.Equal(order, wantOrder) {
		t.Fatalf("plugin_api_v1 column order = %v, want %v", order, wantOrder)
	}
	if got := queryStrings(t, f.owner, `
		SELECT c.relname FROM pg_class c
		WHERE c.relnamespace = 'plugin_api_v1'::regnamespace
		  AND (c.relkind <> 'v' OR NOT coalesce(c.reloptions, '{}') @> '{security_barrier=true}')`); len(got) != 0 {
		t.Fatalf("relations that are not security barrier views: %v", got)
	}
	for _, grant := range []struct {
		role  string
		views []string
	}{
		{"rag_plugin", []string{"domains", "members", "memberships", "organizations", "team_memberships", "teams", "tenants"}},
		{"rag_plugin_platform", []string{"platform_domains", "platform_tenants"}},
		{"rag_app", nil},
	} {
		got := queryStrings(t, f.owner, `
			SELECT c.relname FROM pg_class c
			WHERE c.relnamespace = 'plugin_api_v1'::regnamespace AND has_table_privilege($1, c.oid, 'SELECT')`, grant.role)
		if !slices.Equal(got, grant.views) {
			t.Fatalf("%s reads %v, want %v", grant.role, got, grant.views)
		}
		if got := queryStrings(t, f.owner, `
			SELECT c.relname FROM pg_class c
			WHERE c.relnamespace = 'plugin_api_v1'::regnamespace AND has_table_privilege($1, c.oid, 'INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER')`, grant.role); len(got) != 0 {
			t.Fatalf("%s may write %v", grant.role, got)
		}
	}
}

// The prerequisites of migration 000041 are checked on the restricted
// cluster, where the bootstrap superuser can change the group roles.
func TestPluginAPIMigrationRequiresSafeGroupRoles(t *testing.T) {
	databaseURL := os.Getenv("RAG_TEST_RESTRICTED_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("RAG_TEST_RESTRICTED_DATABASE_URL is not set")
	}
	ctx := context.Background()
	engine, owner, err := newMigrationEngine(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	admin := openRoleDB(t, databaseURL, "postgres", "postgres")
	restore := func() error {
		for _, statement := range []string{
			`DO $$ BEGIN IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'rag_plugin_renamed') THEN ALTER ROLE rag_plugin_renamed RENAME TO rag_plugin_platform; END IF; END $$`,
			`ALTER ROLE rag_plugin NOLOGIN NOSUPERUSER NOBYPASSRLS`,
			`ALTER ROLE rag_plugin_platform NOLOGIN NOSUPERUSER NOBYPASSRLS`,
			`UPDATE schema_migrations SET version=40, dirty=false WHERE dirty AND version=41`,
		} {
			if _, err := admin.Exec(statement); err != nil {
				return errors.New(statement + ": " + err.Error())
			}
		}
		return nil
	}
	if err := engine.Down(); err != nil && !errors.Is(err, migrate.ErrNoChange) && !errors.Is(err, migrate.ErrNilVersion) {
		t.Fatalf("clear database: %v", err)
	}
	t.Cleanup(func() {
		if err := restore(); err != nil {
			t.Errorf("restore prerequisites: %v", err)
		}
		if err := engine.Down(); err != nil && !errors.Is(err, migrate.ErrNoChange) && !errors.Is(err, migrate.ErrNilVersion) {
			t.Errorf("cleanup migrations: %v", err)
		}
		_, _ = engine.Close()
		_ = owner.Close()
		_ = admin.Close()
	})
	if err := engine.Steps(40); err != nil {
		t.Fatalf("migrate to 40: %v", err)
	}
	const want = "roles rag_plugin and rag_plugin_platform must exist as NOLOGIN NOSUPERUSER NOBYPASSRLS before migration 000041"
	for name, statement := range map[string]string{
		"missing group":       `ALTER ROLE rag_plugin_platform RENAME TO rag_plugin_renamed`,
		"group that logs in":  `ALTER ROLE rag_plugin LOGIN`,
		"group bypassing RLS": `ALTER ROLE rag_plugin_platform BYPASSRLS`,
		"superuser group":     `ALTER ROLE rag_plugin SUPERUSER`,
	} {
		if _, err := admin.Exec(statement); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if err := engine.Steps(1); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%s: migration error = %v, want %q", name, err, want)
		}
		if err := restore(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if err := engine.Steps(1); err != nil {
		t.Fatalf("migrate to 41 with safe groups: %v", err)
	}
}
