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
