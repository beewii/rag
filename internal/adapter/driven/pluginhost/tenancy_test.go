package pluginhost

import (
	"context"
	"errors"
	"log/slog"
	"regexp"
	"sync"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	platformdomain "github.com/beewii/rag/internal/core/platform/domain"
	"github.com/beewii/rag/pkg/pluginsdk"
	"github.com/beewii/rag/pkg/pluginsdk/pluginv1"
)

// fakeTenancy records each command with its actor.
type fakeTenancy struct {
	mu     sync.Mutex
	calls  []string
	actors []platformdomain.Actor
	err    error
	create platformdomain.CreateTenant
	status platformdomain.Status
	limit  uint32
}

func (f *fakeTenancy) record(call string, actor platformdomain.Actor) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, call)
	f.actors = append(f.actors, actor)
}

func (f *fakeTenancy) CreateTenant(_ context.Context, actor platformdomain.Actor, input platformdomain.CreateTenant) (platformdomain.Tenant, error) {
	f.record("CreateTenant", actor)
	f.create = input
	return platformdomain.Tenant{ID: testTenant}, f.err
}

func (f *fakeTenancy) SetTenantStatus(_ context.Context, actor platformdomain.Actor, tenantID string, value platformdomain.Status) error {
	f.record("SetTenantStatus:"+tenantID, actor)
	f.status = value
	return f.err
}

func (f *fakeTenancy) ScheduleTenantDeletion(_ context.Context, actor platformdomain.Actor, tenantID string) error {
	f.record("ScheduleTenantDeletion:"+tenantID, actor)
	return f.err
}

func (f *fakeTenancy) CancelTenantDeletion(_ context.Context, actor platformdomain.Actor, tenantID string) error {
	f.record("CancelTenantDeletion:"+tenantID, actor)
	return f.err
}

func (f *fakeTenancy) SetTenantLimits(_ context.Context, actor platformdomain.Actor, tenantID string, limit uint32) error {
	f.record("SetTenantLimits:"+tenantID, actor)
	f.mu.Lock()
	f.limit = limit
	f.mu.Unlock()
	return f.err
}

func localOwnership() map[string]string {
	ownership := map[string]string{}
	for _, resource := range bootstrapResources {
		ownership[resource] = "local"
	}
	return ownership
}

func allCommands() map[string]bool {
	commands := map[string]bool{}
	for command := range tenancyCommands {
		commands[command] = true
	}
	return commands
}

// commandCalls calls each tenancy command once, by name.
func commandCalls(client pluginv1.HostClient) map[string]func(context.Context) error {
	return map[string]func(context.Context) error{
		pluginsdk.CommandCreateTenant: func(ctx context.Context) error {
			_, err := client.CreateTenant(ctx, &pluginv1.CreateTenantRequest{Slug: "acme", Name: "Acme", Domain: "acme.example.com", OwnerEmail: "owner@acme.example.com"})
			return err
		},
		pluginsdk.CommandSetTenantStatus: func(ctx context.Context) error {
			_, err := client.SetTenantStatus(ctx, &pluginv1.SetTenantStatusRequest{TenantId: testTenant, Status: pluginsdk.TenantSuspended})
			return err
		},
		pluginsdk.CommandScheduleTenantDeletion: func(ctx context.Context) error {
			_, err := client.ScheduleTenantDeletion(ctx, &pluginv1.ScheduleTenantDeletionRequest{TenantId: testTenant})
			return err
		},
		pluginsdk.CommandCancelTenantDeletion: func(ctx context.Context) error {
			_, err := client.CancelTenantDeletion(ctx, &pluginv1.CancelTenantDeletionRequest{TenantId: testTenant})
			return err
		},
		pluginsdk.CommandSetTenantLimits: func(ctx context.Context) error {
			_, err := client.SetTenantLimits(ctx, &pluginv1.SetTenantLimitsRequest{TenantId: testTenant, MaxActiveMembers: 25})
			return err
		},
	}
}

var hexRequestID = regexp.MustCompile(`^[0-9a-f]{32}$`)

// Each declared command reaches the tenancy service once, as the plugin the
// connection belongs to, with a fresh request ID and the request's values.
func TestHostServerRunsEachDeclaredTenancyCommand(t *testing.T) {
	want := map[string]string{
		pluginsdk.CommandCreateTenant:           "CreateTenant",
		pluginsdk.CommandSetTenantStatus:        "SetTenantStatus:" + testTenant,
		pluginsdk.CommandScheduleTenantDeletion: "ScheduleTenantDeletion:" + testTenant,
		pluginsdk.CommandCancelTenantDeletion:   "CancelTenantDeletion:" + testTenant,
		pluginsdk.CommandSetTenantLimits:        "SetTenantLimits:" + testTenant,
	}
	for command := range want {
		t.Run(command, func(t *testing.T) {
			tenancy := &fakeTenancy{}
			client := dialHost(t, &hostServer{plugin: "billing", scope: pluginsdk.ScopePlatform, commands: map[string]bool{command: true}, tenancy: tenancy, ownership: localOwnership(), logger: slog.New(slog.DiscardHandler)})
			if err := commandCalls(client)[command](t.Context()); err != nil {
				t.Fatal(err)
			}
			if len(tenancy.calls) != 1 || tenancy.calls[0] != want[command] {
				t.Fatalf("calls = %v", tenancy.calls)
			}
			actor := tenancy.actors[0]
			if actor.URI != "urn:rag:actor:plugin:billing" || actor.PrincipalID != "" || !hexRequestID.MatchString(actor.RequestID) {
				t.Fatalf("actor = %+v", actor)
			}
			if err := platformdomain.Authorize(actor); err != nil {
				t.Fatalf("actor refused by the platform: %v", err)
			}
		})
	}
	tenancy := &fakeTenancy{}
	client := dialHost(t, &hostServer{plugin: "billing", scope: pluginsdk.ScopePlatform, commands: allCommands(), tenancy: tenancy, ownership: localOwnership(), logger: slog.New(slog.DiscardHandler)})
	for _, call := range commandCalls(client) {
		if err := call(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if tenancy.create != (platformdomain.CreateTenant{Slug: "acme", Name: "Acme", Domain: "acme.example.com", OwnerEmail: "owner@acme.example.com"}) || tenancy.status != platformdomain.StatusSuspended || tenancy.limit != 25 {
		t.Fatalf("create = %+v, status = %q, limit = %d", tenancy.create, tenancy.status, tenancy.limit)
	}
	seen := map[string]bool{}
	for _, actor := range tenancy.actors {
		if seen[actor.RequestID] {
			t.Fatalf("request ID %s reused", actor.RequestID)
		}
		seen[actor.RequestID] = true
	}
}

// A command is refused before the tenancy service sees it: for a tenant
// plugin, for a command the plugin did not declare, and while the control
// plane owns a resource it writes, every bootstrap resource for CreateTenant.
func TestHostServerRefusesTenancyCommands(t *testing.T) {
	controlPlane := func(resources ...string) map[string]string {
		ownership := localOwnership()
		for _, resource := range resources {
			ownership[resource] = "control_plane"
		}
		return ownership
	}
	for name, test := range map[string]struct {
		scope     pluginsdk.Scope
		commands  map[string]bool
		ownership map[string]string
		code      codes.Code
		only      string
	}{
		"tenant plugin":            {pluginsdk.ScopeTenant, allCommands(), localOwnership(), codes.PermissionDenied, ""},
		"undeclared command":       {pluginsdk.ScopePlatform, map[string]bool{}, localOwnership(), codes.PermissionDenied, ""},
		"other command declared":   {pluginsdk.ScopePlatform, map[string]bool{pluginsdk.CommandSetTenantLimits: true}, localOwnership(), codes.PermissionDenied, pluginsdk.CommandCreateTenant},
		"managed tenants":          {pluginsdk.ScopePlatform, allCommands(), controlPlane(bootstrapResources...), codes.FailedPrecondition, ""},
		"no ownership":             {pluginsdk.ScopePlatform, allCommands(), nil, codes.FailedPrecondition, ""},
		"control-plane tenant":     {pluginsdk.ScopePlatform, allCommands(), controlPlane("tenant"), codes.FailedPrecondition, ""},
		"control-plane members":    {pluginsdk.ScopePlatform, allCommands(), controlPlane("member"), codes.FailedPrecondition, pluginsdk.CommandCreateTenant},
		"control-plane membership": {pluginsdk.ScopePlatform, allCommands(), controlPlane("organization_membership"), codes.FailedPrecondition, pluginsdk.CommandCreateTenant},
	} {
		t.Run(name, func(t *testing.T) {
			tenancy := &fakeTenancy{}
			client := dialHost(t, &hostServer{plugin: "billing", scope: test.scope, commands: test.commands, tenancy: tenancy, ownership: test.ownership, logger: slog.New(slog.DiscardHandler)})
			for command, call := range commandCalls(client) {
				if test.only != "" && command != test.only {
					continue
				}
				if err := call(t.Context()); status.Code(err) != test.code {
					t.Errorf("%s error = %v, want %v", command, err, test.code)
				}
			}
			if len(tenancy.calls) != 0 {
				t.Fatalf("the tenancy service was reached: %v", tenancy.calls)
			}
		})
	}
}

// A member resource owned by the control plane does not stop the commands
// that write the tenant only.
func TestHostServerChecksTheResourcesOfEachCommand(t *testing.T) {
	ownership := localOwnership()
	ownership["member"] = "control_plane"
	tenancy := &fakeTenancy{}
	client := dialHost(t, &hostServer{plugin: "billing", scope: pluginsdk.ScopePlatform, commands: allCommands(), tenancy: tenancy, ownership: ownership, logger: slog.New(slog.DiscardHandler)})
	for command, call := range commandCalls(client) {
		err := call(t.Context())
		if command == pluginsdk.CommandCreateTenant {
			if status.Code(err) != codes.FailedPrecondition {
				t.Errorf("CreateTenant error = %v", err)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s error = %v", command, err)
		}
	}
	if len(tenancy.calls) != 4 {
		t.Fatalf("calls = %v", tenancy.calls)
	}
}

func TestHostServerMapsTenancyFailures(t *testing.T) {
	for name, test := range map[string]struct {
		command string
		err     error
		code    codes.Code
	}{
		"invalid":          {pluginsdk.CommandCreateTenant, &platformdomain.ValidationError{Field: "slug", Message: "must be a lowercase DNS label"}, codes.InvalidArgument},
		"taken":            {pluginsdk.CommandCreateTenant, platformdomain.ErrConflict, codes.AlreadyExists},
		"pending deletion": {pluginsdk.CommandSetTenantLimits, platformdomain.ErrConflict, codes.FailedPrecondition},
		"unknown tenant":   {pluginsdk.CommandCancelTenantDeletion, platformdomain.ErrNotFound, codes.NotFound},
		"purge due":        {pluginsdk.CommandCancelTenantDeletion, platformdomain.ErrPurgeDue, codes.FailedPrecondition},
		"store failure":    {pluginsdk.CommandScheduleTenantDeletion, errors.New("connection reset"), codes.Internal},
	} {
		t.Run(name, func(t *testing.T) {
			client := dialHost(t, &hostServer{plugin: "billing", scope: pluginsdk.ScopePlatform, commands: allCommands(), tenancy: &fakeTenancy{err: test.err}, ownership: localOwnership(), logger: slog.New(slog.DiscardHandler)})
			err := commandCalls(client)[test.command](t.Context())
			if status.Code(err) != test.code {
				t.Fatalf("error = %v, want %v", err, test.code)
			}
			if test.code == codes.Internal && status.Convert(err).Message() != "internal error" {
				t.Fatalf("internal error leaks details: %v", err)
			}
		})
	}
}
