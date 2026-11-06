package persistence

import (
	"errors"
	"testing"

	"github.com/golang-migrate/migrate/v4"
)

type fakeMigrationEngine struct {
	upErr        error
	downErr      error
	stepsErr     error
	version      uint
	dirty        bool
	versionErr   error
	upCalls      int
	downCalls    int
	stepsCalls   []int
	versionCalls int
}

func (f *fakeMigrationEngine) Up() error {
	f.upCalls++
	return f.upErr
}

func (f *fakeMigrationEngine) Down() error {
	f.downCalls++
	return f.downErr
}

func (f *fakeMigrationEngine) Steps(n int) error {
	f.stepsCalls = append(f.stepsCalls, n)
	return f.stepsErr
}

func (f *fakeMigrationEngine) Version() (uint, bool, error) {
	f.versionCalls++
	return f.version, f.dirty, f.versionErr
}

func (*fakeMigrationEngine) Close() (error, error) { return nil, nil }

func TestApplyMigration(t *testing.T) {
	tests := []struct {
		name   string
		action MigrationAction
		engine *fakeMigrationEngine
		want   string
	}{
		{name: "up", action: MigrationUp, engine: &fakeMigrationEngine{}, want: "migrations are up to date"},
		{name: "up no change", action: MigrationUp, engine: &fakeMigrationEngine{upErr: migrate.ErrNoChange}, want: "migrations are up to date"},
		{name: "down", action: MigrationDown, engine: &fakeMigrationEngine{}, want: "rolled back one migration"},
		{name: "down nothing applied", action: MigrationDown, engine: &fakeMigrationEngine{stepsErr: migrate.ErrNilVersion}, want: "no migration to roll back"},
		{name: "down all", action: MigrationDownAll, engine: &fakeMigrationEngine{}, want: "migrations are down"},
		{name: "version", action: MigrationVersion, engine: &fakeMigrationEngine{version: 12}, want: "12"},
		{name: "dirty version", action: MigrationVersion, engine: &fakeMigrationEngine{version: 12, dirty: true}, want: "12 (dirty)"},
		{name: "no version", action: MigrationVersion, engine: &fakeMigrationEngine{versionErr: migrate.ErrNilVersion}, want: "none"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := applyMigration(tt.engine, tt.action)
			if err != nil {
				t.Fatalf("applyMigration() error = %v", err)
			}
			if got != tt.want {
				t.Errorf("applyMigration() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestApplyMigrationDownRollsBackOneStep(t *testing.T) {
	engine := &fakeMigrationEngine{}
	if _, err := applyMigration(engine, MigrationDown); err != nil {
		t.Fatalf("applyMigration() error = %v", err)
	}
	if len(engine.stepsCalls) != 1 || engine.stepsCalls[0] != -1 {
		t.Errorf("Steps calls = %v, want [-1]", engine.stepsCalls)
	}
	if engine.downCalls != 0 {
		t.Errorf("Down calls = %d, want 0", engine.downCalls)
	}
}

func TestApplyMigrationReturnsErrors(t *testing.T) {
	sentinel := errors.New("database unavailable")
	_, err := applyMigration(&fakeMigrationEngine{upErr: sentinel}, MigrationUp)
	if !errors.Is(err, sentinel) {
		t.Fatalf("applyMigration() error = %v, want wrapped sentinel", err)
	}
}
