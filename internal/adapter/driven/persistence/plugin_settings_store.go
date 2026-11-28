package persistence

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/beewii/rag/internal/core/tenancy/domain"
)

// ErrSecretsDisabled is returned by the secret methods of a store built
// without a key.
var ErrSecretsDisabled = errors.New("plugin secrets are disabled")

// PluginSettingsStore persists the tenant-scoped configuration and secrets of
// plugins. Every call names the plugin, which the plugin host takes from the
// plugin connection. Secrets are sealed with AES-256-GCM and the additional
// data tenant|plugin|key, so a row moved to another tenant, plugin or key no
// longer opens. Every call for an unknown tenant returns domain.ErrNotFound,
// and every write for a tenant pending deletion domain.ErrDeleted; reads stay
// allowed then. A configuration that jsonb renders above 64 KiB, or that jsonb
// cannot hold, is a *domain.ValidationError.
type PluginSettingsStore struct {
	pool *pgxpool.Pool
	aead cipher.AEAD
}

// NewPluginSettingsStore takes a 32-byte key, or none to disable secrets.
func NewPluginSettingsStore(pool *pgxpool.Pool, key []byte) (*PluginSettingsStore, error) {
	store := &PluginSettingsStore{pool: pool}
	if len(key) == 0 {
		return store, nil
	}
	if len(key) != 32 {
		return nil, errors.New("plugin secret key must be 32 bytes")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("plugin secret cipher: %w", err)
	}
	if store.aead, err = cipher.NewGCM(block); err != nil {
		return nil, fmt.Errorf("plugin secret cipher: %w", err)
	}
	return store, nil
}

// Config returns the configuration JSON object, "{}" when none is stored.
func (s *PluginSettingsStore) Config(ctx context.Context, tenantID, plugin string) (string, error) {
	config := "{}"
	err := withTenantReadOnly(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		if err := checkTenant(ctx, tx, tenantID, false); err != nil {
			return err
		}
		err := tx.QueryRow(ctx, `SELECT config::text FROM plugin_configs WHERE tenant_id=$1 AND plugin_name=$2`, tenantID, plugin).Scan(&config)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	})
	if err != nil {
		return "", fmt.Errorf("read plugin config: %w", err)
	}
	return config, nil
}

func (s *PluginSettingsStore) SaveConfig(ctx context.Context, tenantID, plugin, config string) error {
	err := withTenant(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		if err := checkTenant(ctx, tx, tenantID, true); err != nil {
			return err
		}
		// Read back, jsonb renders the document with its own spacing; the
		// limit applies to what a later read returns.
		tag, err := tx.Exec(ctx, `INSERT INTO plugin_configs (tenant_id, plugin_name, config)
			SELECT $1, $2, document FROM (SELECT $3::jsonb AS document) AS input WHERE octet_length(document::text) <= $4
			ON CONFLICT (tenant_id, plugin_name) DO UPDATE SET config = EXCLUDED.config, updated_at = now()`, tenantID, plugin, config, maxPluginConfigSize)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return &domain.ValidationError{Field: "config", Message: "exceeds 64 KiB once stored"}
		}
		return nil
	})
	return settingsError("save plugin config", err)
}

// Secret returns the value stored under key and whether one exists.
func (s *PluginSettingsStore) Secret(ctx context.Context, tenantID, plugin, key string) (string, bool, error) {
	if s.aead == nil {
		return "", false, ErrSecretsDisabled
	}
	var sealed []byte
	err := withTenantReadOnly(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		if err := checkTenant(ctx, tx, tenantID, false); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `SELECT sealed FROM plugin_secrets WHERE tenant_id=$1 AND plugin_name=$2 AND key=$3`, tenantID, plugin, key).Scan(&sealed)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("read plugin secret: %w", err)
	}
	size := s.aead.NonceSize()
	if len(sealed) < size {
		return "", false, errors.New("open plugin secret: sealed value too short")
	}
	value, err := s.aead.Open(nil, sealed[:size], sealed[size:], secretData(tenantID, plugin, key))
	if err != nil {
		return "", false, fmt.Errorf("open plugin secret: %w", err)
	}
	return string(value), true, nil
}

func (s *PluginSettingsStore) SetSecret(ctx context.Context, tenantID, plugin, key, value string) error {
	if s.aead == nil {
		return ErrSecretsDisabled
	}
	nonce := make([]byte, s.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return fmt.Errorf("seal plugin secret: %w", err)
	}
	sealed := s.aead.Seal(nonce, nonce, []byte(value), secretData(tenantID, plugin, key))
	err := withTenant(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		if err := checkTenant(ctx, tx, tenantID, true); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO plugin_secrets (tenant_id, plugin_name, key, sealed) VALUES ($1, $2, $3, $4)
			ON CONFLICT (tenant_id, plugin_name, key) DO UPDATE SET sealed = EXCLUDED.sealed, updated_at = now()`, tenantID, plugin, key, sealed)
		return err
	})
	return settingsError("save plugin secret", err)
}

// DeleteSecret removes the value stored under key; a missing value is not an
// error.
func (s *PluginSettingsStore) DeleteSecret(ctx context.Context, tenantID, plugin, key string) error {
	if s.aead == nil {
		return ErrSecretsDisabled
	}
	err := withTenant(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		if err := checkTenant(ctx, tx, tenantID, true); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `DELETE FROM plugin_secrets WHERE tenant_id=$1 AND plugin_name=$2 AND key=$3`, tenantID, plugin, key)
		return err
	})
	return settingsError("delete plugin secret", err)
}

// maxPluginConfigSize bounds a configuration as jsonb renders it.
const maxPluginConfigSize = 64 << 10

// checkTenant refuses an unknown tenant, and a write for a tenant pending
// deletion: the row trigger only fires when a row is touched. withTenant has
// already taken the lifecycle lock for writes.
func checkTenant(ctx context.Context, tx pgx.Tx, tenantID string, write bool) error {
	var deleted bool
	err := tx.QueryRow(ctx, `SELECT deleted_at IS NOT NULL FROM tenants WHERE id = $1`, tenantID).Scan(&deleted)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return domain.ErrNotFound
	case err != nil:
		return err
	case write && deleted:
		return domain.ErrDeleted
	}
	return nil
}

func secretData(tenantID, plugin, key string) []byte {
	return []byte(tenantID + "|" + plugin + "|" + key)
}

func settingsError(action string, err error) error {
	switch {
	case err == nil:
		return nil
	case isForeignKey(err):
		return fmt.Errorf("%s: %w", action, domain.ErrNotFound)
	case pgCode(err, "22P05"):
		return fmt.Errorf("%s: %w", action, &domain.ValidationError{Field: "config", Message: "contains text jsonb cannot store, such as \\u0000"})
	default:
		return fmt.Errorf("%s: %w", action, err)
	}
}
