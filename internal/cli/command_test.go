package cli

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"reflect"
	"strings"
	"testing"

	"github.com/kvitrvn/go-saas/internal/adapter/driven/persistence"
	"github.com/kvitrvn/go-saas/internal/config"
)

func TestVersionCommand(t *testing.T) {
	var output bytes.Buffer
	command := New(Options{
		Build: BuildInfo{Version: "v1.2.3", Commit: "abc123", Date: "2026-07-28"},
		Out:   &output,
		Err:   io.Discard,
	})
	command.SetArgs([]string{"version"})

	if err := command.Execute(); err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if got := output.String(); got != "go-saas v1.2.3 (commit abc123, built 2026-07-28)\n" {
		t.Errorf("output = %q", got)
	}
}

func TestServeCommandLoadsConfig(t *testing.T) {
	var served bool
	want := config.Config{Environment: config.Development}
	command := New(Options{
		Out: io.Discard,
		Err: io.Discard,
		LoadConfig: func() (config.Config, error) {
			return want, nil
		},
		Migrate: func(context.Context, string, persistence.MigrationAction) (string, error) {
			return "no-op", nil
		},
		Serve: func(_ context.Context, got config.Config, _ *slog.Logger) error {
			served = true
			if !reflect.DeepEqual(got, want) {
				t.Errorf("config = %+v, want %+v", got, want)
			}
			return nil
		},
	})
	command.SetArgs([]string{"serve"})

	if err := command.Execute(); err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if !served {
		t.Fatal("serve function was not called")
	}
}

func TestServeCommandAutoMigrates(t *testing.T) {
	var migrateCalls, serveCalls int
	var gotAction persistence.MigrationAction
	var gotURL string
	command := New(Options{
		Out: io.Discard,
		Err: io.Discard,
		LoadConfig: func() (config.Config, error) {
			return config.Config{Environment: config.Development, Automigrate: true, DatabaseMigrationURL: "postgres://example/app"}, nil
		},
		Migrate: func(_ context.Context, databaseURL string, action persistence.MigrationAction) (string, error) {
			migrateCalls++
			gotURL = databaseURL
			gotAction = action
			return "migrations are up to date", nil
		},
		Serve: func(context.Context, config.Config, *slog.Logger) error {
			serveCalls++
			return nil
		},
	})
	command.SetArgs([]string{"serve"})

	if err := command.Execute(); err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if migrateCalls != 1 {
		t.Errorf("Migrate calls = %d, want 1", migrateCalls)
	}
	if gotAction != persistence.MigrationUp {
		t.Errorf("Migrate action = %q, want %q", gotAction, persistence.MigrationUp)
	}
	if gotURL != "postgres://example/app" {
		t.Errorf("Migrate database URL = %q", gotURL)
	}
	if serveCalls != 1 {
		t.Errorf("Serve calls = %d, want 1", serveCalls)
	}
}

func TestServeCommandSkipsAutoMigrateWhenDisabled(t *testing.T) {
	var migrateCalls, serveCalls int
	command := New(Options{
		Out: io.Discard,
		Err: io.Discard,
		LoadConfig: func() (config.Config, error) {
			return config.Config{Environment: config.Development, Automigrate: false}, nil
		},
		Migrate: func(context.Context, string, persistence.MigrationAction) (string, error) {
			migrateCalls++
			return "", nil
		},
		Serve: func(context.Context, config.Config, *slog.Logger) error {
			serveCalls++
			return nil
		},
	})
	command.SetArgs([]string{"serve"})

	if err := command.Execute(); err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if migrateCalls != 0 {
		t.Errorf("Migrate calls = %d, want 0", migrateCalls)
	}
	if serveCalls != 1 {
		t.Errorf("Serve calls = %d, want 1", serveCalls)
	}
}

func TestServeCommandAutoMigrateFailure(t *testing.T) {
	sentinel := errors.New("database unavailable")
	command := New(Options{
		Out: io.Discard,
		Err: io.Discard,
		LoadConfig: func() (config.Config, error) {
			return config.Config{Environment: config.Development, Automigrate: true}, nil
		},
		Migrate: func(context.Context, string, persistence.MigrationAction) (string, error) {
			return "", sentinel
		},
		Serve: func(context.Context, config.Config, *slog.Logger) error {
			t.Fatal("Serve must not be called when auto-migrate fails")
			return nil
		},
	})
	command.SetArgs([]string{"serve"})

	err := command.Execute()
	if err == nil {
		t.Fatal("Execute() error = nil, want wrapped sentinel")
	}
	if !errors.Is(err, sentinel) {
		t.Errorf("Execute() error = %v, want wrapped sentinel", err)
	}
}

func TestMigrateCommands(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want persistence.MigrationAction
	}{
		{name: "up", args: []string{"migrate", "up"}, want: persistence.MigrationUp},
		{name: "down", args: []string{"migrate", "down"}, want: persistence.MigrationDown},
		{name: "down all", args: []string{"migrate", "down", "--all"}, want: persistence.MigrationDownAll},
		{name: "version", args: []string{"migrate", "version"}, want: persistence.MigrationVersion},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var output bytes.Buffer
			command := New(Options{
				Out: &output,
				Err: io.Discard,
				LoadConfig: func() (config.Config, error) {
					return config.Config{DatabaseMigrationURL: "postgres://example/app"}, nil
				},
				Migrate: func(_ context.Context, databaseURL string, got persistence.MigrationAction) (string, error) {
					if databaseURL != "postgres://example/app" {
						t.Errorf("database URL = %q", databaseURL)
					}
					if got != tt.want {
						t.Errorf("action = %q, want %q", got, tt.want)
					}
					return "done", nil
				},
			})
			command.SetArgs(tt.args)

			if err := command.Execute(); err != nil {
				t.Fatalf("Execute() error = %v", err)
			}
			if strings.TrimSpace(output.String()) != "done" {
				t.Errorf("output = %q", output.String())
			}
		})
	}
}

func TestUnknownCommandReturnsError(t *testing.T) {
	command := New(Options{Out: io.Discard, Err: io.Discard})
	command.SetArgs([]string{"unknown"})
	if err := command.Execute(); err == nil {
		t.Fatal("Execute() error = nil, want unknown command error")
	}
}

func TestProvisionEnsureUsesInjectedUseCaseAndOmitsPersonalFields(t *testing.T) {
	var output bytes.Buffer
	var got ProvisionRequest
	command := New(Options{
		Out:        &output,
		Err:        io.Discard,
		LoadConfig: func() (config.Config, error) { return config.Config{}, nil },
		Provision: func(_ context.Context, _ config.Config, request ProvisionRequest) (ProvisionSummary, error) {
			got = request
			return ProvisionSummary{TenantID: request.TenantID, TenantSlug: request.TenantSlug, Domain: request.Domain, OrganizationID: request.OrganizationID, OrganizationSlug: request.OrganizationSlug, MemberID: request.MemberID}, nil
		},
	})
	command.SetArgs([]string{"provision", "ensure", "--tenant-id", "00000000-0000-0000-0000-000000000101", "--tenant-slug", "demo", "--tenant-name", "Demo", "--domain", "demo.localhost", "--organization-id", "00000000-0000-0000-0000-000000000102", "--organization-slug", "main", "--organization-name", "Main", "--member-id", "00000000-0000-0000-0000-000000000103", "--member-email", "ada@example.com", "--member-display-name", "Ada"})
	if err := command.Execute(); err != nil {
		t.Fatal(err)
	}
	if got.MemberEmail != "ada@example.com" {
		t.Fatalf("request=%+v", got)
	}
	// Nothing else can appoint the first owner, so the initial member is one
	// unless the operator asks otherwise. Without it the tenant console has no
	// reachable route, which would leave local development unable to use it.
	if got.MemberTenantRole != "owner" || got.MemberOrganizationRole != "owner" {
		t.Fatalf("default roles tenant=%q organization=%q", got.MemberTenantRole, got.MemberOrganizationRole)
	}
	if strings.Contains(output.String(), "ada@example.com") || strings.Contains(output.String(), "Ada") {
		t.Fatalf("personal data leaked in summary: %q", output.String())
	}
}

func TestProvisionEnsureRequiresCompleteOptionalMember(t *testing.T) {
	command := New(Options{Out: io.Discard, Err: io.Discard, LoadConfig: func() (config.Config, error) { return config.Config{}, nil }, Provision: func(context.Context, config.Config, ProvisionRequest) (ProvisionSummary, error) {
		t.Fatal("provision called")
		return ProvisionSummary{}, nil
	}})
	command.SetArgs([]string{"provision", "ensure", "--tenant-id", "00000000-0000-0000-0000-000000000101", "--tenant-slug", "demo", "--tenant-name", "Demo", "--domain", "demo.localhost", "--organization-id", "00000000-0000-0000-0000-000000000102", "--organization-slug", "main", "--organization-name", "Main", "--member-email", "ada@example.com"})
	if err := command.Execute(); err == nil || !strings.Contains(err.Error(), "supplied together") {
		t.Fatalf("error=%v", err)
	}
}
