package pluginhost

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"regexp"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	tenantdomain "github.com/beewii/rag/internal/core/tenancy/domain"
	"github.com/beewii/rag/pkg/pluginsdk"
	"github.com/beewii/rag/pkg/pluginsdk/pluginv1"
)

// Settings stores the settings of plugins, per tenant and per instance.
type Settings interface {
	Config(ctx context.Context, tenantID, plugin string) (string, error)
	SaveConfig(ctx context.Context, tenantID, plugin, config string) error
	Secret(ctx context.Context, tenantID, plugin, key string) (string, bool, error)
	SetSecret(ctx context.Context, tenantID, plugin, key, value string) error
	DeleteSecret(ctx context.Context, tenantID, plugin, key string) error
	InstanceConfig(ctx context.Context, plugin string) (string, error)
	SaveInstanceConfig(ctx context.Context, plugin, config string) error
	InstanceSecret(ctx context.Context, plugin, key string) (string, bool, error)
	SetInstanceSecret(ctx context.Context, plugin, key, value string) error
	DeleteInstanceSecret(ctx context.Context, plugin, key string) error
}

var (
	tenantIDPattern  = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	secretKeyPattern = regexp.MustCompile(`^[a-z][a-z0-9_.-]{0,62}$`)
)

// hostServer serves the Host service on the broker connection of one plugin.
// plugin is the verified name of that plugin, never a value the plugin sends,
// so a plugin reaches its own settings only.
type hostServer struct {
	pluginv1.UnimplementedHostServer
	plugin      string
	scope       pluginsdk.Scope
	settings    Settings
	secrets     bool
	activations Activations
	logger      *slog.Logger
	// tenancy, ownership and commands serve the tenancy commands: commands
	// is what the process the connection belongs to declared.
	tenancy   Tenancy
	ownership map[string]string
	commands  map[string]bool
}

func (s *hostServer) GetConfig(ctx context.Context, request *pluginv1.GetConfigRequest) (*pluginv1.GetConfigResponse, error) {
	if err := s.check(ctx, request.GetTenantId(), "", false); err != nil {
		return nil, err
	}
	config, err := s.settings.Config(ctx, request.GetTenantId(), s.plugin)
	if err != nil {
		return nil, s.failure(ctx, "read plugin config", err)
	}
	return &pluginv1.GetConfigResponse{ConfigJson: config}, nil
}

func (s *hostServer) SaveConfig(ctx context.Context, request *pluginv1.SaveConfigRequest) (*pluginv1.SaveConfigResponse, error) {
	if err := s.check(ctx, request.GetTenantId(), "", false); err != nil {
		return nil, err
	}
	config := request.GetConfigJson()
	if err := checkConfig(config); err != nil {
		return nil, err
	}
	if err := s.settings.SaveConfig(ctx, request.GetTenantId(), s.plugin, config); err != nil {
		return nil, s.failure(ctx, "save plugin config", err)
	}
	return &pluginv1.SaveConfigResponse{}, nil
}

func (s *hostServer) GetSecret(ctx context.Context, request *pluginv1.GetSecretRequest) (*pluginv1.GetSecretResponse, error) {
	if err := s.check(ctx, request.GetTenantId(), request.GetKey(), true); err != nil {
		return nil, err
	}
	value, found, err := s.settings.Secret(ctx, request.GetTenantId(), s.plugin, request.GetKey())
	if err != nil {
		return nil, s.failure(ctx, "read plugin secret", err)
	}
	return &pluginv1.GetSecretResponse{Value: value, Found: found}, nil
}

func (s *hostServer) SetSecret(ctx context.Context, request *pluginv1.SetSecretRequest) (*pluginv1.SetSecretResponse, error) {
	if err := s.check(ctx, request.GetTenantId(), request.GetKey(), true); err != nil {
		return nil, err
	}
	if len(request.GetValue()) > pluginsdk.MaxPayloadSize {
		return nil, status.Error(codes.InvalidArgument, "secret exceeds 64 KiB")
	}
	if err := s.settings.SetSecret(ctx, request.GetTenantId(), s.plugin, request.GetKey(), request.GetValue()); err != nil {
		return nil, s.failure(ctx, "save plugin secret", err)
	}
	return &pluginv1.SetSecretResponse{}, nil
}

func (s *hostServer) DeleteSecret(ctx context.Context, request *pluginv1.DeleteSecretRequest) (*pluginv1.DeleteSecretResponse, error) {
	if err := s.check(ctx, request.GetTenantId(), request.GetKey(), true); err != nil {
		return nil, err
	}
	if err := s.settings.DeleteSecret(ctx, request.GetTenantId(), s.plugin, request.GetKey()); err != nil {
		return nil, s.failure(ctx, "delete plugin secret", err)
	}
	return &pluginv1.DeleteSecretResponse{}, nil
}

func (s *hostServer) GetInstanceConfig(ctx context.Context, _ *pluginv1.GetInstanceConfigRequest) (*pluginv1.GetConfigResponse, error) {
	if err := s.checkInstance("", false); err != nil {
		return nil, err
	}
	config, err := s.settings.InstanceConfig(ctx, s.plugin)
	if err != nil {
		return nil, s.failure(ctx, "read plugin instance config", err)
	}
	return &pluginv1.GetConfigResponse{ConfigJson: config}, nil
}

func (s *hostServer) SaveInstanceConfig(ctx context.Context, request *pluginv1.SaveInstanceConfigRequest) (*pluginv1.SaveConfigResponse, error) {
	if err := s.checkInstance("", false); err != nil {
		return nil, err
	}
	if err := checkConfig(request.GetConfigJson()); err != nil {
		return nil, err
	}
	if err := s.settings.SaveInstanceConfig(ctx, s.plugin, request.GetConfigJson()); err != nil {
		return nil, s.failure(ctx, "save plugin instance config", err)
	}
	return &pluginv1.SaveConfigResponse{}, nil
}

func (s *hostServer) GetInstanceSecret(ctx context.Context, request *pluginv1.GetInstanceSecretRequest) (*pluginv1.GetSecretResponse, error) {
	if err := s.checkInstance(request.GetKey(), true); err != nil {
		return nil, err
	}
	value, found, err := s.settings.InstanceSecret(ctx, s.plugin, request.GetKey())
	if err != nil {
		return nil, s.failure(ctx, "read plugin instance secret", err)
	}
	return &pluginv1.GetSecretResponse{Value: value, Found: found}, nil
}

func (s *hostServer) SetInstanceSecret(ctx context.Context, request *pluginv1.SetInstanceSecretRequest) (*pluginv1.SetSecretResponse, error) {
	if err := s.checkInstance(request.GetKey(), true); err != nil {
		return nil, err
	}
	if len(request.GetValue()) > pluginsdk.MaxPayloadSize {
		return nil, status.Error(codes.InvalidArgument, "secret exceeds 64 KiB")
	}
	if err := s.settings.SetInstanceSecret(ctx, s.plugin, request.GetKey(), request.GetValue()); err != nil {
		return nil, s.failure(ctx, "save plugin instance secret", err)
	}
	return &pluginv1.SetSecretResponse{}, nil
}

func (s *hostServer) DeleteInstanceSecret(ctx context.Context, request *pluginv1.DeleteInstanceSecretRequest) (*pluginv1.DeleteSecretResponse, error) {
	if err := s.checkInstance(request.GetKey(), true); err != nil {
		return nil, err
	}
	if err := s.settings.DeleteInstanceSecret(ctx, s.plugin, request.GetKey()); err != nil {
		return nil, s.failure(ctx, "delete plugin instance secret", err)
	}
	return &pluginv1.DeleteSecretResponse{}, nil
}

// checkConfig refuses a configuration that is too large or not a JSON
// object.
func checkConfig(config string) error {
	if len(config) > pluginsdk.MaxPayloadSize {
		return status.Error(codes.InvalidArgument, "config exceeds 64 KiB")
	}
	var object map[string]json.RawMessage
	if !strings.HasPrefix(strings.TrimSpace(config), "{") || json.Unmarshal([]byte(config), &object) != nil {
		return status.Error(codes.InvalidArgument, "config must be a JSON object")
	}
	return nil
}

// checkInstance validates an instance request like check, without a tenant.
func (s *hostServer) checkInstance(key string, secret bool) error {
	switch {
	case s.settings == nil:
		return status.Error(codes.FailedPrecondition, "plugin settings are not configured")
	case secret && !s.secrets:
		return status.Error(codes.FailedPrecondition, "plugin secrets are disabled")
	case secret && !secretKeyPattern.MatchString(key):
		return status.Error(codes.InvalidArgument, "secret key must match ^[a-z][a-z0-9_.-]{0,62}$")
	}
	return nil
}

// check validates the request before any store call. The tenant ID must be a
// canonical UUID because it is part of a secret's additional data.
func (s *hostServer) check(ctx context.Context, tenantID, key string, secret bool) error {
	switch {
	case s.settings == nil:
		return status.Error(codes.FailedPrecondition, "plugin settings are not configured")
	case secret && !s.secrets:
		return status.Error(codes.FailedPrecondition, "plugin secrets are disabled")
	case !tenantIDPattern.MatchString(tenantID):
		return status.Error(codes.InvalidArgument, "tenant ID must be a lowercase UUID")
	case secret && !secretKeyPattern.MatchString(key):
		return status.Error(codes.InvalidArgument, "secret key must match ^[a-z][a-z0-9_.-]{0,62}$")
	}
	return s.checkActive(ctx, tenantID)
}

// checkActive lets a tenant plugin reach the tenants it serves only, read on
// every call; a platform plugin serves every tenant. A failed read refuses
// the call.
func (s *hostServer) checkActive(ctx context.Context, tenantID string) error {
	if s.scope == pluginsdk.ScopePlatform {
		return nil
	}
	if s.activations == nil {
		return status.Error(codes.FailedPrecondition, "plugin is not enabled for the tenant")
	}
	active, err := s.activations.Active(ctx, tenantID, s.plugin)
	if err != nil {
		s.logger.ErrorContext(ctx, "read plugin activation", "plugin", s.plugin, "error", err)
		return status.Error(codes.Unavailable, "plugin activation unavailable")
	}
	if !active {
		return status.Error(codes.FailedPrecondition, "plugin is not enabled for the tenant")
	}
	return nil
}

// failure maps a store error to a status. Unexpected errors are logged and
// reported without details; values are never logged.
func (s *hostServer) failure(ctx context.Context, action string, err error) error {
	var invalid *tenantdomain.ValidationError
	switch {
	case errors.As(err, &invalid):
		return status.Error(codes.InvalidArgument, invalid.Error())
	case errors.Is(err, tenantdomain.ErrNotFound):
		return status.Error(codes.NotFound, "tenant not found")
	case errors.Is(err, tenantdomain.ErrDeleted):
		return status.Error(codes.FailedPrecondition, "tenant is pending deletion")
	}
	s.logger.ErrorContext(ctx, action, "plugin", s.plugin, "error", err)
	return status.Error(codes.Internal, "internal error")
}
