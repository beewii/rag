package cli

import (
	"bytes"
	"encoding/base64"
	"strings"
	"testing"
	"time"

	"github.com/beewii/rag/internal/adapter/driven/persistence"
	"github.com/beewii/rag/internal/config"
	"github.com/beewii/rag/internal/core/sources/domain"
)

func TestNewSourcesServesBothProvidersWithAndWithoutAKey(t *testing.T) {
	key := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32))
	base := config.Config{SourceTestTimeout: 10 * time.Second, SourceDialTimeout: 5 * time.Second, SourceAllowedNetworks: []string{"10.0.0.0/8"}}
	for name, tc := range map[string]struct {
		key  string
		keys bool
	}{"without a key": {"", false}, "with a key": {"current:" + key, true}} {
		cfg := base
		cfg.SourceCredentialKey = tc.key
		sources, err := newSources(cfg, persistence.NewSourceStore(nil), nil, nil)
		if err != nil {
			t.Fatalf("%s: newSources() error = %v", name, err)
		}
		if got := sources.Providers(); len(got) != 2 || got[0] != domain.ProviderS3 || got[1] != domain.ProviderSMB {
			t.Errorf("%s: providers = %v", name, got)
		}
		if sources.CredentialsAvailable() != tc.keys {
			t.Errorf("%s: CredentialsAvailable() = %v", name, sources.CredentialsAvailable())
		}
	}
}

func TestNewSourcesRefusesAnUnusableConfiguration(t *testing.T) {
	store := persistence.NewSourceStore(nil)
	for name, tc := range map[string]struct {
		cfg  config.Config
		want string
	}{
		"malformed network": {config.Config{SourceTestTimeout: time.Second, SourceDialTimeout: time.Second, SourceAllowedNetworks: []string{"files.internal"}}, "source allowed network"},
		"no dial timeout":   {config.Config{SourceTestTimeout: time.Second}, "S3 connector"},
		"no test timeout":   {config.Config{SourceDialTimeout: time.Second}, "configure sources"},
		"malformed key":     {config.Config{SourceTestTimeout: time.Second, SourceDialTimeout: time.Second, SourceCredentialKey: "current:short"}, "source credential keys"},
	} {
		if _, err := newSources(tc.cfg, store, nil, nil); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: newSources() error = %v, want %q", name, err, tc.want)
		}
	}
}
