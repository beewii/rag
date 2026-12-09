// SPDX-License-Identifier: Apache-2.0

package pluginsdk

import (
	"context"
	"strings"
	"testing"
	"testing/fstest"
)

func migrations(names ...string) fstest.MapFS {
	files := fstest.MapFS{}
	for _, name := range names {
		files[name] = &fstest.MapFile{Data: []byte("SELECT 1; -- " + name)}
	}
	return files
}

func TestNewMigratorReadsNumberedPairs(t *testing.T) {
	migrator, err := NewMigrator(nil, "plugin_billing", migrations("002_b.up.sql", "001_a.up.sql", "002_b.down.sql", "001_a.down.sql"))
	if err != nil {
		t.Fatal(err)
	}
	if len(migrator.up) != 2 || !strings.HasSuffix(migrator.up[0], "001_a.up.sql") || !strings.HasSuffix(migrator.down[1], "002_b.down.sql") {
		t.Fatalf("migrations = %q / %q", migrator.up, migrator.down)
	}
	if empty, err := NewMigrator(nil, "plugin_billing", fstest.MapFS{}); err != nil || len(empty.up) != 0 {
		t.Fatalf("no migration = %v, %v", empty, err)
	}
}

func TestNewMigratorRefusesInconsistentMigrations(t *testing.T) {
	for name, files := range map[string]fstest.MapFS{
		"missing down": migrations("001_a.up.sql"),
		"missing up":   migrations("001_a.down.sql"),
		"gap":          migrations("001_a.up.sql", "001_a.down.sql", "003_c.up.sql", "003_c.down.sql"),
		"zero":         migrations("000_a.up.sql", "000_a.down.sql"),
		"duplicate":    migrations("001_a.up.sql", "001_a.down.sql", "1_b.up.sql"),
		"bad name":     migrations("001_a.up.sql", "001_a.down.sql", "notes.txt"),
		"upper case":   migrations("001_A.up.sql", "001_A.down.sql"),
		"other suffix": migrations("001_a.sql"),
	} {
		if _, err := NewMigrator(nil, "plugin_billing", files); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestNewMigratorRefusesASchemaThatIsNotAnIdentifier(t *testing.T) {
	for _, schema := range []string{"", "Plugin", "-plugin", `plugin"x`, "1plugin", "plugin billing", "plugin.x", strings.Repeat("a", 64)} {
		if _, err := NewMigrator(nil, schema, fstest.MapFS{}); err == nil {
			t.Errorf("schema %q accepted", schema)
		}
	}
}

func TestNewMigratorAcceptsThePluginSchemaNames(t *testing.T) {
	for _, schema := range []string{"plugin_billing", "plugin_my-plugin", "_private", "plugin_" + strings.Repeat("a", 56)} {
		if _, err := NewMigrator(nil, schema, fstest.MapFS{}); err != nil {
			t.Errorf("schema %q refused: %v", schema, err)
		}
	}
}

// On an uninstall start, the files are not read and Up reaches no database,
// so neither a broken file nor a failing migration stops the plugin that
// must clean up.
func TestUpDoesNothingOnAnUninstallStart(t *testing.T) {
	t.Setenv(LifecycleEnv, LifecycleUninstall)
	if _, err := NewMigrator(nil, "Plugin", fstest.MapFS{}); err == nil {
		t.Fatal("an invalid schema accepted on an uninstall start")
	}
	migrator, err := NewMigrator(nil, "plugin_billing", migrations("001_a.up.sql", "003_c.up.sql"))
	if err != nil {
		t.Fatal(err)
	}
	if !Uninstalling() {
		t.Fatal("Uninstalling() = false")
	}
	if err := migrator.Up(context.Background()); err != nil {
		t.Fatalf("Up on an uninstall start = %v", err)
	}
}
