// SPDX-License-Identifier: Apache-2.0

package pluginsdk

import (
	"context"
	"errors"

	"github.com/beewii/rag/pkg/pluginsdk/pluginv1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// The lifecycle hooks are optional interfaces of a Plugin. The host calls
// each under a deadline and may call one again for the same change, so a hook
// must be idempotent. A plugin that does not implement one answers it with
// success.

// Enabler prepares the data of a tenant that enables a tenant plugin. It runs
// before the activation commits, so the Host service still refuses that
// tenant's settings; an error cancels the activation. Concurrent enables may
// each call it, and the activation may still be refused after it succeeds
// (the offer was withdrawn meanwhile), so it must leave nothing that a later
// call or the absence of the activation breaks.
type Enabler interface {
	OnEnable(ctx context.Context, tenantID string) error
}

// Disabler is told that a tenant plugin was turned off for a tenant, by its
// owner or by a platform withdrawal, once the change committed: the Host
// service already refuses that tenant's settings, which stay stored. The
// change holds even if it fails. Under concurrent changes for one tenant it
// may arrive after the OnEnable of a later activation.
type Disabler interface {
	OnDisable(ctx context.Context, tenantID string) error
}

// TenantPurger is told that the host is about to purge a tenant, for each
// tenant plugin the tenant enabled once and every platform plugin. The purge
// goes on even if it fails; the plugin owns the retention of its own data.
type TenantPurger interface {
	OnTenantPurge(ctx context.Context, tenantID string) error
}

// Uninstaller cleans up once the operator uninstalls the plugin, before its
// binary is removed.
type Uninstaller interface {
	OnUninstall(ctx context.Context) error
}

func (s *pluginServer) OnEnable(ctx context.Context, request *pluginv1.OnEnableRequest) (*pluginv1.HookResponse, error) {
	if hook, ok := s.impl.(Enabler); ok {
		if err := hook.OnEnable(ctx, request.GetTenantId()); err != nil {
			return nil, hookError(ctx, err)
		}
	}
	return &pluginv1.HookResponse{}, nil
}

func (s *pluginServer) OnDisable(ctx context.Context, request *pluginv1.OnDisableRequest) (*pluginv1.HookResponse, error) {
	if hook, ok := s.impl.(Disabler); ok {
		if err := hook.OnDisable(ctx, request.GetTenantId()); err != nil {
			return nil, hookError(ctx, err)
		}
	}
	return &pluginv1.HookResponse{}, nil
}

func (s *pluginServer) OnTenantPurge(ctx context.Context, request *pluginv1.OnTenantPurgeRequest) (*pluginv1.HookResponse, error) {
	if hook, ok := s.impl.(TenantPurger); ok {
		if err := hook.OnTenantPurge(ctx, request.GetTenantId()); err != nil {
			return nil, hookError(ctx, err)
		}
	}
	return &pluginv1.HookResponse{}, nil
}

func (s *pluginServer) OnUninstall(ctx context.Context, _ *pluginv1.OnUninstallRequest) (*pluginv1.HookResponse, error) {
	if hook, ok := s.impl.(Uninstaller); ok {
		if err := hook.OnUninstall(ctx); err != nil {
			return nil, hookError(ctx, err)
		}
	}
	return &pluginv1.HookResponse{}, nil
}

// hookError keeps Unimplemented for a hook the plugin lacks: the host reads
// it as a plugin built before the hooks, so a hook's own Unimplemented error
// is reported as Unknown. A hook stopped by the end of its own call, its
// deadline or cancellation, reports it as such; an inner timeout of the hook
// stays a failure.
func hookError(ctx context.Context, err error) error {
	code := status.Code(err)
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) || code == codes.DeadlineExceeded || code == codes.Canceled {
		if ctx.Err() != nil {
			return status.FromContextError(ctx.Err()).Err()
		}
		// The deadline of an inner call: gRPC would report it as the
		// hook's own.
		return status.Error(codes.Unknown, err.Error())
	}
	if status.Code(err) == codes.Unimplemented {
		return status.Error(codes.Unknown, status.Convert(err).Message())
	}
	return err
}
