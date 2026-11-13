package cli

import (
	"fmt"

	"github.com/beewii/rag/internal/adapter/driven/netguard"
	"github.com/beewii/rag/internal/adapter/driven/s3"
	"github.com/beewii/rag/internal/adapter/driven/smb"
	"github.com/beewii/rag/internal/config"
	"github.com/beewii/rag/internal/core/sources/credential"
	"github.com/beewii/rag/internal/core/sources/domain"
	"github.com/beewii/rag/internal/core/sources/port/driven"
	"github.com/beewii/rag/internal/core/sources/service"
)

// newSources composes the sources use cases over a store: the S3 and SMB
// connectors dial through the network policy of RAG_SOURCE_ALLOWED_NETWORKS,
// and the keyring is nil without RAG_SOURCE_CREDENTIAL_KEY, which leaves
// sources usable and credentials unavailable.
func newSources(cfg config.Config, store driven.Store) (*service.Sources, error) {
	connectors, keyring, err := sourceConnectors(cfg)
	if err != nil {
		return nil, err
	}
	sources, err := service.New(store, keyring, connectors, cfg.SourceTestTimeout)
	if err != nil {
		return nil, fmt.Errorf("configure sources: %w", err)
	}
	return sources, nil
}

// sourceConnectors builds the connectors and the credential keyring that
// serve and the worker share.
func sourceConnectors(cfg config.Config) (map[domain.Provider]driven.Connector, *credential.Keyring, error) {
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
