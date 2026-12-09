package pluginhost

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	platformdomain "github.com/beewii/rag/internal/core/platform/domain"
	"github.com/beewii/rag/pkg/pluginsdk"
	"github.com/beewii/rag/pkg/pluginsdk/pluginv1"
)

// Tenancy runs the tenancy commands of platform plugins, attributed to the
// plugin actor the host builds from the verified plugin name.
type Tenancy interface {
	CreateTenant(context.Context, platformdomain.Actor, platformdomain.CreateTenant) (platformdomain.Tenant, error)
	SetTenantStatus(context.Context, platformdomain.Actor, string, platformdomain.Status) error
	ScheduleTenantDeletion(context.Context, platformdomain.Actor, string) error
	CancelTenantDeletion(context.Context, platformdomain.Actor, string) error
	SetTenantLimits(context.Context, platformdomain.Actor, string, uint32) error
}

// tenancyCommands are the Host commands a platform plugin may declare.
var tenancyCommands = map[string]bool{
	pluginsdk.CommandCreateTenant:           true,
	pluginsdk.CommandSetTenantStatus:        true,
	pluginsdk.CommandScheduleTenantDeletion: true,
	pluginsdk.CommandCancelTenantDeletion:   true,
	pluginsdk.CommandSetTenantLimits:        true,
}

// bootstrapResources are the resources CreateTenant writes: the tenant, its
// domain, its Home organization, its owner and the owner's membership.
var bootstrapResources = []string{"tenant", "tenant_domain", "organization", "member", "organization_membership"}

func (s *hostServer) CreateTenant(ctx context.Context, request *pluginv1.CreateTenantRequest) (*pluginv1.CreateTenantResponse, error) {
	actor, err := s.authorizeCommand(pluginsdk.CommandCreateTenant, bootstrapResources...)
	if err != nil {
		return nil, err
	}
	tenant, err := s.tenancy.CreateTenant(ctx, actor, platformdomain.CreateTenant{Slug: request.GetSlug(), Name: request.GetName(), Domain: request.GetDomain(), OwnerEmail: request.GetOwnerEmail()})
	if err != nil {
		return nil, s.commandFailure(ctx, pluginsdk.CommandCreateTenant, err)
	}
	return &pluginv1.CreateTenantResponse{TenantId: tenant.ID}, nil
}

func (s *hostServer) SetTenantStatus(ctx context.Context, request *pluginv1.SetTenantStatusRequest) (*pluginv1.SetTenantStatusResponse, error) {
	actor, err := s.authorizeCommand(pluginsdk.CommandSetTenantStatus, "tenant")
	if err != nil {
		return nil, err
	}
	if err := s.tenancy.SetTenantStatus(ctx, actor, request.GetTenantId(), platformdomain.Status(request.GetStatus())); err != nil {
		return nil, s.commandFailure(ctx, pluginsdk.CommandSetTenantStatus, err)
	}
	return &pluginv1.SetTenantStatusResponse{}, nil
}

func (s *hostServer) ScheduleTenantDeletion(ctx context.Context, request *pluginv1.ScheduleTenantDeletionRequest) (*pluginv1.ScheduleTenantDeletionResponse, error) {
	actor, err := s.authorizeCommand(pluginsdk.CommandScheduleTenantDeletion, "tenant")
	if err != nil {
		return nil, err
	}
	if err := s.tenancy.ScheduleTenantDeletion(ctx, actor, request.GetTenantId()); err != nil {
		return nil, s.commandFailure(ctx, pluginsdk.CommandScheduleTenantDeletion, err)
	}
	return &pluginv1.ScheduleTenantDeletionResponse{}, nil
}

func (s *hostServer) CancelTenantDeletion(ctx context.Context, request *pluginv1.CancelTenantDeletionRequest) (*pluginv1.CancelTenantDeletionResponse, error) {
	actor, err := s.authorizeCommand(pluginsdk.CommandCancelTenantDeletion, "tenant")
	if err != nil {
		return nil, err
	}
	if err := s.tenancy.CancelTenantDeletion(ctx, actor, request.GetTenantId()); err != nil {
		return nil, s.commandFailure(ctx, pluginsdk.CommandCancelTenantDeletion, err)
	}
	return &pluginv1.CancelTenantDeletionResponse{}, nil
}

func (s *hostServer) SetTenantLimits(ctx context.Context, request *pluginv1.SetTenantLimitsRequest) (*pluginv1.SetTenantLimitsResponse, error) {
	actor, err := s.authorizeCommand(pluginsdk.CommandSetTenantLimits, "tenant")
	if err != nil {
		return nil, err
	}
	if err := s.tenancy.SetTenantLimits(ctx, actor, request.GetTenantId(), request.GetMaxActiveMembers()); err != nil {
		return nil, s.commandFailure(ctx, pluginsdk.CommandSetTenantLimits, err)
	}
	return &pluginv1.SetTenantLimitsResponse{}, nil
}

// authorizeCommand lets a command through only for a platform plugin that
// declared it, while the deployment owns every resource it writes, and
// returns the plugin actor with a fresh request ID. Nothing in the request
// decides it. A process without the tenancy service, the worker or an
// uninstall, answers an authorized call Unimplemented.
func (s *hostServer) authorizeCommand(command string, resources ...string) (platformdomain.Actor, error) {
	switch {
	case s.scope != pluginsdk.ScopePlatform:
		return platformdomain.Actor{}, status.Error(codes.PermissionDenied, "a tenant plugin calls no Host command")
	case !s.commands[command]:
		return platformdomain.Actor{}, status.Errorf(codes.PermissionDenied, "the plugin does not declare %s", command)
	}
	for _, resource := range resources {
		if s.ownership[resource] != "local" {
			return platformdomain.Actor{}, status.Errorf(codes.FailedPrecondition, "the control plane owns the %s resources", resource)
		}
	}
	if s.tenancy == nil {
		return platformdomain.Actor{}, status.Error(codes.Unimplemented, "this host serves no tenancy command")
	}
	var id [16]byte
	_, _ = rand.Read(id[:])
	return platformdomain.PluginActor(s.plugin, hex.EncodeToString(id[:])), nil
}

// commandFailure maps a platform error to a status; unexpected errors are
// logged without the request, which may carry an email.
func (s *hostServer) commandFailure(ctx context.Context, command string, err error) error {
	var invalid *platformdomain.ValidationError
	switch {
	case errors.As(err, &invalid):
		return status.Error(codes.InvalidArgument, invalid.Error())
	case errors.Is(err, platformdomain.ErrNotFound):
		return status.Error(codes.NotFound, "tenant not found")
	case errors.Is(err, platformdomain.ErrPurgeDue):
		return status.Error(codes.FailedPrecondition, "the purge of the tenant is due")
	case errors.Is(err, platformdomain.ErrConflict) && command == pluginsdk.CommandCreateTenant:
		return status.Error(codes.AlreadyExists, "the slug or domain is taken")
	case errors.Is(err, platformdomain.ErrConflict):
		return status.Error(codes.FailedPrecondition, "tenant is pending deletion")
	}
	s.logger.ErrorContext(ctx, "run plugin tenancy command", "plugin", s.plugin, "command", command, "error", err)
	return status.Error(codes.Internal, "internal error")
}
