package pluginhost

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"

	goplugin "github.com/hashicorp/go-plugin"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/beewii/rag/pkg/pluginsdk"
	"github.com/beewii/rag/pkg/pluginsdk/pluginv1"
)

var (
	// ErrNotFound reports an unknown plugin or one that serves no UI.
	ErrNotFound = errors.New("plugin not found")
	// ErrUnavailable reports a plugin that is not running and cannot be
	// restarted now.
	ErrUnavailable = errors.New("plugin unavailable")
	// ErrUndeclared reports an event type, slot or extension service the
	// running process of a plugin does not declare.
	ErrUndeclared = errors.New("not declared by the plugin")
)

// Options configure a Manager. Logger is required. Settings backs the Host
// service; SecretsEnabled reports that its secret methods have a key.
// Activations tells the Host service which tenants a tenant plugin serves:
// without it, a tenant plugin reaches no tenant setting. Grants, when set,
// records the default grants of every plugin process before it is served.
// Env holds the own variables of each plugin by plugin name, then by variable
// name.
type Options struct {
	Dir             string
	Env             map[string]map[string]string
	StartTimeout    time.Duration
	RestartCooldown time.Duration
	MemLimit        string
	LogLevel        slog.Level
	Logger          *slog.Logger
	Settings        Settings
	SecretsEnabled  bool
	Activations     Activations
	Grants          Grants
	// Tenancy serves the tenancy commands of platform plugins, for the
	// resources Ownership maps to local; nil answers them Unimplemented, as
	// in a process that serves no page.
	Tenancy   Tenancy
	Ownership map[string]string
}

// Activations reports whether a tenant plugin serves a tenant: offered to it
// and enabled by it.
type Activations interface {
	Active(ctx context.Context, tenantID, plugin string) (bool, error)
}

// hookTimeout bounds one lifecycle hook call.
const hookTimeout = 20 * time.Second

// Grants records the default roles of the permissions a plugin declares,
// keyed by permission, and never removes a grant.
type Grants interface {
	SeedDefaultGrants(ctx context.Context, plugin string, defaults map[string][]string) error
}

// Plugin describes a loaded plugin.
type Plugin struct {
	Name        string
	Version     string
	DisplayName string
	Description string
	HasUI       bool
	// Manifest is what the plugin declares, validated on load; the HTTP
	// adapter mounts its consoles and anonymous routes from it.
	Manifest pluginsdk.Manifest
}

// Target is where the UI of a running plugin listens, on 127.0.0.1, and the
// token each request to it must carry.
type Target struct {
	Port  uint32
	Token string
	// DisplayName and Manifest are those the process serving the target
	// describes itself with, never those of a previous process.
	DisplayName string
	Manifest    pluginsdk.Manifest
}

// Manager runs the plugins of one directory.
type Manager struct {
	options Options

	mu      sync.Mutex
	root    string
	entries map[string]*entry
	started bool
	closed  bool
}

// entry is one plugin. restart serializes restarts, which can last a whole
// start timeout; mu guards the fields only briefly, so Plugins and Shutdown
// never wait for a restart.
type entry struct {
	restart sync.Mutex
	mu      sync.Mutex
	plugin  Plugin
	client  *goplugin.Client
	rpc     pluginv1.PluginClient
	// conn carries the extension services of the process.
	conn     grpc.ClientConnInterface
	target   Target
	launched time.Time
}

func (e *entry) state() (Plugin, *goplugin.Client, Target) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.plugin, e.client, e.target
}

// process is what one plugin process serves.
type process struct {
	plugin Plugin
	client *goplugin.Client
	rpc    pluginv1.PluginClient
	conn   grpc.ClientConnInterface
}

func (e *entry) process() process {
	e.mu.Lock()
	defer e.mu.Unlock()
	return process{plugin: e.plugin, client: e.client, rpc: e.rpc, conn: e.conn}
}

func New(options Options) *Manager {
	return &Manager{options: options, entries: map[string]*entry{}}
}

// Start launches every plugin found in the directory, once. An unreadable
// directory, or one writable by group or others, is an error. Start stops
// launching when ctx is done.
func (m *Manager) Start(ctx context.Context) error {
	m.mu.Lock()
	if m.started || m.closed {
		m.mu.Unlock()
		return errors.New("plugin manager already started or shut down")
	}
	m.started = true
	m.mu.Unlock()
	logger := m.options.Logger
	root, candidates, err := scan(m.options.Dir, logger)
	if errors.Is(err, fs.ErrNotExist) {
		logger.WarnContext(ctx, "plugins directory not found, no plugin loaded", "dir", m.options.Dir)
		m.warnUnusedEnv(ctx, nil)
		return nil
	}
	if err != nil {
		return fmt.Errorf("scan plugins directory: %w", err)
	}
	if len(candidates) == 0 {
		logger.WarnContext(ctx, "no plugin found", "dir", m.options.Dir)
	}
	m.warnUnusedEnv(ctx, candidates)
	m.mu.Lock()
	m.root = root
	m.mu.Unlock()
	for _, found := range candidates {
		if ctx.Err() != nil || m.isClosed() {
			return nil
		}
		// The checks of the scan are repeated just before the launch: an
		// earlier plugin's handshake can take a whole start timeout.
		if err := checkDirectory(root); err != nil {
			// The plugins already launched would outlive a failed Start.
			m.Shutdown()
			return err
		}
		name := found.name
		found, err := inspect(root, name)
		if err != nil {
			logger.WarnContext(ctx, "plugin skipped", "plugin", name, "reason", err.Error())
			continue
		}
		started := time.Now()
		loaded, err := m.launch(ctx, found)
		if err != nil {
			logger.WarnContext(ctx, "plugin not loaded", "plugin", found.name, "error", err)
			continue
		}
		loaded.launched = started
		plugin := loaded.plugin
		m.mu.Lock()
		closed := m.closed
		if !closed {
			m.entries[found.name] = loaded
		}
		m.mu.Unlock()
		if closed {
			loaded.client.Kill()
			return nil
		}
		logger.InfoContext(ctx, "plugin loaded", "plugin", found.name, "version", plugin.Version, "ui", plugin.HasUI)
	}
	return nil
}

// Plugins lists the loaded plugins by name.
func (m *Manager) Plugins() []Plugin {
	m.mu.Lock()
	entries := make([]*entry, 0, len(m.entries))
	for _, loaded := range m.entries {
		entries = append(entries, loaded)
	}
	m.mu.Unlock()
	plugins := make([]Plugin, 0, len(entries))
	for _, loaded := range entries {
		plugin, _, _ := loaded.state()
		plugin.Manifest = plugin.Manifest.Clone()
		plugins = append(plugins, plugin)
	}
	slices.SortFunc(plugins, func(a, b Plugin) int { return strings.Compare(a.Name, b.Name) })
	return plugins
}

// UITarget returns the UI of a plugin, restarting the plugin first when its
// process has exited and the restart cooldown, counted from its previous
// start attempt, has elapsed. A plugin of another scope than scope is
// ErrNotFound, like an unknown one; the scope is checked on the process that
// owns the target, before and after a restart.
func (m *Manager) UITarget(ctx context.Context, name string, scope pluginsdk.Scope) (Target, error) {
	m.mu.Lock()
	loaded, root := m.entries[name], m.root
	m.mu.Unlock()
	if loaded == nil {
		return Target{}, ErrNotFound
	}
	loaded.restart.Lock()
	defer loaded.restart.Unlock()
	plugin, client, target := loaded.state()
	if !plugin.HasUI {
		return Target{}, ErrNotFound
	}
	// Without a live process of its own, a request of another scope learns
	// nothing: it gets ErrNotFound, never ErrUnavailable.
	unavailable := func() error {
		if plugin.Manifest.Scope != scope {
			return ErrNotFound
		}
		return ErrUnavailable
	}
	// A request cancelled while it waited gets no target and must not use up
	// the cooldown.
	if ctx.Err() != nil {
		return Target{}, unavailable()
	}
	// The scope of an exited process says nothing of its replacement, which
	// a request from either mount may start: a live process, or the
	// restarted one, decides.
	if !client.Exited() {
		if plugin.Manifest.Scope != scope {
			return Target{}, ErrNotFound
		}
		target.DisplayName, target.Manifest = plugin.DisplayName, plugin.Manifest.Clone()
		return target, nil
	}
	if err := m.revive(ctx, name, root, loaded); err != nil {
		return Target{}, unavailable()
	}
	plugin, _, target = loaded.state()
	if !plugin.HasUI || plugin.Manifest.Scope != scope {
		return Target{}, ErrNotFound
	}
	target.DisplayName, target.Manifest = plugin.DisplayName, plugin.Manifest.Clone()
	return target, nil
}

// revive restarts the exited process of loaded, at most once per restart
// cooldown counted from its previous start attempt; the caller holds
// loaded.restart. It returns ErrUnavailable when the process stays down.
func (m *Manager) revive(ctx context.Context, name, root string, loaded *entry) error {
	if m.isClosed() || time.Since(loaded.launched) < m.options.RestartCooldown {
		return ErrUnavailable
	}
	loaded.launched = time.Now()
	logger := m.options.Logger
	logger.WarnContext(ctx, "plugin exited, restarting", "plugin", name)
	err := checkDirectory(root)
	var found candidate
	if err == nil {
		found, err = inspect(root, name)
	}
	if err != nil {
		logger.WarnContext(ctx, "plugin not restarted", "plugin", name, "error", err)
		return ErrUnavailable
	}
	// The restart serves every caller waiting on loaded.restart and has used
	// up the cooldown, so the caller that started it must not cancel it; the
	// start timeout still bounds it.
	restarted, err := m.launch(context.WithoutCancel(ctx), found)
	if err != nil {
		logger.WarnContext(ctx, "plugin not restarted", "plugin", name, "error", err)
		return ErrUnavailable
	}
	_, client, _ := loaded.state()
	client.Kill()
	// Shutdown sets closed before it takes mu, so a client published here
	// after the check is killed by Shutdown.
	loaded.mu.Lock()
	m.mu.Lock()
	closed := m.closed
	m.mu.Unlock()
	if !closed {
		loaded.plugin, loaded.client, loaded.rpc, loaded.conn, loaded.target = restarted.plugin, restarted.client, restarted.rpc, restarted.conn, restarted.target
	}
	loaded.mu.Unlock()
	if closed {
		restarted.client.Kill()
		return ErrUnavailable
	}
	logger.InfoContext(ctx, "plugin restarted", "plugin", name)
	return nil
}

// running returns the process of a plugin, restarting it first when it has
// exited and the restart cooldown has elapsed, as UITarget does.
func (m *Manager) running(ctx context.Context, name string) (process, error) {
	m.mu.Lock()
	loaded, root := m.entries[name], m.root
	m.mu.Unlock()
	if loaded == nil {
		return process{}, ErrNotFound
	}
	loaded.restart.Lock()
	defer loaded.restart.Unlock()
	if ctx.Err() != nil {
		return process{}, ErrUnavailable
	}
	if current := loaded.process(); !current.client.Exited() {
		return current, nil
	}
	if err := m.revive(ctx, name, root, loaded); err != nil {
		return process{}, err
	}
	return loaded.process(), nil
}

func (m *Manager) isClosed() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.closed
}

// Shutdown stops every plugin concurrently, without waiting for a restart in
// progress, which kills its own child. Later starts and restarts are refused.
func (m *Manager) Shutdown() {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.closed = true
	entries := make([]*entry, 0, len(m.entries))
	for _, loaded := range m.entries {
		entries = append(entries, loaded)
	}
	m.mu.Unlock()
	var stopping sync.WaitGroup
	for _, loaded := range entries {
		stopping.Go(func() {
			loaded.mu.Lock()
			defer loaded.mu.Unlock()
			loaded.client.Kill()
		})
	}
	stopping.Wait()
	m.options.Logger.Info("plugins stopped", "count", len(entries))
}

// warnUnusedEnv logs, by plugin name only, the variables of a plugin that is
// not among candidates.
func (m *Manager) warnUnusedEnv(ctx context.Context, candidates []candidate) {
	for _, name := range slices.Sorted(maps.Keys(m.options.Env)) {
		if !slices.ContainsFunc(candidates, func(found candidate) bool { return found.name == name }) {
			m.options.Logger.WarnContext(ctx, "plugin variables ignored, no plugin has their name", "plugin", name)
		}
	}
}

// launch starts one plugin and runs Describe and Initialize under the start
// timeout. ctx bounds only these calls: the child outlives it.
func (m *Manager) launch(ctx context.Context, found candidate) (*entry, error) {
	return m.launchFor(ctx, found, "")
}

// launchFor starts one plugin, for a lifecycle operation when lifecycle is
// set: it is then passed to the plugin as pluginsdk.LifecycleEnv.
func (m *Manager) launchFor(ctx context.Context, found candidate, lifecycle string) (*entry, error) {
	cmd := exec.Command(found.path)
	cmd.Env = pluginEnv(m.options.LogLevel, m.options.MemLimit, m.options.Env[found.name], lifecycle)
	bindToHost(cmd)
	client := goplugin.NewClient(&goplugin.ClientConfig{
		HandshakeConfig: pluginsdk.Handshake(),
		// The protocol versions the host accepts. go-plugin refuses a plugin
		// built for any other version before the host dispenses it.
		VersionedPlugins: map[int]goplugin.PluginSet{pluginsdk.ProtocolVersion: pluginsdk.Plugins()},
		Cmd:              cmd,
		AllowedProtocols: []goplugin.Protocol{goplugin.ProtocolGRPC},
		AutoMTLS:         true,
		SkipHostEnv:      true,
		StartTimeout:     m.options.StartTimeout,
		Logger:           pluginLogger(m.options.Logger, found.name, m.options.LogLevel),
	})
	host := &hostServer{plugin: found.name, settings: m.options.Settings, secrets: m.options.SecretsEnabled, activations: m.options.Activations, logger: m.options.Logger, tenancy: m.options.Tenancy, ownership: m.options.Ownership}
	loaded, err := handshake(ctx, client, host, m.options.StartTimeout)
	// A lifecycle operation serves nothing, so it records no grant.
	if err == nil && lifecycle == "" {
		err = m.seedGrants(ctx, loaded.plugin)
	}
	if err != nil {
		client.Kill()
		return nil, err
	}
	return loaded, nil
}

// seedGrants records the default grants of a process before it is served,
// so a permission it declares never answers before its defaults exist.
func (m *Manager) seedGrants(ctx context.Context, plugin Plugin) error {
	if m.options.Grants == nil || len(plugin.Manifest.Permissions) == 0 {
		return nil
	}
	defaults := map[string][]string{}
	for _, permission := range plugin.Manifest.Permissions {
		defaults[permission.Key] = permission.DefaultRoles
	}
	ctx, cancel := context.WithTimeout(ctx, m.options.StartTimeout)
	defer cancel()
	if err := m.options.Grants.SeedDefaultGrants(ctx, plugin.Name, defaults); err != nil {
		return fmt.Errorf("seed default grants: %w", err)
	}
	return nil
}

// handshake serves host only once the plugin has described itself under the
// name host is bound to.
func handshake(ctx context.Context, client *goplugin.Client, host *hostServer, timeout time.Duration) (*entry, error) {
	name := host.plugin
	protocol, err := client.Client()
	if err != nil {
		return nil, fmt.Errorf("start: %w", err)
	}
	raw, err := protocol.Dispense(pluginsdk.PluginKey)
	if err != nil {
		return nil, fmt.Errorf("dispense: %w", err)
	}
	plugin, ok := raw.(*pluginsdk.Client)
	if !ok {
		return nil, fmt.Errorf("unexpected plugin client %T", raw)
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	descriptor, err := plugin.Plugin.Describe(ctx, &pluginv1.DescribeRequest{})
	if err != nil {
		return nil, fmt.Errorf("describe: %w", err)
	}
	if descriptor.GetName() != name {
		return nil, fmt.Errorf("the plugin describes itself as %q, not as its file name", descriptor.GetName())
	}
	// The declaration is checked before the Host service starts for it.
	if err := validateManifest(descriptor); err != nil {
		return nil, fmt.Errorf("manifest: %w", err)
	}
	if err := refuseUnserved(descriptor); err != nil {
		return nil, fmt.Errorf("manifest: %w", err)
	}
	manifest := pluginsdk.ManifestFromProto(descriptor)
	// The scope decides which tenants the Host service serves the plugin,
	// so it is set before the service starts.
	host.scope = manifest.Scope
	host.commands = map[string]bool{}
	for _, command := range manifest.Commands {
		host.commands[command] = true
	}
	brokerID := plugin.Broker.NextId()
	go plugin.Broker.AcceptAndServe(brokerID, func(options []grpc.ServerOption) *grpc.Server {
		server := grpc.NewServer(options...)
		pluginv1.RegisterHostServer(server, host)
		return server
	})
	token := rand.Text()
	response, err := plugin.Plugin.Initialize(ctx, &pluginv1.InitializeRequest{HostBrokerId: brokerID, UiToken: token})
	if err != nil {
		return nil, fmt.Errorf("initialize: %w", err)
	}
	if response.GetUiPort() > 65535 {
		return nil, fmt.Errorf("initialize: UI port %d is not a TCP port", response.GetUiPort())
	}
	if err := validateRoutesPort(descriptor, response.GetUiPort()); err != nil {
		return nil, fmt.Errorf("manifest: %w", err)
	}
	return &entry{
		plugin: Plugin{
			Name:        descriptor.GetName(),
			Version:     descriptor.GetVersion(),
			DisplayName: descriptor.GetDisplayName(),
			Description: descriptor.GetDescription(),
			HasUI:       response.GetUiPort() != 0,
			Manifest:    manifest,
		},
		client: client,
		rpc:    plugin.Plugin,
		conn:   plugin.Conn,
		target: Target{Port: response.GetUiPort(), Token: token},
	}, nil
}

// OnEnable calls the OnEnable hook of a running tenant plugin.
func (m *Manager) OnEnable(ctx context.Context, name, tenantID string) error {
	return m.hook(ctx, name, pluginsdk.ScopeTenant, func(ctx context.Context, rpc pluginv1.PluginClient) error {
		_, err := rpc.OnEnable(ctx, &pluginv1.OnEnableRequest{TenantId: tenantID})
		return err
	})
}

// OnDisable calls the OnDisable hook of a running tenant plugin.
func (m *Manager) OnDisable(ctx context.Context, name, tenantID string) error {
	return m.hook(ctx, name, pluginsdk.ScopeTenant, func(ctx context.Context, rpc pluginv1.PluginClient) error {
		_, err := rpc.OnDisable(ctx, &pluginv1.OnDisableRequest{TenantId: tenantID})
		return err
	})
}

// OnTenantPurge calls the OnTenantPurge hook of the listed tenant plugins and
// of every platform plugin, one after the other. A failure is logged and
// never stops the others.
func (m *Manager) OnTenantPurge(ctx context.Context, tenantID string, tenantPlugins []string) {
	for _, plugin := range m.Plugins() {
		if plugin.Manifest.Scope == pluginsdk.ScopeTenant && !slices.Contains(tenantPlugins, plugin.Name) {
			continue
		}
		err := m.hook(ctx, plugin.Name, plugin.Manifest.Scope, func(ctx context.Context, rpc pluginv1.PluginClient) error {
			_, err := rpc.OnTenantPurge(ctx, &pluginv1.OnTenantPurgeRequest{TenantId: tenantID})
			return err
		})
		if err != nil {
			m.options.Logger.WarnContext(ctx, "plugin tenant purge hook failed", "plugin", plugin.Name, "tenant_id", tenantID, "error", err)
		}
	}
}

// hook calls one lifecycle hook of a running plugin of scope under
// hookTimeout. A plugin whose process exited is ErrUnavailable: a hook never
// restarts it. A plugin built without the hook answers Unimplemented, which
// counts as success.
func (m *Manager) hook(ctx context.Context, name string, scope pluginsdk.Scope, call func(context.Context, pluginv1.PluginClient) error) error {
	m.mu.Lock()
	loaded := m.entries[name]
	m.mu.Unlock()
	if loaded == nil {
		return ErrNotFound
	}
	loaded.mu.Lock()
	plugin, client, rpc := loaded.plugin, loaded.client, loaded.rpc
	loaded.mu.Unlock()
	if plugin.Manifest.Scope != scope {
		return ErrNotFound
	}
	if client.Exited() {
		return ErrUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, hookTimeout)
	defer cancel()
	if err := call(ctx, rpc); err != nil && status.Code(err) != codes.Unimplemented {
		return err
	}
	return nil
}

// EventSubscription is what the running process of a plugin subscribes
// to, and whether it serves every tenant.
type EventSubscription struct {
	EventTypes []string
	Platform   bool
}

// Subscription returns the event types the current process of a loaded
// plugin declares; false for a plugin that is not loaded.
func (m *Manager) Subscription(name string) (EventSubscription, bool) {
	m.mu.Lock()
	loaded := m.entries[name]
	m.mu.Unlock()
	if loaded == nil {
		return EventSubscription{}, false
	}
	plugin := loaded.process().plugin
	return EventSubscription{EventTypes: slices.Clone(plugin.Manifest.EventTypes), Platform: plugin.Manifest.Scope == pluginsdk.ScopePlatform}, true
}

// Event is one change the host hands a plugin, identifiers only.
type Event struct {
	ID           string
	Sequence     int64
	Type         string
	TenantID     string
	ResourceType string
	ResourceKey  []byte
	ETag         string
	OccurredAt   time.Time
}

// HandleEvent hands event to the plugin under ctx, restarting an exited
// process as UITarget does. The caller checked the tenant against scope: a
// process restarted with another scope is ErrNotFound. A process that does
// not declare the event type is ErrUndeclared, and one that cannot run
// ErrUnavailable. A plugin built without the call answers Unimplemented,
// which counts as delivered.
func (m *Manager) HandleEvent(ctx context.Context, name string, scope pluginsdk.Scope, event Event) error {
	current, err := m.running(ctx, name)
	if err != nil {
		return err
	}
	if current.plugin.Manifest.Scope != scope {
		return fmt.Errorf("plugin %s changed scope: %w", name, ErrNotFound)
	}
	if !slices.Contains(current.plugin.Manifest.EventTypes, event.Type) {
		return fmt.Errorf("event type %s: %w", event.Type, ErrUndeclared)
	}
	_, err = current.rpc.HandleEvent(ctx, &pluginv1.HandleEventRequest{
		Id:                   event.ID,
		Sequence:             event.Sequence,
		Type:                 event.Type,
		TenantId:             event.TenantID,
		ResourceType:         event.ResourceType,
		ResourceKey:          string(event.ResourceKey),
		Etag:                 event.ETag,
		OccurredAtUnixMicros: event.OccurredAt.UnixMicro(),
	})
	if err != nil && status.Code(err) != codes.Unimplemented {
		return err
	}
	return nil
}

// SlotRequest is the page a slot renders into.
type SlotRequest struct {
	Slot             string
	TenantID         string
	UserID           string
	OrganizationSlug string
	Locale           string
	Permissions      []string
}

// RenderSlot asks a running tenant plugin for the HTML of a slot it
// declares, under ctx, if request.Permissions hold the permission the slot
// of the running process requires. It never restarts an exited process,
// which a page cannot wait for: ErrUnavailable. A plugin of another scope is
// ErrNotFound, a slot it does not declare ErrUndeclared.
func (m *Manager) RenderSlot(ctx context.Context, name string, request SlotRequest) (string, error) {
	m.mu.Lock()
	loaded := m.entries[name]
	m.mu.Unlock()
	if loaded == nil {
		return "", ErrNotFound
	}
	current := loaded.process()
	if current.plugin.Manifest.Scope != pluginsdk.ScopeTenant {
		return "", ErrNotFound
	}
	index := slices.IndexFunc(current.plugin.Manifest.Slots, func(slot pluginsdk.Slot) bool { return slot.Name == request.Slot })
	if index < 0 {
		return "", fmt.Errorf("slot %s: %w", request.Slot, ErrUndeclared)
	}
	// The caller checked the manifest it listed; a restart may have made
	// the slot stricter since.
	if permission := current.plugin.Manifest.Slots[index].Permission; permission != "" && !slices.Contains(request.Permissions, permission) {
		return "", fmt.Errorf("slot %s needs permission %s", request.Slot, permission)
	}
	if current.client.Exited() {
		return "", ErrUnavailable
	}
	response, err := current.rpc.RenderSlot(ctx, &pluginv1.RenderSlotRequest{
		Slot:             request.Slot,
		TenantId:         request.TenantID,
		UserId:           request.UserID,
		OrganizationSlug: request.OrganizationSlug,
		Locale:           request.Locale,
		Permissions:      slices.Clone(request.Permissions),
	})
	if err != nil {
		return "", err
	}
	return response.GetHtml(), nil
}

// Extension returns the connection on which the running process of a
// plugin serves service, an extension service its manifest declares,
// restarting an exited process as UITarget does. The connection belongs to
// that process: a caller asks again for every call, so a restarted process
// and a manifest that stopped declaring the service are seen. It returns the
// plugin as that process describes it, whose scope a restart may have
// changed. It checks no tenant: the adapter of a tenant plugin's extension
// point checks the activation of the plugin it returns before each call.
func (m *Manager) Extension(ctx context.Context, name, service string) (Plugin, grpc.ClientConnInterface, error) {
	current, err := m.running(ctx, name)
	if err != nil {
		return Plugin{}, nil, err
	}
	return current.extension(service)
}

// RunningExtension is Extension for a caller that cannot wait for a restart,
// as a page listing what plugins offer: an exited process, or a restart in
// progress, is ErrUnavailable at once. The exited process is restarted behind
// the call, under the restart cooldown, for a later one to find it running.
func (m *Manager) RunningExtension(name, service string) (Plugin, grpc.ClientConnInterface, error) {
	m.mu.Lock()
	loaded, root := m.entries[name], m.root
	m.mu.Unlock()
	if loaded == nil {
		return Plugin{}, nil, ErrNotFound
	}
	current := loaded.process()
	if !current.client.Exited() {
		return current.extension(service)
	}
	// A restart in progress holds the lock: this call starts no other.
	if loaded.restart.TryLock() {
		go func() {
			defer loaded.restart.Unlock()
			if loaded.process().client.Exited() {
				_ = m.revive(context.Background(), name, root, loaded)
			}
		}()
	}
	return Plugin{}, nil, ErrUnavailable
}

func (p process) extension(service string) (Plugin, grpc.ClientConnInterface, error) {
	if !slices.Contains(p.plugin.Manifest.ExtensionServices, service) {
		return Plugin{}, nil, fmt.Errorf("extension service %s: %w", service, ErrUndeclared)
	}
	plugin := p.plugin
	plugin.Manifest = plugin.Manifest.Clone()
	return plugin, p.conn, nil
}

// Uninstall starts the plugin name alone, marked for an uninstall with
// pluginsdk.LifecycleEnv, calls its OnUninstall hook and stops it. It needs no
// Start and loads no other plugin.
func (m *Manager) Uninstall(ctx context.Context, name string) error {
	root, err := resolveChecked(m.options.Dir)
	if err != nil {
		return fmt.Errorf("plugins directory: %w", err)
	}
	if err := checkDirectory(root); err != nil {
		return fmt.Errorf("plugins directory: %w", err)
	}
	found, err := inspect(root, name)
	if err != nil {
		return fmt.Errorf("plugin %s: %w", name, err)
	}
	loaded, err := m.launchFor(ctx, found, pluginsdk.LifecycleUninstall)
	if err != nil {
		return fmt.Errorf("start plugin %s: %w", name, err)
	}
	defer loaded.client.Kill()
	ctx, cancel := context.WithTimeout(ctx, hookTimeout)
	defer cancel()
	if _, err := loaded.rpc.OnUninstall(ctx, &pluginv1.OnUninstallRequest{}); err != nil && status.Code(err) != codes.Unimplemented {
		return fmt.Errorf("plugin %s uninstall hook: %w", name, err)
	}
	return nil
}
