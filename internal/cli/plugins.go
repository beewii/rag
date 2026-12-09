package cli

import (
	"context"
	"errors"
	"fmt"

	"github.com/beewii/rag/internal/adapter/driven/persistence"
	"github.com/beewii/rag/internal/adapter/driven/pluginhost"
	httpadapter "github.com/beewii/rag/internal/adapter/driving/http"
	"github.com/beewii/rag/pkg/pluginsdk"
)

// pluginUI hands the plugin manager and the role grants to the HTTP
// adapter, which knows only its own target and errors.
type pluginUI struct {
	manager *pluginhost.Manager
	grants  *persistence.PluginGrantStore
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
		infos[index] = httpadapter.PluginInfo{Name: plugin.Name, Version: plugin.Version, DisplayName: plugin.DisplayName, Description: plugin.Description, HasUI: plugin.HasUI, Manifest: plugin.Manifest}
	}
	return infos
}

func (p pluginUI) UITarget(ctx context.Context, name string, scope pluginsdk.Scope) (httpadapter.PluginTarget, error) {
	target, err := p.manager.UITarget(ctx, name, scope)
	switch {
	case errors.Is(err, pluginhost.ErrNotFound):
		return httpadapter.PluginTarget{}, fmt.Errorf("%w: %w", httpadapter.ErrPluginNotFound, err)
	case errors.Is(err, pluginhost.ErrUnavailable):
		return httpadapter.PluginTarget{}, fmt.Errorf("%w: %w", httpadapter.ErrPluginUnavailable, err)
	case err != nil:
		return httpadapter.PluginTarget{}, err
	}
	return httpadapter.PluginTarget{Port: target.Port, Token: target.Token, DisplayName: target.DisplayName, Manifest: target.Manifest}, nil
}

func (p pluginUI) GrantedPermissions(ctx context.Context, roles []string) (map[string][]string, error) {
	return p.grants.GrantedPermissions(ctx, roles)
}
