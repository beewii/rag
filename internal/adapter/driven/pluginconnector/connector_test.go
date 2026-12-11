package pluginconnector

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"

	"github.com/beewii/rag/internal/adapter/driven/pluginhost"
	"github.com/beewii/rag/internal/core/sources/domain"
	"github.com/beewii/rag/pkg/pluginsdk"
)

const (
	tenant       = "00000000-0000-0000-0000-0000000000a1"
	organization = "00000000-0000-0000-0000-0000000000b1"
	// canary is a message of the external system no error may carry.
	canary = "canary-account@example.com"
)

// drive is a connector plugin as the SDK serves it.
type drive struct {
	choices   []pluginsdk.ConnectorChoice
	outcome   pluginsdk.ConnectorOutcome
	page      pluginsdk.ConnectorPage
	err       error
	content   string
	locations []pluginsdk.ConnectorLocation
	cursor    string
	limit     int
	closed    chan struct{}
	// stall keeps Locations waiting until its call is canceled.
	stall bool
	// changes is what Changes answers, and token what it was asked.
	changes pluginsdk.ConnectorChangePage
	token   string
}

func (d *drive) Changes(_ context.Context, location pluginsdk.ConnectorLocation, token string, limit int) (pluginsdk.ConnectorChangePage, error) {
	d.locations, d.token, d.limit = append(d.locations, location), token, limit
	return d.changes, d.err
}

// plain is a connector that reports no changes.
type plain struct{ pluginsdk.Connector }

func (d *drive) Locations(ctx context.Context, tenantID, organizationID string) ([]pluginsdk.ConnectorChoice, error) {
	if d.stall {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	d.locations = append(d.locations, pluginsdk.ConnectorLocation{TenantID: tenantID, OrganizationID: organizationID})
	return d.choices, d.err
}

func (d *drive) Test(_ context.Context, location pluginsdk.ConnectorLocation) pluginsdk.ConnectorOutcome {
	d.locations = append(d.locations, location)
	return d.outcome
}

func (d *drive) Discover(_ context.Context, location pluginsdk.ConnectorLocation, cursor string, limit int) (pluginsdk.ConnectorPage, error) {
	d.locations, d.cursor, d.limit = append(d.locations, location), cursor, limit
	return d.page, d.err
}

func (d *drive) Open(ctx context.Context, location pluginsdk.ConnectorLocation, itemID string) (io.ReadCloser, error) {
	d.locations = append(d.locations, location)
	if d.err != nil {
		return nil, d.err
	}
	if d.closed != nil {
		// An endless document: only a canceled call ends it.
		return &endless{ctx: ctx, closed: d.closed}, nil
	}
	return io.NopCloser(strings.NewReader(itemID + ":" + d.content)), nil
}

type endless struct {
	ctx    context.Context
	closed chan struct{}
}

func (e *endless) Read(buffer []byte) (int, error) {
	if err := e.ctx.Err(); err != nil {
		return 0, err
	}
	return len(buffer), nil
}

func (e *endless) Close() error {
	close(e.closed)
	return nil
}

// fakeHost serves plugins over in-memory connections.
type fakeHost struct {
	plugins []pluginhost.Plugin
	conns   map[string]grpc.ClientConnInterface
	err     error
	// restarted are the plugins a restart replaced: Extension answers
	// with them, while Plugins still describes the exited ones.
	restarted map[string]pluginhost.Plugin
	// restarting, when set, holds Extension as a restart in progress
	// does, whatever the caller's context, until it is closed.
	restarting chan struct{}
	// waits counts the calls that waited for that restart.
	waits atomic.Int64
}

func (h *fakeHost) Plugins() []pluginhost.Plugin { return h.plugins }

func (h *fakeHost) Extension(_ context.Context, name, service string) (pluginhost.Plugin, grpc.ClientConnInterface, error) {
	if h.restarting != nil {
		h.waits.Add(1)
		<-h.restarting
	}
	return h.serving(name, service)
}

func (h *fakeHost) RunningExtension(name, service string) (pluginhost.Plugin, grpc.ClientConnInterface, error) {
	if h.restarting != nil {
		return pluginhost.Plugin{}, nil, pluginhost.ErrUnavailable
	}
	return h.serving(name, service)
}

func (h *fakeHost) serving(name, service string) (pluginhost.Plugin, grpc.ClientConnInterface, error) {
	if h.err != nil {
		return pluginhost.Plugin{}, nil, h.err
	}
	if service != pluginsdk.ConnectorServiceName {
		return pluginhost.Plugin{}, nil, pluginhost.ErrUndeclared
	}
	if live, ok := h.restarted[name]; ok {
		return live, h.conns[name], nil
	}
	for _, plugin := range h.plugins {
		if plugin.Name == name {
			return plugin, h.conns[name], nil
		}
	}
	return pluginhost.Plugin{}, nil, pluginhost.ErrNotFound
}

type fakeActivations struct {
	active map[string]bool
	err    error
	calls  *atomic.Int64
}

func (a fakeActivations) Active(_ context.Context, tenantID, plugin string) (bool, error) {
	if a.calls != nil {
		a.calls.Add(1)
	}
	return a.active[tenantID+"/"+plugin], a.err
}

func serve(t *testing.T, impl pluginsdk.Connector) grpc.ClientConnInterface {
	t.Helper()
	listener := bufconn.Listen(1 << 20)
	server := grpc.NewServer()
	service := pluginsdk.NewConnectorService(impl)
	server.RegisterService(service.Desc, service.Impl)
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	conn, err := grpc.NewClient("passthrough:///plugin", grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return listener.DialContext(ctx) }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

func connectorPlugin(name string, scope pluginsdk.Scope) pluginhost.Plugin {
	return pluginhost.Plugin{Name: name, DisplayName: strings.ToUpper(name), Manifest: pluginsdk.Manifest{Scope: scope, ExtensionServices: []string{pluginsdk.ConnectorServiceName}}}
}

type fixture struct {
	connector *Connector
	drive     *drive
	host      *fakeHost
	logs      *bytes.Buffer
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	impl := &drive{outcome: pluginsdk.ConnectorSucceeded}
	host := &fakeHost{plugins: []pluginhost.Plugin{connectorPlugin("drive", pluginsdk.ScopeTenant)}, conns: map[string]grpc.ClientConnInterface{"drive": serve(t, impl)}}
	logs := &bytes.Buffer{}
	connector, err := New(host, fakeActivations{active: map[string]bool{tenant + "/drive": true}}, slog.New(slog.NewTextHandler(logs, nil)))
	if err != nil {
		t.Fatal(err)
	}
	return fixture{connector: connector, drive: impl, host: host, logs: logs}
}

func scope(t *testing.T, tenantID string) domain.Scope {
	t.Helper()
	s, err := domain.NewScope(tenantID, organization)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func source() domain.Source {
	return domain.Source{ID: "11111111-2222-4333-8444-555555555555", Provider: domain.ProviderPlugin, Name: "Drive",
		Plugin: &domain.PluginLocation{Plugin: "drive", Reference: "loc-1", Label: "Team folder"}}
}

var want = pluginsdk.ConnectorLocation{TenantID: tenant, OrganizationID: organization, Reference: "loc-1"}

func TestNewRefusesMissingDependencies(t *testing.T) {
	if _, err := New(nil, fakeActivations{}, slog.Default()); err == nil {
		t.Fatal("a nil host was accepted")
	}
}

func TestTestHandsThePluginTheScopeAndTheReferenceOnly(t *testing.T) {
	f := newFixture(t)
	for outcome, class := range map[pluginsdk.ConnectorOutcome]domain.TestOutcome{
		pluginsdk.ConnectorSucceeded: domain.TestSucceeded, pluginsdk.ConnectorUnreachable: domain.TestUnreachable,
		pluginsdk.ConnectorCredentialRefused: domain.TestCredentialRefused, pluginsdk.ConnectorPermissionMissing: domain.TestPermissionMissing,
		pluginsdk.ConnectorLocationMissing: domain.TestLocationMissing, pluginsdk.ConnectorFailed: domain.TestFailed, "made up": domain.TestFailed,
	} {
		f.drive.outcome, f.drive.locations = outcome, nil
		if got := f.connector.Test(t.Context(), scope(t, tenant), source(), domain.Credential{}); got != class {
			t.Errorf("%s: outcome = %s, want %s", outcome, got, class)
		}
		if len(f.drive.locations) != 1 || f.drive.locations[0] != want {
			t.Errorf("%s: the plugin received %+v", outcome, f.drive.locations)
		}
	}
	if f.connector.Capabilities() != (domain.Capabilities{IncrementalChanges: true}) {
		t.Error("the connector declares other capabilities than the changes of the contract")
	}
}

func TestAPluginThatDoesNotServeTheTenantIsNeverCalled(t *testing.T) {
	other := "00000000-0000-0000-0000-0000000000a2"
	for name, change := range map[string]func(*fixture) (domain.Scope, domain.Source){
		"inactive tenant": func(f *fixture) (domain.Scope, domain.Source) { return scope(t, other), source() },
		"unknown plugin": func(f *fixture) (domain.Scope, domain.Source) {
			item := source()
			item.Plugin.Plugin = "absent"
			return scope(t, tenant), item
		},
		"no connector service": func(f *fixture) (domain.Scope, domain.Source) {
			f.host.plugins[0].Manifest.ExtensionServices = nil
			return scope(t, tenant), source()
		},
		"restarted without the service": func(f *fixture) (domain.Scope, domain.Source) {
			f.host.err = pluginhost.ErrUndeclared
			return scope(t, tenant), source()
		},
	} {
		f := newFixture(t)
		target, item := change(&f)
		if got := f.connector.Test(t.Context(), target, item, domain.Credential{}); got != domain.TestProviderUnavailable {
			t.Errorf("%s: test = %s", name, got)
		}
		_, err := f.connector.Discover(t.Context(), target, item, domain.Credential{}, "", 10)
		var classified domain.Classified
		if !errors.Is(err, domain.ErrProviderUnavailable) || !errors.As(err, &classified) || classified.Outcome() != domain.TestUnreachable {
			t.Errorf("%s: discover = %v", name, err)
		}
		if _, err := f.connector.Open(t.Context(), target, item, domain.Credential{}, "doc"); !errors.Is(err, domain.ErrProviderUnavailable) {
			t.Errorf("%s: open = %v", name, err)
		}
		if len(f.drive.locations) != 0 {
			t.Errorf("%s: the plugin was called: %+v", name, f.drive.locations)
		}
	}
}

func TestAPlatformPluginServesEveryTenant(t *testing.T) {
	f := newFixture(t)
	f.host.plugins[0].Manifest.Scope = pluginsdk.ScopePlatform
	other := "00000000-0000-0000-0000-0000000000a2"
	if got := f.connector.Test(t.Context(), scope(t, other), source(), domain.Credential{}); got != domain.TestSucceeded {
		t.Fatalf("outcome = %s", got)
	}
}

// A plugin that was not asked says nothing of the source or of a document:
// a test records no result, and every failure tells the caller so.
func TestAProcessThatCannotStartWasNotAsked(t *testing.T) {
	f := newFixture(t)
	f.host.err = pluginhost.ErrUnavailable
	if got := f.connector.Test(t.Context(), scope(t, tenant), source(), domain.Credential{}); got != domain.TestProviderUnavailable {
		t.Fatalf("outcome = %s", got)
	}
	_, discovered := f.connector.Discover(t.Context(), scope(t, tenant), source(), domain.Credential{}, "", 10)
	_, opened := f.connector.Open(t.Context(), scope(t, tenant), source(), domain.Credential{}, "id-1")
	for name, err := range map[string]error{"discover": discovered, "open": opened} {
		var classified domain.Classified
		if !errors.As(err, &classified) || classified.Outcome() != domain.TestUnreachable || !errors.Is(err, domain.ErrProviderUnavailable) {
			t.Fatalf("%s = %v", name, err)
		}
	}
	// A plugin that answered a failure was asked.
	f.host.err, f.drive.err = nil, &pluginsdk.ConnectorError{Outcome: pluginsdk.ConnectorUnreachable}
	if _, err := f.connector.Open(t.Context(), scope(t, tenant), source(), domain.Credential{}, "id-1"); err == nil || errors.Is(err, domain.ErrProviderUnavailable) {
		t.Fatalf("open of an unreachable system = %v", err)
	}
}

// The process that answers decides the scope: a platform plugin replaced on
// disk by a tenant one serves only the tenants that enabled it.
func TestARestartedPluginOfAnotherScopeIsCheckedAgain(t *testing.T) {
	f := newFixture(t)
	f.host.plugins = []pluginhost.Plugin{connectorPlugin("drive", pluginsdk.ScopePlatform)}
	f.host.restarted = map[string]pluginhost.Plugin{"drive": connectorPlugin("drive", pluginsdk.ScopeTenant)}
	other := "00000000-0000-0000-0000-0000000000a2"
	if got := f.connector.Test(t.Context(), scope(t, other), source(), domain.Credential{}); got != domain.TestProviderUnavailable {
		t.Fatalf("outcome for a tenant that did not enable it = %s", got)
	}
	if _, err := f.connector.Open(t.Context(), scope(t, other), source(), domain.Credential{}, "id-1"); !errors.Is(err, domain.ErrProviderUnavailable) {
		t.Fatalf("open = %v", err)
	}
	connectors, err := f.connector.PluginConnectors(t.Context(), scope(t, other))
	if err != nil || len(connectors) != 1 || len(connectors[0].Locations) != 0 {
		t.Fatalf("connectors = %+v, %v", connectors, err)
	}
	if len(f.drive.locations) != 0 {
		t.Fatal("the plugin was called for a tenant that did not enable it")
	}
	// The tenant that enabled it is served.
	if got := f.connector.Test(t.Context(), scope(t, tenant), source(), domain.Credential{}); got != domain.TestSucceeded {
		t.Fatalf("outcome for the tenant that enabled it = %s", got)
	}
}

func TestDiscoverReturnsThePageOfThePlugin(t *testing.T) {
	f := newFixture(t)
	modified := time.Date(2026, 11, 2, 8, 30, 0, 0, time.UTC)
	f.drive.page = pluginsdk.ConnectorPage{Next: "after-2", Items: []pluginsdk.ConnectorItem{
		{ID: "id-1", Name: "a.pdf", Path: "legal/a.pdf", Size: 12, ContentType: "application/pdf", ModifiedAt: modified, Version: "rev-3"},
		{ID: "id-2", Name: "b.txt", Path: "b.txt", ModifiedAt: modified},
	}}
	page, err := f.connector.Discover(t.Context(), scope(t, tenant), source(), domain.Credential{}, "after-0", 2)
	if err != nil {
		t.Fatal(err)
	}
	first := domain.Item{ID: "id-1", Name: "a.pdf", Path: "legal/a.pdf", Size: 12, ContentType: "application/pdf", ModifiedAt: modified, Version: "rev-3"}
	if page.Next != "after-2" || len(page.Items) != 2 || page.Items[0] != first || page.Items[1].Fingerprint != "" {
		t.Fatalf("page = %+v", page)
	}
	if f.drive.locations[0] != want || f.drive.cursor != "after-0" || f.drive.limit != 2 {
		t.Fatalf("the plugin received %+v cursor=%q limit=%d", f.drive.locations, f.drive.cursor, f.drive.limit)
	}
}

func TestDiscoverClassifiesFailuresWithoutTheirMessage(t *testing.T) {
	for name, tc := range map[string]struct {
		err   error
		class domain.TestOutcome
	}{
		"unreachable":        {&pluginsdk.ConnectorError{Outcome: pluginsdk.ConnectorUnreachable, Err: errors.New(canary)}, domain.TestUnreachable},
		"credential refused": {&pluginsdk.ConnectorError{Outcome: pluginsdk.ConnectorCredentialRefused, Err: errors.New(canary)}, domain.TestCredentialRefused},
		"permission missing": {&pluginsdk.ConnectorError{Outcome: pluginsdk.ConnectorPermissionMissing}, domain.TestPermissionMissing},
		"location missing":   {&pluginsdk.ConnectorError{Outcome: pluginsdk.ConnectorLocationMissing}, domain.TestLocationMissing},
		"unclassified":       {errors.New(canary), domain.TestFailed},
	} {
		f := newFixture(t)
		f.drive.err = tc.err
		_, err := f.connector.Discover(t.Context(), scope(t, tenant), source(), domain.Credential{}, "", 10)
		var classified domain.Classified
		if !errors.As(err, &classified) || classified.Outcome() != tc.class {
			t.Errorf("%s: error = %v", name, err)
		}
		if err == nil || strings.Contains(err.Error(), canary) || errors.Unwrap(err) != nil {
			t.Errorf("%s: the error carries more than its class: %v", name, err)
		}
	}
}

func TestDiscoverRefusesWhatBreaksTheContract(t *testing.T) {
	f := newFixture(t)
	f.drive.err = pluginsdk.ErrConnectorCursorRefused
	if _, err := f.connector.Discover(t.Context(), scope(t, tenant), source(), domain.Credential{}, "stale", 10); !errors.Is(err, domain.ErrCursorRefused) {
		t.Errorf("a refused cursor = %v", err)
	}
	f.drive.err = nil
	f.drive.page = pluginsdk.ConnectorPage{Items: make([]pluginsdk.ConnectorItem, 3)}
	if _, err := f.connector.Discover(t.Context(), scope(t, tenant), source(), domain.Credential{}, "", 2); err == nil {
		t.Error("a page longer than asked was accepted")
	}
	// An item without what the contract requires fails the page, rather
	// than be skipped by a run that succeeds.
	whole := pluginsdk.ConnectorItem{ID: "id-1", Name: "a.pdf", Path: "a.pdf", ModifiedAt: time.Date(2026, 11, 2, 8, 30, 0, 0, time.UTC)}
	for name, edit := range map[string]func(*pluginsdk.ConnectorItem){
		"no identifier":              func(item *pluginsdk.ConnectorItem) { item.ID = "" },
		"no name":                    func(item *pluginsdk.ConnectorItem) { item.Name = "" },
		"no path":                    func(item *pluginsdk.ConnectorItem) { item.Path = "" },
		"no modification time":       func(item *pluginsdk.ConnectorItem) { item.ModifiedAt = time.Time{} },
		"an epoch modification time": func(item *pluginsdk.ConnectorItem) { item.ModifiedAt = time.Unix(0, 0) },
	} {
		broken := whole
		edit(&broken)
		f.drive.page = pluginsdk.ConnectorPage{Items: []pluginsdk.ConnectorItem{whole, broken}}
		_, err := f.connector.Discover(t.Context(), scope(t, tenant), source(), domain.Credential{}, "", 2)
		var classified domain.Classified
		if !errors.As(err, &classified) || classified.Outcome() != domain.TestFailed {
			t.Errorf("an item with %s = %v", name, err)
		}
	}
	calls := len(f.drive.locations)
	for _, limit := range []int{0, domain.MaxPageLength + 1} {
		if _, err := f.connector.Discover(t.Context(), scope(t, tenant), source(), domain.Credential{}, "", limit); err == nil {
			t.Errorf("limit %d was accepted", limit)
		}
	}
	item := source()
	item.Provider, item.Plugin = domain.ProviderS3, nil
	if _, err := f.connector.Discover(t.Context(), scope(t, tenant), item, domain.Credential{}, "", 2); err == nil {
		t.Error("a source of another provider was accepted")
	}
	if len(f.drive.locations) != calls {
		t.Error("the plugin was called for a request the connector refuses")
	}
}

func TestOpenStreamsTheContentOfThePlugin(t *testing.T) {
	f := newFixture(t)
	// Longer than one message of the stream.
	f.drive.content = strings.Repeat("0123456789abcdef", 40_000)
	content, err := f.connector.Open(t.Context(), scope(t, tenant), source(), domain.Credential{}, "id-1")
	if err != nil {
		t.Fatal(err)
	}
	read, err := io.ReadAll(content)
	if err != nil || string(read) != "id-1:"+f.drive.content {
		t.Fatalf("read %d bytes, %v", len(read), err)
	}
	if err := content.Close(); err != nil || f.drive.locations[0] != want {
		t.Fatalf("close = %v, location = %+v", err, f.drive.locations)
	}

	f.drive.content = ""
	empty, err := f.connector.Open(t.Context(), scope(t, tenant), source(), domain.Credential{}, "")
	if err != nil {
		t.Fatal(err)
	}
	if read, err := io.ReadAll(empty); err != nil || string(read) != ":" {
		t.Fatalf("read %q, %v", read, err)
	}
}

func TestOpenReportsARefusedReadBeforeAnyContent(t *testing.T) {
	f := newFixture(t)
	f.drive.err = &pluginsdk.ConnectorError{Outcome: pluginsdk.ConnectorLocationMissing, Err: errors.New(canary)}
	_, err := f.connector.Open(t.Context(), scope(t, tenant), source(), domain.Credential{}, "id-1")
	var classified domain.Classified
	if !errors.As(err, &classified) || classified.Outcome() != domain.TestLocationMissing || strings.Contains(err.Error(), canary) {
		t.Fatalf("error = %v", err)
	}
}

func TestClosingTheContentEndsTheReadInThePlugin(t *testing.T) {
	f := newFixture(t)
	f.drive.closed = make(chan struct{})
	content, err := f.connector.Open(t.Context(), scope(t, tenant), source(), domain.Credential{}, "id-1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(content, make([]byte, 1<<20)); err != nil {
		t.Fatal(err)
	}
	if err := content.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-f.drive.closed:
	case <-time.After(5 * time.Second):
		t.Fatal("the plugin kept reading after the close")
	}
	if _, err := io.ReadAll(content); !errors.Is(err, context.Canceled) {
		t.Fatalf("a read after the close = %v", err)
	}
}

func TestPluginConnectorsListsWhatServesTheOrganization(t *testing.T) {
	f := newFixture(t)
	f.drive.choices = []pluginsdk.ConnectorChoice{
		{Reference: "loc-1", Label: " Team folder "},
		{Reference: "loc-1", Label: "A repeated reference"},
		{Reference: "", Label: "No reference"},
		{Reference: "loc-2", Label: ""},
		{Reference: "loc-3", Label: "Archive"},
	}
	silent := &drive{err: errors.New(canary)}
	f.host.plugins = append(f.host.plugins,
		connectorPlugin("silent", pluginsdk.ScopePlatform),
		connectorPlugin("elsewhere", pluginsdk.ScopeTenant),
		pluginhost.Plugin{Name: "pages", Manifest: pluginsdk.Manifest{Scope: pluginsdk.ScopePlatform}})
	f.host.conns["silent"] = serve(t, silent)
	connectors, err := f.connector.PluginConnectors(t.Context(), scope(t, tenant))
	if err != nil {
		t.Fatal(err)
	}
	if len(connectors) != 2 || connectors[0].Plugin != "drive" || connectors[0].DisplayName != "DRIVE" || connectors[1].Plugin != "silent" || len(connectors[1].Locations) != 0 {
		t.Fatalf("connectors = %+v", connectors)
	}
	locations := connectors[0].Locations
	if len(locations) != 2 || locations[0] != (domain.PluginLocation{Plugin: "drive", Reference: "loc-1", Label: "Team folder"}) || locations[1].Reference != "loc-3" {
		t.Fatalf("locations = %+v", locations)
	}
	if got := f.drive.locations[0]; got.TenantID != tenant || got.OrganizationID != organization {
		t.Fatalf("the plugin received %+v", got)
	}
	if !strings.Contains(f.logs.String(), "plugin=silent") || strings.Contains(f.logs.String(), canary) {
		t.Fatalf("logs = %s", f.logs.String())
	}
}

func TestAnUnreadableActivationLeavesThePluginOut(t *testing.T) {
	f := newFixture(t)
	f.connector.activations = fakeActivations{err: errors.New("database down")}
	connectors, err := f.connector.PluginConnectors(t.Context(), scope(t, tenant))
	if err != nil || len(connectors) != 0 {
		t.Fatalf("connectors = %+v, %v", connectors, err)
	}
	if !strings.Contains(f.logs.String(), "database down") {
		t.Fatalf("the cause is not logged: %s", f.logs.String())
	}
	f.logs.Reset()
	// The plugin was never asked: nothing says the external system failed.
	if got := f.connector.Test(t.Context(), scope(t, tenant), source(), domain.Credential{}); got != domain.TestProviderUnavailable {
		t.Fatalf("outcome = %s", got)
	}
	if len(f.drive.locations) != 0 {
		t.Fatal("the plugin was called")
	}
	if !strings.Contains(f.logs.String(), "database down") {
		t.Fatalf("the cause is not logged: %s", f.logs.String())
	}
}

// The caller sets no deadline, as a page does: only the deadline of the
// listing ends the wait, once for every stalled plugin together.
func TestStalledPluginsListNoLocationWithinOneDeadline(t *testing.T) {
	f := newFixture(t)
	f.drive.stall = true
	f.host.plugins = append(f.host.plugins, connectorPlugin("other", pluginsdk.ScopePlatform), connectorPlugin("third", pluginsdk.ScopePlatform))
	f.host.conns["other"] = f.host.conns["drive"]
	f.host.conns["third"] = f.host.conns["drive"]
	f.connector.listing = 200 * time.Millisecond
	started := time.Now()
	connectors, err := f.connector.PluginConnectors(t.Context(), scope(t, tenant))
	if err != nil || len(connectors) != 3 {
		t.Fatalf("connectors = %+v, %v", connectors, err)
	}
	for _, connector := range connectors {
		if len(connector.Locations) != 0 {
			t.Fatalf("connectors = %+v", connectors)
		}
	}
	if elapsed := time.Since(started); elapsed < f.connector.listing || elapsed >= 2*f.connector.listing {
		t.Fatalf("the listing lasted %s", elapsed)
	}
}

// The plugin host restarts an exited plugin without regard for the caller:
// the listing does not wait for it past its deadline.
func TestARestartingPluginDoesNotHoldTheListing(t *testing.T) {
	f := newFixture(t)
	f.drive.choices = []pluginsdk.ConnectorChoice{{Reference: "loc-1", Label: "Team folder"}}
	f.host.restarting = make(chan struct{})
	t.Cleanup(func() { close(f.host.restarting) })
	f.connector.listing = time.Minute
	started := time.Now()
	connectors, err := f.connector.PluginConnectors(t.Context(), scope(t, tenant))
	if err != nil || len(connectors) != 1 || len(connectors[0].Locations) != 0 {
		t.Fatalf("connectors = %+v, %v", connectors, err)
	}
	if _, err := f.connector.PluginLocations(t.Context(), scope(t, tenant), "drive"); !errors.Is(err, domain.ErrProviderUnavailable) {
		t.Fatalf("locations = %v", err)
	}
	// Neither waited for the restart, nor left a call waiting behind it.
	if elapsed := time.Since(started); elapsed >= f.connector.listing || f.host.waits.Load() != 0 {
		t.Fatalf("the listings lasted %s and %d calls waited", elapsed, f.host.waits.Load())
	}
	// A call that can wait still does.
	done := make(chan domain.TestOutcome, 1)
	asked := scope(t, tenant)
	go func() { done <- f.connector.Test(context.Background(), asked, source(), domain.Credential{}) }()
	for f.host.waits.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	select {
	case outcome := <-done:
		t.Fatalf("the test did not wait: %s", outcome)
	default:
	}
}

func TestPluginLocationsAsksOnePluginOnce(t *testing.T) {
	f := newFixture(t)
	f.drive.choices = []pluginsdk.ConnectorChoice{{Reference: "loc-1", Label: "Team folder"}, {Reference: "loc-3", Label: "Archive"}}
	other := &drive{}
	f.host.plugins = append(f.host.plugins, connectorPlugin("other", pluginsdk.ScopePlatform))
	f.host.conns["other"] = serve(t, other)
	calls := &atomic.Int64{}
	f.connector.activations = fakeActivations{active: map[string]bool{tenant + "/drive": true}, calls: calls}
	locations, err := f.connector.PluginLocations(t.Context(), scope(t, tenant), "drive")
	if err != nil || len(locations) != 2 || locations[1] != (domain.PluginLocation{Plugin: "drive", Reference: "loc-3", Label: "Archive"}) {
		t.Fatalf("locations = %+v, %v", locations, err)
	}
	// The activation is read once, and the other plugin is not asked.
	if calls.Load() != 1 || len(f.drive.locations) != 1 || len(other.locations) != 0 {
		t.Fatalf("activation read %d times, drive asked %d times, other %d", calls.Load(), len(f.drive.locations), len(other.locations))
	}
	calls.Store(0)
	if _, err := f.connector.PluginConnectors(t.Context(), scope(t, tenant)); err != nil || calls.Load() != 1 {
		t.Fatalf("listing = %v, activation read %d times", err, calls.Load())
	}
	for name, plugin := range map[string]string{"an unknown plugin": "missing", "a plugin that failed": "drive"} {
		f.drive.err = errors.New(canary)
		if _, err := f.connector.PluginLocations(t.Context(), scope(t, tenant), plugin); !errors.Is(err, domain.ErrProviderUnavailable) {
			t.Errorf("%s = %v", name, err)
		}
	}
	if _, err := f.connector.PluginLocations(t.Context(), scope(t, "00000000-0000-0000-0000-0000000000a2"), "drive"); !errors.Is(err, domain.ErrProviderUnavailable) {
		t.Errorf("a tenant that did not enable it = %v", err)
	}
}

func TestTheListingIsBoundedByDefault(t *testing.T) {
	f := newFixture(t)
	if f.connector.listing != locationsTimeout || locationsTimeout <= 0 || locationsTimeout > 10*time.Second {
		t.Fatalf("listing = %s, locations timeout = %s", f.connector.listing, locationsTimeout)
	}
}
