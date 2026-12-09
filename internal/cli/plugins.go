package cli

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"

	"github.com/beewii/rag/internal/adapter/driven/persistence"
	"github.com/beewii/rag/internal/adapter/driven/pluginhost"
	httpadapter "github.com/beewii/rag/internal/adapter/driving/http"
	"github.com/beewii/rag/internal/config"
	plugindomain "github.com/beewii/rag/internal/core/plugins/domain"
	pluginsvc "github.com/beewii/rag/internal/core/plugins/service"
	"github.com/beewii/rag/pkg/pluginsdk"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/spf13/cobra"
)

// pluginUI hands the plugin manager and the role grants to the HTTP
// adapter, which knows only its own target and errors.
type pluginUI struct {
	manager    *pluginhost.Manager
	grants     *persistence.PluginGrantStore
	activation *pluginsvc.Service
	events     *pluginsvc.Dispatcher
}

// slots returns nil without a manager, so no page renders a slot.
func (p pluginUI) slots() httpadapter.PluginSlots {
	if p.manager == nil {
		return nil
	}
	return pluginSlots{p.manager}
}

// eventStatuses returns nil without a dispatcher, so the platform console
// shows no delivery.
func (p pluginUI) eventStatuses() httpadapter.PluginEventStatuses {
	if p.events == nil {
		return nil
	}
	return p.events
}

// activations returns nil without a manager, so no tenant plugin serves.
func (p pluginUI) activations() httpadapter.PluginActivation {
	if p.manager == nil {
		return nil
	}
	return p.activation
}

// pluginHooks hands the plugin manager to the activation service, which the
// manager itself needs first: the manager is set once built, before it
// starts.
type pluginHooks struct{ *pluginhost.Manager }

// newPluginRuntime builds the activation service and the plugin manager over
// an application pool, and starts the manager. Only serve passes tenancy, so
// no other command lets a plugin administer tenants.
func newPluginRuntime(ctx context.Context, cfg config.Config, logger *slog.Logger, pool *pgxpool.Pool, tenancy pluginhost.Tenancy) (*pluginsvc.Service, *pluginhost.Manager, error) {
	activation, manager, err := newPluginManager(cfg, logger, pool, tenancy)
	if err != nil {
		return nil, nil, err
	}
	if err := manager.Start(ctx); err != nil {
		return nil, nil, err
	}
	return activation, manager, nil
}

// newPluginManager builds the activation service and the plugin manager over
// an application pool, without starting a plugin.
func newPluginManager(cfg config.Config, logger *slog.Logger, pool *pgxpool.Pool, tenancy pluginhost.Tenancy) (*pluginsvc.Service, *pluginhost.Manager, error) {
	secretKey := cfg.PluginsSecretKeyBytes()
	settings, err := persistence.NewPluginSettingsStore(pool, secretKey)
	if err != nil {
		return nil, nil, err
	}
	hooks := &pluginHooks{}
	activation, err := pluginsvc.New(persistence.NewPluginActivationStore(pool), hooks, logger)
	if err != nil {
		return nil, nil, err
	}
	manager := pluginhost.New(pluginhost.Options{Dir: cfg.PluginsDir, Env: cfg.PluginEnv, StartTimeout: cfg.PluginsStartTimeout, RestartCooldown: cfg.PluginsRestartCooldown, MemLimit: cfg.PluginsMemLimit, LogLevel: cfg.LogLevel, Logger: logger, Settings: settings, SecretsEnabled: len(secretKey) > 0, Activations: activation, Grants: persistence.NewPluginGrantStore(pool), Tenancy: tenancy, Ownership: cfg.Ownership()})
	hooks.Manager = manager
	return activation, manager, nil
}

// tenantPluginNames lists the tenant plugins among plugins.
func tenantPluginNames(plugins []pluginhost.Plugin) []string {
	var names []string
	for _, plugin := range plugins {
		if plugin.Manifest.Scope == pluginsdk.ScopeTenant {
			names = append(names, plugin.Name)
		}
	}
	return names
}

func newPluginsCommand(options Options) *cobra.Command {
	root := &cobra.Command{Use: "plugins", Short: "Maintain the installed plugins", Args: cobra.NoArgs}
	root.AddCommand(&cobra.Command{
		Use:   "uninstall PLUGIN",
		Short: "Tell a plugin it is being uninstalled",
		Long: "Starts PLUGIN alone from RAG_PLUGINS_DIR, with PLUGIN_LIFECYCLE=uninstall, calls its OnUninstall hook and stops it. " +
			"Run it with the servers and workers stopped, then remove the plugin from the directory. " +
			"The data RAG keeps for the plugin (settings, grants, offers and activations) stays.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := options.LoadConfig()
			if err != nil {
				return err
			}
			if cfg.PluginsDir == "" {
				return errors.New("RAG_PLUGINS_DIR is not set")
			}
			if err := options.UninstallPlugin(cmd.Context(), cfg, newLogger(cfg, options.Err), args[0]); err != nil {
				return err
			}
			_, err = fmt.Fprintf(options.Out, "Plugin %s ran its uninstall hook; remove it from the plugins directory.\n", args[0])
			return err
		},
	})
	return root
}

func uninstallPlugin(ctx context.Context, cfg config.Config, logger *slog.Logger, name string) error {
	pool, err := persistence.Open(ctx, cfg.DatabaseURL, cfg.DatabaseMaxConns)
	if err != nil {
		return err
	}
	defer pool.Close()
	_, manager, err := newPluginManager(cfg, logger, pool, nil)
	if err != nil {
		return err
	}
	return manager.Uninstall(ctx, name)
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

// pluginEvents hands the plugin manager to the event dispatcher, which knows
// only its own events and errors.
type pluginEvents struct{ manager *pluginhost.Manager }

func (p pluginEvents) Subscription(name string) (plugindomain.Subscription, bool) {
	subscription, ok := p.manager.Subscription(name)
	return plugindomain.Subscription{EventTypes: subscription.EventTypes, Platform: subscription.Platform}, ok
}

func (p pluginEvents) DeliverEvent(ctx context.Context, name string, platform bool, event plugindomain.Event) error {
	scope := pluginsdk.ScopeTenant
	if platform {
		scope = pluginsdk.ScopePlatform
	}
	err := p.manager.HandleEvent(ctx, name, scope, pluginhost.Event{ID: event.ID, Sequence: event.Sequence, Type: event.Type, TenantID: event.TenantID,
		ResourceType: event.ResourceType, ResourceKey: event.ResourceKey, ETag: event.ETag, OccurredAt: event.OccurredAt})
	switch {
	case errors.Is(err, pluginhost.ErrUndeclared):
		return fmt.Errorf("%w: %w", plugindomain.ErrNotSubscribed, err)
	case errors.Is(err, pluginhost.ErrUnavailable), errors.Is(err, pluginhost.ErrNotFound):
		return fmt.Errorf("%w: %w", plugindomain.ErrPluginUnavailable, err)
	}
	return err
}

// pluginSlots hands the plugin manager to the HTTP adapter for the slots of
// its pages.
type pluginSlots struct{ manager *pluginhost.Manager }

func (p pluginSlots) RenderSlot(ctx context.Context, name string, request httpadapter.PluginSlotRequest) (string, error) {
	return p.manager.RenderSlot(ctx, name, pluginhost.SlotRequest{Slot: request.Slot, TenantID: request.TenantID, UserID: request.UserID,
		OrganizationSlug: request.OrganizationSlug, Locale: request.Locale, Permissions: request.Permissions})
}

// startEventDispatchers runs one delivery loop for each loaded plugin that
// subscribes to events, and returns the function that stops them and waits
// for them, which runs before the plugins and the pool stop.
func startEventDispatchers(ctx context.Context, dispatcher *pluginsvc.Dispatcher, plugins []pluginhost.Plugin, logger *slog.Logger) func() {
	ctx, cancel := context.WithCancel(ctx)
	var loops sync.WaitGroup
	for _, plugin := range plugins {
		if len(plugin.Manifest.EventTypes) == 0 {
			continue
		}
		loops.Go(func() {
			if err := dispatcher.Run(ctx, plugin.Name); err != nil {
				logger.ErrorContext(ctx, "plugin event delivery stopped", "plugin", plugin.Name, "error", err)
			}
		})
	}
	return func() {
		cancel()
		loops.Wait()
	}
}
