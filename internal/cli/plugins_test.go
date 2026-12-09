package cli

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/beewii/rag/internal/adapter/driven/pluginhost"
	httpadapter "github.com/beewii/rag/internal/adapter/driving/http"
	"github.com/beewii/rag/internal/config"
	"github.com/beewii/rag/pkg/pluginsdk"
)

func TestPluginUIMapsTheManagerErrors(t *testing.T) {
	if (pluginUI{}).host() != nil || (pluginUI{}).activations() != nil {
		t.Fatal("a missing manager is not a nil plugin host and activation")
	}
	manager := pluginhost.New(pluginhost.Options{Logger: slog.New(slog.DiscardHandler)})
	host := pluginUI{manager: manager}.host()
	if plugins := host.List(); len(plugins) != 0 {
		t.Fatalf("plugins = %v", plugins)
	}
	if _, err := host.UITarget(t.Context(), "missing", pluginsdk.ScopeTenant); !errors.Is(err, httpadapter.ErrPluginNotFound) || !errors.Is(err, pluginhost.ErrNotFound) {
		t.Fatalf("error = %v, want both not-found errors", err)
	}
}

func TestPluginsUninstallCommand(t *testing.T) {
	run := func(dir string, fail error) (string, []string, error) {
		var output strings.Builder
		var uninstalled []string
		command := New(Options{
			Out:        &output,
			Err:        io.Discard,
			LoadConfig: func() (config.Config, error) { return config.Config{PluginsDir: dir}, nil },
			UninstallPlugin: func(_ context.Context, _ config.Config, _ *slog.Logger, name string) error {
				uninstalled = append(uninstalled, name)
				return fail
			},
		})
		command.SetArgs([]string{"plugins", "uninstall", "example"})
		err := command.Execute()
		return output.String(), uninstalled, err
	}
	out, uninstalled, err := run("/srv/plugins", nil)
	if err != nil || out != "Plugin example ran its uninstall hook; remove it from the plugins directory.\n" || len(uninstalled) != 1 || uninstalled[0] != "example" {
		t.Fatalf("output = %q, uninstalled %v, %v", out, uninstalled, err)
	}
	if out, _, err := run("/srv/plugins", errors.New("hook failed")); err == nil || out != "" {
		t.Fatalf("a failed hook reported success: %q, %v", out, err)
	}
	if _, uninstalled, err := run("", nil); err == nil || len(uninstalled) != 0 {
		t.Fatalf("uninstall without a plugins directory: %v, %v", uninstalled, err)
	}
}

func TestTenantPluginNamesSkipsPlatformPlugins(t *testing.T) {
	plugins := []pluginhost.Plugin{
		{Name: "audit", Manifest: pluginsdk.Manifest{Scope: pluginsdk.ScopePlatform}},
		{Name: "reports", Manifest: pluginsdk.Manifest{Scope: pluginsdk.ScopeTenant}},
	}
	if names := tenantPluginNames(plugins); len(names) != 1 || names[0] != "reports" {
		t.Fatalf("names = %v", names)
	}
}
