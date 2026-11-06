package persistence

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/golang-migrate/migrate/v4"
	migratepgx "github.com/golang-migrate/migrate/v4/database/pgx/v5"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"

	"github.com/kvitrvn/go-saas/internal/adapter/driven/persistence/migrations"
)

type MigrationAction string

const (
	MigrationUp      MigrationAction = "up"
	MigrationDown    MigrationAction = "down"
	MigrationDownAll MigrationAction = "down-all"
	MigrationVersion MigrationAction = "version"
)

type migrationEngine interface {
	Up() error
	Down() error
	Steps(n int) error
	Version() (version uint, dirty bool, err error)
	Close() (sourceErr error, databaseErr error)
}

func Migrate(ctx context.Context, databaseURL string, action MigrationAction) (string, error) {
	engine, db, err := newMigrationEngine(ctx, databaseURL)
	if err != nil {
		return "", err
	}
	defer db.Close()

	result, runErr := applyMigration(engine, action)
	sourceCloseErr, databaseCloseErr := engine.Close()
	return result, errors.Join(
		runErr,
		wrapCloseError("migration source", sourceCloseErr),
		wrapCloseError("migration database", databaseCloseErr),
	)
}

func newMigrationEngine(ctx context.Context, databaseURL string) (migrationEngine, *sql.DB, error) {
	source, err := iofs.New(migrations.Files, ".")
	if err != nil {
		return nil, nil, fmt.Errorf("open embedded migrations: %w", err)
	}

	config, err := pgx.ParseConfig(databaseURL)
	if err != nil {
		_ = source.Close()
		return nil, nil, fmt.Errorf("parse PostgreSQL configuration: %w", err)
	}
	db := stdlib.OpenDB(*config)
	if err := db.PingContext(ctx); err != nil {
		_ = source.Close()
		_ = db.Close()
		return nil, nil, fmt.Errorf("ping PostgreSQL: %w", err)
	}

	driver, err := migratepgx.WithInstance(db, &migratepgx.Config{})
	if err != nil {
		_ = source.Close()
		_ = db.Close()
		return nil, nil, fmt.Errorf("create migration database driver: %w", err)
	}
	engine, err := migrate.NewWithInstance("iofs", source, "pgx5", driver)
	if err != nil {
		_ = source.Close()
		_ = db.Close()
		return nil, nil, fmt.Errorf("create migrator: %w", err)
	}
	return engine, db, nil
}

func applyMigration(engine migrationEngine, action MigrationAction) (string, error) {
	switch action {
	case MigrationUp:
		if err := engine.Up(); err != nil && !errors.Is(err, migrate.ErrNoChange) {
			return "", fmt.Errorf("migrate up: %w", err)
		}
		return "migrations are up to date", nil
	case MigrationDown:
		err := engine.Steps(-1)
		if errors.Is(err, migrate.ErrNoChange) || errors.Is(err, migrate.ErrNilVersion) {
			return "no migration to roll back", nil
		}
		if err != nil {
			return "", fmt.Errorf("migrate down: %w", err)
		}
		return "rolled back one migration", nil
	case MigrationDownAll:
		if err := engine.Down(); err != nil && !errors.Is(err, migrate.ErrNoChange) {
			return "", fmt.Errorf("migrate down all: %w", err)
		}
		return "migrations are down", nil
	case MigrationVersion:
		version, dirty, err := engine.Version()
		if errors.Is(err, migrate.ErrNilVersion) {
			return "none", nil
		}
		if err != nil {
			return "", fmt.Errorf("read migration version: %w", err)
		}
		if dirty {
			return fmt.Sprintf("%d (dirty)", version), nil
		}
		return fmt.Sprintf("%d", version), nil
	default:
		return "", fmt.Errorf("unsupported migration action %q", action)
	}
}

func wrapCloseError(name string, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("close %s: %w", name, err)
}
