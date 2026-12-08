// SPDX-License-Identifier: Apache-2.0

package pluginsdk

import (
	"context"
	"errors"
	"fmt"

	"github.com/beewii/rag/pkg/pluginsdk/pluginv1"
	"google.golang.org/grpc"
)

// MaxPayloadSize bounds a configuration JSON document and a secret value, in
// bytes. The client checks it before a write; the host enforces it on every
// write, so no stored value read back can exceed it.
const MaxPayloadSize = 64 << 10

// ErrPayloadTooLarge is returned, without calling the host, for a payload
// above MaxPayloadSize.
var ErrPayloadTooLarge = errors.New("payload exceeds 64 KiB")

// HostClient calls the Host service. The host binds every call to the
// plugin that makes it; a plugin never names itself.
type HostClient interface {
	// GetConfig returns the configuration JSON object of the tenant, "{}"
	// when none is stored.
	GetConfig(ctx context.Context, tenantID string) (string, error)
	SaveConfig(ctx context.Context, tenantID, configJSON string) error
	// GetSecret returns the value stored under key and whether one exists.
	GetSecret(ctx context.Context, tenantID, key string) (string, bool, error)
	SetSecret(ctx context.Context, tenantID, key, value string) error
	DeleteSecret(ctx context.Context, tenantID, key string) error
	// GetInstanceConfig returns the configuration JSON object the plugin
	// shares across tenants, "{}" when none is stored. The instance methods
	// serve a plugin of either scope.
	GetInstanceConfig(ctx context.Context) (string, error)
	SaveInstanceConfig(ctx context.Context, configJSON string) error
	// GetInstanceSecret returns the instance value stored under key and
	// whether one exists.
	GetInstanceSecret(ctx context.Context, key string) (string, bool, error)
	SetInstanceSecret(ctx context.Context, key, value string) error
	DeleteInstanceSecret(ctx context.Context, key string) error
}

// TenancyCommands are the tenancy commands of the Host service, which serve a
// platform plugin that declares each one in Manifest.Commands. The HostClient
// the SDK hands a plugin implements them:
//
//	tenancy, _ := host.(pluginsdk.TenancyCommands)
type TenancyCommands interface {
	// CreateTenant returns the ID of the new tenant.
	CreateTenant(ctx context.Context, tenant NewTenant) (string, error)
	// SetTenantStatus sets TenantActive or TenantSuspended.
	SetTenantStatus(ctx context.Context, tenantID, status string) error
	ScheduleTenantDeletion(ctx context.Context, tenantID string) error
	CancelTenantDeletion(ctx context.Context, tenantID string) error
	// SetTenantLimits sets how many active members the tenant may have, 0
	// for no limit. The host refuses to create or reactivate an account
	// beyond it, whether the plugin runs or not.
	SetTenantLimits(ctx context.Context, tenantID string, maxActiveMembers uint32) error
}

var _ TenancyCommands = (*hostClient)(nil)

// The Host commands a platform plugin declares in Manifest.Commands.
const (
	CommandCreateTenant           = "CreateTenant"
	CommandSetTenantStatus        = "SetTenantStatus"
	CommandScheduleTenantDeletion = "ScheduleTenantDeletion"
	CommandCancelTenantDeletion   = "CancelTenantDeletion"
	CommandSetTenantLimits        = "SetTenantLimits"
)

// The statuses SetTenantStatus sets.
const (
	TenantActive    = "active"
	TenantSuspended = "suspended"
)

// NewTenant is a tenant CreateTenant opens: its owner account receives the
// access email, and Domain is optional.
type NewTenant struct {
	Slug, Name, Domain, OwnerEmail string
}

type hostClient struct {
	client pluginv1.HostClient
}

func newHostClient(conn grpc.ClientConnInterface) HostClient {
	return &hostClient{client: pluginv1.NewHostClient(conn)}
}

func (c *hostClient) GetConfig(ctx context.Context, tenantID string) (string, error) {
	response, err := c.client.GetConfig(ctx, &pluginv1.GetConfigRequest{TenantId: tenantID})
	if err != nil {
		return "", fmt.Errorf("get config: %w", err)
	}
	if response.GetConfigJson() == "" {
		return "{}", nil
	}
	return response.GetConfigJson(), nil
}

func (c *hostClient) SaveConfig(ctx context.Context, tenantID, configJSON string) error {
	if len(configJSON) > MaxPayloadSize {
		return fmt.Errorf("save config: %w", ErrPayloadTooLarge)
	}
	if _, err := c.client.SaveConfig(ctx, &pluginv1.SaveConfigRequest{TenantId: tenantID, ConfigJson: configJSON}); err != nil {
		return fmt.Errorf("save config: %w", err)
	}
	return nil
}

func (c *hostClient) GetSecret(ctx context.Context, tenantID, key string) (string, bool, error) {
	response, err := c.client.GetSecret(ctx, &pluginv1.GetSecretRequest{TenantId: tenantID, Key: key})
	if err != nil {
		return "", false, fmt.Errorf("get secret: %w", err)
	}
	return response.GetValue(), response.GetFound(), nil
}

func (c *hostClient) SetSecret(ctx context.Context, tenantID, key, value string) error {
	if len(value) > MaxPayloadSize {
		return fmt.Errorf("set secret: %w", ErrPayloadTooLarge)
	}
	if _, err := c.client.SetSecret(ctx, &pluginv1.SetSecretRequest{TenantId: tenantID, Key: key, Value: value}); err != nil {
		return fmt.Errorf("set secret: %w", err)
	}
	return nil
}

func (c *hostClient) DeleteSecret(ctx context.Context, tenantID, key string) error {
	if _, err := c.client.DeleteSecret(ctx, &pluginv1.DeleteSecretRequest{TenantId: tenantID, Key: key}); err != nil {
		return fmt.Errorf("delete secret: %w", err)
	}
	return nil
}

func (c *hostClient) GetInstanceConfig(ctx context.Context) (string, error) {
	response, err := c.client.GetInstanceConfig(ctx, &pluginv1.GetInstanceConfigRequest{})
	if err != nil {
		return "", fmt.Errorf("get instance config: %w", err)
	}
	if response.GetConfigJson() == "" {
		return "{}", nil
	}
	return response.GetConfigJson(), nil
}

func (c *hostClient) SaveInstanceConfig(ctx context.Context, configJSON string) error {
	if len(configJSON) > MaxPayloadSize {
		return fmt.Errorf("save instance config: %w", ErrPayloadTooLarge)
	}
	if _, err := c.client.SaveInstanceConfig(ctx, &pluginv1.SaveInstanceConfigRequest{ConfigJson: configJSON}); err != nil {
		return fmt.Errorf("save instance config: %w", err)
	}
	return nil
}

func (c *hostClient) GetInstanceSecret(ctx context.Context, key string) (string, bool, error) {
	response, err := c.client.GetInstanceSecret(ctx, &pluginv1.GetInstanceSecretRequest{Key: key})
	if err != nil {
		return "", false, fmt.Errorf("get instance secret: %w", err)
	}
	return response.GetValue(), response.GetFound(), nil
}

func (c *hostClient) SetInstanceSecret(ctx context.Context, key, value string) error {
	if len(value) > MaxPayloadSize {
		return fmt.Errorf("set instance secret: %w", ErrPayloadTooLarge)
	}
	if _, err := c.client.SetInstanceSecret(ctx, &pluginv1.SetInstanceSecretRequest{Key: key, Value: value}); err != nil {
		return fmt.Errorf("set instance secret: %w", err)
	}
	return nil
}

func (c *hostClient) DeleteInstanceSecret(ctx context.Context, key string) error {
	if _, err := c.client.DeleteInstanceSecret(ctx, &pluginv1.DeleteInstanceSecretRequest{Key: key}); err != nil {
		return fmt.Errorf("delete instance secret: %w", err)
	}
	return nil
}

func (c *hostClient) CreateTenant(ctx context.Context, tenant NewTenant) (string, error) {
	response, err := c.client.CreateTenant(ctx, &pluginv1.CreateTenantRequest{Slug: tenant.Slug, Name: tenant.Name, Domain: tenant.Domain, OwnerEmail: tenant.OwnerEmail})
	if err != nil {
		return "", fmt.Errorf("create tenant: %w", err)
	}
	return response.GetTenantId(), nil
}

func (c *hostClient) SetTenantStatus(ctx context.Context, tenantID, status string) error {
	if _, err := c.client.SetTenantStatus(ctx, &pluginv1.SetTenantStatusRequest{TenantId: tenantID, Status: status}); err != nil {
		return fmt.Errorf("set tenant status: %w", err)
	}
	return nil
}

func (c *hostClient) ScheduleTenantDeletion(ctx context.Context, tenantID string) error {
	if _, err := c.client.ScheduleTenantDeletion(ctx, &pluginv1.ScheduleTenantDeletionRequest{TenantId: tenantID}); err != nil {
		return fmt.Errorf("schedule tenant deletion: %w", err)
	}
	return nil
}

func (c *hostClient) CancelTenantDeletion(ctx context.Context, tenantID string) error {
	if _, err := c.client.CancelTenantDeletion(ctx, &pluginv1.CancelTenantDeletionRequest{TenantId: tenantID}); err != nil {
		return fmt.Errorf("cancel tenant deletion: %w", err)
	}
	return nil
}

func (c *hostClient) SetTenantLimits(ctx context.Context, tenantID string, maxActiveMembers uint32) error {
	if _, err := c.client.SetTenantLimits(ctx, &pluginv1.SetTenantLimitsRequest{TenantId: tenantID, MaxActiveMembers: maxActiveMembers}); err != nil {
		return fmt.Errorf("set tenant limits: %w", err)
	}
	return nil
}
