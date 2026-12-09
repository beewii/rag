// SPDX-License-Identifier: Apache-2.0

package pluginsdk

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"regexp"
	"slices"
	"strconv"
)

// LifecycleEnv names the variable the host sets on a plugin it starts for a
// lifecycle operation rather than to serve: LifecycleUninstall when it starts
// the plugin to call OnUninstall. Frozen per protocol version.
const LifecycleEnv = "PLUGIN_LIFECYCLE"

// LifecycleUninstall is the value of LifecycleEnv on an uninstall start.
const LifecycleUninstall = "uninstall"

// Uninstalling reports whether the host started the plugin to uninstall it.
func Uninstalling() bool { return os.Getenv(LifecycleEnv) == LifecycleUninstall }

var (
	// A schema name of lower-case letters, digits, underscores and hyphens,
	// such as plugin_my-plugin, within the 63 bytes of an identifier; every
	// statement quotes it.
	schemaName    = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,62}$`)
	migrationName = regexp.MustCompile(`^([0-9]+)_[a-z0-9_]+\.(up|down)\.sql$`)
)

// Migrator applies the migrations of a plugin to its own PostgreSQL schema,
// through a database/sql connection the plugin opens with its own role and
// driver. The migrations are the files NNN_name.up.sql and NNN_name.down.sql
// at the root of an fs.FS, usually an embed.FS, numbered from 1 without a
// gap. The applied version is kept in the table schema_migrations of the
// schema, which the role must own.
type Migrator struct {
	db     *sql.DB
	schema string
	up     []string
	down   []string
}

// NewMigrator reads and checks the migrations of files for schema. On an
// uninstall start it checks the schema name only: a plugin whose migration
// files are broken can still drop its schema.
func NewMigrator(db *sql.DB, schema string, files fs.FS) (*Migrator, error) {
	if !schemaName.MatchString(schema) {
		return nil, fmt.Errorf("schema %q is not a lower-case identifier of at most 63 characters", schema)
	}
	if Uninstalling() {
		return &Migrator{db: db, schema: schema}, nil
	}
	entries, err := fs.ReadDir(files, ".")
	if err != nil {
		return nil, fmt.Errorf("read migrations: %w", err)
	}
	found := map[int]map[string]string{}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		match := migrationName.FindStringSubmatch(entry.Name())
		if match == nil {
			return nil, fmt.Errorf("migration file %q is not NNN_name.up.sql or NNN_name.down.sql", entry.Name())
		}
		version, err := strconv.Atoi(match[1])
		if err != nil || version < 1 {
			return nil, fmt.Errorf("migration file %q has no positive version", entry.Name())
		}
		if found[version] == nil {
			found[version] = map[string]string{}
		}
		if _, twice := found[version][match[2]]; twice {
			return nil, fmt.Errorf("migration version %d has two %s files", version, match[2])
		}
		content, err := fs.ReadFile(files, entry.Name())
		if err != nil {
			return nil, fmt.Errorf("read migration %q: %w", entry.Name(), err)
		}
		found[version][match[2]] = string(content)
	}
	migrator := &Migrator{db: db, schema: schema}
	versions := make([]int, 0, len(found))
	for version := range found {
		versions = append(versions, version)
	}
	slices.Sort(versions)
	for index, version := range versions {
		if version != index+1 {
			return nil, fmt.Errorf("migration version %d is missing", index+1)
		}
		up, hasUp := found[version]["up"]
		down, hasDown := found[version]["down"]
		if !hasUp || !hasDown {
			return nil, fmt.Errorf("migration version %d needs both an up and a down file", version)
		}
		migrator.up, migrator.down = append(migrator.up, up), append(migrator.down, down)
	}
	return migrator, nil
}

// Up applies every pending migration in one transaction, so a failure leaves
// the schema at its previous version, and concurrent starts take turns. It
// does nothing on an uninstall start, so a plugin whose migration fails can
// still be uninstalled.
func (m *Migrator) Up(ctx context.Context) error {
	if Uninstalling() {
		return nil
	}
	return m.step(ctx, func(ctx context.Context, tx *sql.Tx, version int) (int, error) {
		for ; version < len(m.up); version++ {
			if _, err := tx.ExecContext(ctx, m.up[version]); err != nil {
				return version, fmt.Errorf("apply migration %d: %w", version+1, err)
			}
		}
		return version, nil
	})
}

// Down reverts the last applied migration, if any.
func (m *Migrator) Down(ctx context.Context) error {
	return m.step(ctx, func(ctx context.Context, tx *sql.Tx, version int) (int, error) {
		if version == 0 {
			return 0, nil
		}
		if _, err := tx.ExecContext(ctx, m.down[version-1]); err != nil {
			return version, fmt.Errorf("revert migration %d: %w", version, err)
		}
		return version - 1, nil
	})
}

// Version returns the applied version, 0 before the first migration. It
// only reads, without a lock.
func (m *Migrator) Version(ctx context.Context) (int, error) {
	var exists bool
	if err := m.db.QueryRowContext(ctx, `SELECT to_regclass($1) IS NOT NULL`, `"`+m.schema+`".schema_migrations`).Scan(&exists); err != nil {
		return 0, fmt.Errorf("read the version of %s: %w", m.schema, err)
	}
	if !exists {
		return 0, nil
	}
	var version int
	err := m.db.QueryRowContext(ctx, `SELECT version FROM "`+m.schema+`".schema_migrations`).Scan(&version)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("read the version of %s: %w", m.schema, err)
	}
	return version, nil
}

// DropSchema drops the schema and everything in it, for OnUninstall. It is
// irreversible, and does nothing when the schema is already gone.
func (m *Migrator) DropSchema(ctx context.Context) error {
	if _, err := m.db.ExecContext(ctx, `DROP SCHEMA IF EXISTS "`+m.schema+`" CASCADE`); err != nil {
		return fmt.Errorf("drop schema %s: %w", m.schema, err)
	}
	return nil
}

// step runs change from the applied version under a lock of the schema, and
// records the version it returns.
func (m *Migrator) step(ctx context.Context, change func(context.Context, *sql.Tx, int) (int, error)) error {
	tx, err := m.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin migration: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "plugin-migrations:"+m.schema); err != nil {
		return fmt.Errorf("lock schema %s: %w", m.schema, err)
	}
	var owned bool
	err = tx.QueryRowContext(ctx, `SELECT pg_get_userbyid(nspowner) = current_user FROM pg_namespace WHERE nspname = $1`, m.schema).Scan(&owned)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return fmt.Errorf("schema %s does not exist: the operator provisions it", m.schema)
	case err != nil:
		return fmt.Errorf("read schema %s: %w", m.schema, err)
	case !owned:
		return fmt.Errorf("schema %s is not owned by the plugin's role", m.schema)
	}
	// Unqualified names in the migrations resolve in the schema, whatever
	// the connection's search path.
	if _, err := tx.ExecContext(ctx, `SET LOCAL search_path TO "`+m.schema+`"`); err != nil {
		return fmt.Errorf("set the search path: %w", err)
	}
	table := `"` + m.schema + `".schema_migrations`
	if _, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS `+table+` (version integer NOT NULL)`); err != nil {
		return fmt.Errorf("create %s: %w", table, err)
	}
	var version int
	err = tx.QueryRowContext(ctx, `SELECT version FROM `+table).Scan(&version)
	recorded := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("read %s: %w", table, err)
	}
	if version > len(m.up) {
		return fmt.Errorf("schema %s is at version %d, after the last migration %d this plugin has", m.schema, version, len(m.up))
	}
	next, err := change(ctx, tx, version)
	if err != nil {
		return err
	}
	if !recorded || next != version {
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+table); err != nil {
			return fmt.Errorf("record version: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO `+table+` (version) VALUES ($1)`, next); err != nil {
			return fmt.Errorf("record version: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit migration: %w", err)
	}
	return nil
}
