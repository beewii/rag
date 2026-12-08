package cli

import (
	"errors"
	"log/slog"
	"testing"

	"github.com/beewii/rag/internal/adapter/driven/pluginhost"
	httpadapter "github.com/beewii/rag/internal/adapter/driving/http"
	"github.com/beewii/rag/pkg/pluginsdk"
)

func TestPluginUIMapsTheManagerErrors(t *testing.T) {
	if (pluginUI{}).host() != nil {
		t.Fatal("a missing manager is not a nil plugin host")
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
