package cli

import (
	"testing"

	"github.com/beewii/rag/internal/config"
)

func TestConsoleModesMountThePlatformPluginConsoleInStandaloneOnly(t *testing.T) {
	for name, test := range map[string]struct {
		cfg                         config.Config
		standalone, platformPlugins bool
	}{
		"standalone":               {config.Config{DeploymentMode: config.DeploymentStandalone}, true, true},
		"managed, local resources": {config.Config{DeploymentMode: config.DeploymentManaged, ResourceOwnership: map[string]string{"member": "local", "organization_membership": "local"}}, true, false},
		"managed, local teams":     {config.Config{DeploymentMode: config.DeploymentManaged, ResourceOwnership: map[string]string{"team": "local"}}, false, false},
		"managed":                  {config.Config{DeploymentMode: config.DeploymentManaged}, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			if standalone, platformPlugins := consoleModes(test.cfg); standalone != test.standalone || platformPlugins != test.platformPlugins {
				t.Fatalf("consoleModes = %t, %t, want %t, %t", standalone, platformPlugins, test.standalone, test.platformPlugins)
			}
		})
	}
}
