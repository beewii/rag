package cli

import (
	"context"
	"errors"
	"fmt"

	"github.com/beewii/rag/internal/adapter/driven/pluginhost"
	httpadapter "github.com/beewii/rag/internal/adapter/driving/http"
)

// pluginUI hands the plugin manager to the HTTP adapter, which knows only its
// own target and errors.
type pluginUI struct {
	manager *pluginhost.Manager
}

// host returns nil without a manager, so the HTTP adapter registers no plugin
// route.
func (p pluginUI) host() httpadapter.PluginHost {
	if p.manager == nil {
		return nil
	}
	return p
}

func (p pluginUI) List() []httpadapter.PluginInfo {
	plugins := p.manager.Plugins()
	infos := make([]httpadapter.PluginInfo, len(plugins))
	for index, plugin := range plugins {
		infos[index] = httpadapter.PluginInfo{Name: plugin.Name, Version: plugin.Version, DisplayName: plugin.DisplayName, Description: plugin.Description, HasUI: plugin.HasUI}
	}
	return infos
}

func (p pluginUI) UITarget(ctx context.Context, name string) (httpadapter.PluginTarget, error) {
	target, err := p.manager.UITarget(ctx, name)
	switch {
	case errors.Is(err, pluginhost.ErrNotFound):
		return httpadapter.PluginTarget{}, fmt.Errorf("%w: %w", httpadapter.ErrPluginNotFound, err)
	case errors.Is(err, pluginhost.ErrUnavailable):
		return httpadapter.PluginTarget{}, fmt.Errorf("%w: %w", httpadapter.ErrPluginUnavailable, err)
	case err != nil:
		return httpadapter.PluginTarget{}, err
	}
	return httpadapter.PluginTarget{Port: target.Port, Token: target.Token}, nil
}
