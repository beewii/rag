package cli

import (
	"fmt"
	"log/slog"

	"github.com/beewii/rag/internal/adapter/driven/netguard"
	"github.com/beewii/rag/internal/adapter/driven/pluginconnector"
	"github.com/beewii/rag/internal/adapter/driven/pluginhost"
	"github.com/beewii/rag/internal/adapter/driven/s3"
	"github.com/beewii/rag/internal/adapter/driven/smb"
	"github.com/beewii/rag/internal/config"
	pluginsvc "github.com/beewii/rag/internal/core/plugins/service"
	"github.com/beewii/rag/internal/core/sources/credential"
	"github.com/beewii/rag/internal/core/sources/domain"
	"github.com/beewii/rag/internal/core/sources/port/driven"
	"github.com/beewii/rag/internal/core/sources/service"
)

// pluginRuntime is the plugin manager of a process and the activation
// service it reads. It is nil without RAG_PLUGINS_DIR.
type pluginRuntime struct {
	activation *pluginsvc.Service
	manager    *pluginhost.Manager
}

// newSources composes the sources use cases over a store: the S3 and SMB
// connectors dial through the network policy of RAG_SOURCE_ALLOWED_NETWORKS,
// and the keyring is nil without RAG_SOURCE_CREDENTIAL_KEY, which leaves
// sources usable and credentials unavailable. With plugins, the connector of
// plugin sources serves the connector plugins the manager loaded.
func newSources(cfg config.Config, store driven.Store, logger *slog.Logger, plugins *pluginRuntime) (*service.Sources, error) {
	connectors, offers, keyring, err := sourceConnectors(cfg, logger, plugins)
	if err != nil {
		return nil, err
	}
	sources, err := service.New(store, keyring, connectors, offers, cfg.SourceTestTimeout)
	if err != nil {
		return nil, fmt.Errorf("configure sources: %w", err)
	}
	return sources, nil
}

// sourceConnectors builds the connectors and the credential keyring that
// serve and the worker share, and, with plugins, the connector of plugin
// sources with the listing of what the connector plugins offer.
func sourceConnectors(cfg config.Config, logger *slog.Logger, plugins *pluginRuntime) (map[domain.Provider]driven.Connector, driven.PluginConnectors, *credential.Keyring, error) {
	connectors, keyring, err := nativeConnectors(cfg)
	if err != nil || plugins == nil {
		return connectors, nil, keyring, err
	}
	served, err := pluginconnector.New(plugins.manager, plugins.activation, logger)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("configure plugin connector: %w", err)
	}
	connectors[domain.ProviderPlugin] = served
	return connectors, served, keyring, nil
}

func nativeConnectors(cfg config.Config) (map[domain.Provider]driven.Connector, *credential.Keyring, error) {
	allowed, err := cfg.SourceAllowedPrefixes()
	if err != nil {
		return nil, nil, err
	}
	policy := netguard.Policy{Production: cfg.Environment == config.Production, Allowed: allowed}
	s3Connector, err := s3.New(policy, cfg.SourceDialTimeout)
	if err != nil {
		return nil, nil, fmt.Errorf("configure S3 connector: %w", err)
	}
	smbConnector, err := smb.New(policy, cfg.SourceDialTimeout)
	if err != nil {
		return nil, nil, fmt.Errorf("configure SMB connector: %w", err)
	}
	keyring, err := sourceCredentialKeyring(cfg)
	if err != nil {
		return nil, nil, fmt.Errorf("configure source credential keys: %w", err)
	}
	return map[domain.Provider]driven.Connector{domain.ProviderS3: s3Connector, domain.ProviderSMB: smbConnector}, keyring, nil
}
