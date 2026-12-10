package pluginconnector

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/beewii/rag/internal/adapter/driven/pluginhost"
	"github.com/beewii/rag/internal/core/sources/domain"
	"github.com/beewii/rag/internal/core/sources/port/driven"
	"github.com/beewii/rag/pkg/pluginsdk"
	"github.com/beewii/rag/pkg/pluginsdk/connectorv1"
)

// Host is what the connector needs from the plugin host.
type Host interface {
	Plugins() []pluginhost.Plugin
	Extension(ctx context.Context, name, service string) (pluginhost.Plugin, grpc.ClientConnInterface, error)
}

// Activations reports whether a tenant plugin serves a tenant.
type Activations interface {
	Active(ctx context.Context, tenantID, plugin string) (bool, error)
}

// Connector serves the sources of every connector plugin.
type Connector struct {
	host        Host
	activations Activations
	logger      *slog.Logger
	// listing bounds the listing of the connector plugins.
	listing time.Duration
}

var (
	_ driven.Connector        = (*Connector)(nil)
	_ driven.PluginConnectors = (*Connector)(nil)
)

func New(host Host, activations Activations, logger *slog.Logger) (*Connector, error) {
	if host == nil || activations == nil || logger == nil {
		return nil, errors.New("the plugin connector needs a plugin host, activations and a logger")
	}
	return &Connector{host: host, activations: activations, logger: logger, listing: locationsTimeout}, nil
}

// Capabilities declares the changes the contract lets a plugin report. A
// plugin that reports none gives no change token, and is walked in full.
func (c *Connector) Capabilities() domain.Capabilities {
	return domain.Capabilities{IncrementalChanges: true}
}

// served reports whether the plugin name is loaded with the connector
// service and serves the tenant.
func (c *Connector) served(ctx context.Context, plugin pluginhost.Plugin, tenantID string) (bool, error) {
	declared := false
	for _, service := range plugin.Manifest.ExtensionServices {
		declared = declared || service == pluginsdk.ConnectorServiceName
	}
	if !declared {
		return false, nil
	}
	if plugin.Manifest.Scope == pluginsdk.ScopePlatform {
		return true, nil
	}
	return c.activations.Active(ctx, tenantID, plugin.Name)
}

// client returns the connector service of the plugin name for the tenant.
func (c *Connector) client(ctx context.Context, tenantID, name string) (connectorv1.ConnectorClient, error) {
	for _, plugin := range c.host.Plugins() {
		if plugin.Name != name {
			continue
		}
		ok, err := c.serves(ctx, plugin, tenantID)
		if err != nil || !ok {
			return nil, err
		}
		return c.connect(ctx, tenantID, plugin)
	}
	return nil, domain.ErrProviderUnavailable
}

// serves is served for a call: a plugin that does not serve the tenant is
// domain.ErrProviderUnavailable, and an activation that cannot be read
// errUnavailable.
func (c *Connector) serves(ctx context.Context, plugin pluginhost.Plugin, tenantID string) (bool, error) {
	ok, err := c.served(ctx, plugin, tenantID)
	if err != nil {
		// The plugin was not asked: the failure says nothing of the
		// external system, and the class alone would hide its cause.
		c.logger.WarnContext(ctx, "plugin activation not read", "plugin", plugin.Name, "error", err)
		return false, errUnavailable
	}
	if !ok {
		return false, domain.ErrProviderUnavailable
	}
	return true, nil
}

// connect returns the connector service of a plugin that serves the tenant
// as checked describes it. The process that answers may be a restarted one
// of another scope: it serves the tenant too, or the call is refused.
func (c *Connector) connect(ctx context.Context, tenantID string, checked pluginhost.Plugin) (connectorv1.ConnectorClient, error) {
	live, conn, err := c.host.Extension(ctx, checked.Name, pluginsdk.ConnectorServiceName)
	switch {
	case errors.Is(err, pluginhost.ErrUnavailable):
		return nil, errUnavailable
	case err != nil:
		// The process restarted without the service, or left.
		return nil, domain.ErrProviderUnavailable
	}
	if live.Manifest.Scope != checked.Manifest.Scope {
		if _, err := c.serves(ctx, live, tenantID); err != nil {
			return nil, err
		}
	}
	return connectorv1.NewConnectorClient(conn), nil
}

// errUnavailable is a plugin that cannot be asked now: a process that cannot
// start yet, or an activation that cannot be read. Like every plugin that
// was not asked, it is domain.ErrProviderUnavailable.
var errUnavailable = fmt.Errorf("plugin unavailable: %w", domain.ErrProviderUnavailable)

func location(scope domain.Scope, source domain.Source) (*connectorv1.Location, bool) {
	if source.Provider != domain.ProviderPlugin || source.Plugin == nil {
		return nil, false
	}
	return &connectorv1.Location{TenantId: scope.TenantID(), OrganizationId: scope.OrganizationID(), Reference: source.Plugin.Reference}, true
}

func (c *Connector) Test(ctx context.Context, scope domain.Scope, source domain.Source, _ domain.Credential) domain.TestOutcome {
	target, ok := location(scope, source)
	if !ok {
		return domain.TestFailed
	}
	client, err := c.client(ctx, scope.TenantID(), source.Plugin.Plugin)
	if err != nil {
		// The plugin was not asked: nothing is known of the location.
		return domain.TestProviderUnavailable
	}
	response, err := client.Test(ctx, &connectorv1.TestRequest{Location: target})
	if err != nil {
		return classify(err)
	}
	if outcome, ok := outcomes[response.GetOutcome()]; ok {
		return outcome
	}
	return domain.TestFailed
}

func (c *Connector) Discover(ctx context.Context, scope domain.Scope, source domain.Source, _ domain.Credential, cursor string, limit int) (domain.Page, error) {
	target, ok := location(scope, source)
	if !ok || limit < 1 || limit > domain.MaxPageLength {
		return domain.Page{}, &failureError{operation: "discover", class: domain.TestFailed}
	}
	client, err := c.client(ctx, scope.TenantID(), source.Plugin.Plugin)
	if err != nil {
		return domain.Page{}, failure("discover", err)
	}
	response, err := client.Discover(ctx, &connectorv1.DiscoverRequest{Location: target, Cursor: cursor, Limit: uint32(limit)})
	if status.Code(err) == codes.Aborted {
		return domain.Page{}, domain.ErrCursorRefused
	}
	if err != nil {
		return domain.Page{}, failure("discover", err)
	}
	if len(response.GetItems()) > limit {
		return domain.Page{}, &failureError{operation: "discover", class: domain.TestFailed}
	}
	page := domain.Page{Items: make([]domain.Item, len(response.GetItems())), Next: response.GetNextCursor()}
	if page.Next == "" {
		// A token on another page would name a listing that is not over.
		page.ChangeToken = response.GetChangeToken()
	}
	for index, item := range response.GetItems() {
		// An item without what the contract requires would be skipped by
		// the catalog, and the run would succeed with documents missing.
		if !complete(item) {
			return domain.Page{}, &failureError{operation: "discover", class: domain.TestFailed}
		}
		page.Items[index] = itemOf(item)
	}
	return page, nil
}

// complete reports whether an item carries what the contract requires.
func complete(item *connectorv1.Item) bool {
	return item.GetId() != "" && item.GetName() != "" && item.GetPath() != "" && item.GetModifiedAt() != nil && !item.GetModifiedAt().AsTime().IsZero()
}

func itemOf(item *connectorv1.Item) domain.Item {
	return domain.Item{ID: item.GetId(), Name: item.GetName(), Path: item.GetPath(), Size: item.GetSize(), ContentType: item.GetContentType(),
		ModifiedAt: item.GetModifiedAt().AsTime(), Version: item.GetVersion()}
}

var _ driven.ChangeLister = (*Connector)(nil)

// Changes asks the plugin what changed since token. A plugin that does not
// serve the call, or refuses the token, is domain.ErrChangesRefused, and so
// is a page that ends nowhere: the caller walks the source again.
func (c *Connector) Changes(ctx context.Context, scope domain.Scope, source domain.Source, _ domain.Credential, token string, limit int) (domain.ChangePage, error) {
	target, ok := location(scope, source)
	if !ok || limit < 1 || limit > domain.MaxPageLength {
		return domain.ChangePage{}, &failureError{operation: "list changes", class: domain.TestFailed}
	}
	if token == "" {
		return domain.ChangePage{}, domain.ErrChangesRefused
	}
	client, err := c.client(ctx, scope.TenantID(), source.Plugin.Plugin)
	if err != nil {
		return domain.ChangePage{}, failure("list changes", err)
	}
	response, err := client.Changes(ctx, &connectorv1.ChangesRequest{Location: target, Token: token, Limit: uint32(limit)})
	if code := status.Code(err); code == codes.OutOfRange || code == codes.Unimplemented {
		return domain.ChangePage{}, domain.ErrChangesRefused
	}
	if err != nil {
		return domain.ChangePage{}, failure("list changes", err)
	}
	if len(response.GetChanges()) > limit {
		return domain.ChangePage{}, &failureError{operation: "list changes", class: domain.TestFailed}
	}
	if response.GetNextToken() == "" {
		return domain.ChangePage{}, domain.ErrChangesRefused
	}
	page := domain.ChangePage{Changes: make([]domain.Change, 0, len(response.GetChanges())), Next: response.GetNextToken(), More: response.GetMore()}
	for _, change := range response.GetChanges() {
		switch {
		case change.GetItem() != nil:
			if !complete(change.GetItem()) {
				return domain.ChangePage{}, &failureError{operation: "list changes", class: domain.TestFailed}
			}
			page.Changes = append(page.Changes, domain.Change{Item: itemOf(change.GetItem())})
		case change.GetRemovedId() != "":
			page.Changes = append(page.Changes, domain.Change{Item: domain.Item{ID: change.GetRemovedId()}, Removed: true})
		}
	}
	return page, nil
}

// Open streams the content the plugin sends. Closing the reader cancels the
// call, which ends the read in the plugin.
func (c *Connector) Open(ctx context.Context, scope domain.Scope, source domain.Source, _ domain.Credential, itemID string) (io.ReadCloser, error) {
	target, ok := location(scope, source)
	if !ok {
		return nil, &failureError{operation: "open", class: domain.TestFailed}
	}
	client, err := c.client(ctx, scope.TenantID(), source.Plugin.Plugin)
	if err != nil {
		return nil, failure("open", err)
	}
	streamCtx, cancel := context.WithCancel(ctx)
	stream, err := client.Open(streamCtx, &connectorv1.OpenRequest{Location: target, ItemId: itemID})
	if err != nil {
		cancel()
		return nil, failure("open", err)
	}
	// The first message tells a refused read from an empty document before
	// the caller reads anything.
	first, err := stream.Recv()
	if err != nil && !errors.Is(err, io.EOF) {
		cancel()
		return nil, failure("open", err)
	}
	return &content{stream: stream, cancel: cancel, pending: first.GetData(), done: err != nil}, nil
}

type content struct {
	stream  grpc.ServerStreamingClient[connectorv1.OpenResponse]
	cancel  context.CancelFunc
	pending []byte
	done    bool
}

func (c *content) Read(buffer []byte) (int, error) {
	for len(c.pending) == 0 {
		if c.done {
			return 0, io.EOF
		}
		message, err := c.stream.Recv()
		if errors.Is(err, io.EOF) {
			c.done = true
			return 0, io.EOF
		}
		if err != nil {
			return 0, failure("read", err)
		}
		c.pending = message.GetData()
	}
	read := copy(buffer, c.pending)
	c.pending = c.pending[read:]
	return read, nil
}

func (c *content) Close() error {
	c.cancel()
	return nil
}

// PluginConnectors lists the connector plugins that serve the tenant, in
// plugin name order, each with the locations it offers the organization. The
// plugins are asked together, under one deadline for the whole listing, which
// does not wait past it for a plugin that restarts. A plugin that fails to
// answer is listed without a location, a plugin whose activation cannot be
// read is left out, and a location the domain refuses is left out: one plugin
// never hides the others, nor fails the page.
func (c *Connector) PluginConnectors(ctx context.Context, scope domain.Scope) ([]domain.PluginConnector, error) {
	ctx, cancel := context.WithTimeout(ctx, c.listing)
	defer cancel()
	plugins := c.host.Plugins()
	listed := make([]*domain.PluginConnector, len(plugins))
	var group sync.WaitGroup
	for i, plugin := range plugins {
		group.Go(func() {
			ok, err := c.served(ctx, plugin, scope.TenantID())
			if err != nil {
				c.logger.WarnContext(ctx, "connector plugin not listed", "plugin", plugin.Name, "error", err)
				return
			}
			if !ok {
				return
			}
			connector := &domain.PluginConnector{Plugin: plugin.Name, DisplayName: plugin.DisplayName}
			if connector.DisplayName == "" {
				connector.DisplayName = plugin.Name
			}
			connector.Locations, _ = c.awaited(ctx, scope, plugin)
			listed[i] = connector
		})
	}
	group.Wait()
	var connectors []domain.PluginConnector
	for _, connector := range listed {
		if connector != nil {
			connectors = append(connectors, *connector)
		}
	}
	return connectors, nil
}

// maxLocations bounds the locations one plugin offers an organization.
const maxLocations = 200

// locationsTimeout bounds the listing of the connector plugins, which a page
// waits for.
const locationsTimeout = 5 * time.Second

// PluginLocations lists the locations one plugin offers the organization,
// within the deadline of a listing. A plugin that does not serve the tenant
// or cannot answer is domain.ErrProviderUnavailable.
func (c *Connector) PluginLocations(ctx context.Context, scope domain.Scope, name string) ([]domain.PluginLocation, error) {
	ctx, cancel := context.WithTimeout(ctx, c.listing)
	defer cancel()
	for _, plugin := range c.host.Plugins() {
		if plugin.Name != name {
			continue
		}
		if ok, err := c.serves(ctx, plugin, scope.TenantID()); err != nil || !ok {
			return nil, domain.ErrProviderUnavailable
		}
		locations, err := c.awaited(ctx, scope, plugin)
		if err != nil {
			return nil, domain.ErrProviderUnavailable
		}
		return locations, nil
	}
	return nil, domain.ErrProviderUnavailable
}

// awaited is locations that stops waiting when ctx ends: the plugin host
// restarts an exited plugin without regard for the caller, for as long as a
// plugin may take to start. ctx bounds the wait, not the work: the call left
// behind ends with the restart, and its answer is dropped.
func (c *Connector) awaited(ctx context.Context, scope domain.Scope, plugin pluginhost.Plugin) ([]domain.PluginLocation, error) {
	type answer struct {
		locations []domain.PluginLocation
		err       error
	}
	answered := make(chan answer, 1)
	go func() {
		locations, err := c.locations(ctx, scope, plugin)
		answered <- answer{locations, err}
	}()
	select {
	case got := <-answered:
		return got.locations, got.err
	case <-ctx.Done():
		c.logger.WarnContext(ctx, "connector plugin locations not listed", "plugin", plugin.Name, "reason", failure("list locations", ctx.Err()).Error())
		return nil, ctx.Err()
	}
}

// locations asks a plugin that serves the tenant of the scope, as plugin
// describes it, for the locations it offers the organization.
func (c *Connector) locations(ctx context.Context, scope domain.Scope, plugin pluginhost.Plugin) ([]domain.PluginLocation, error) {
	name := plugin.Name
	client, err := c.connect(ctx, scope.TenantID(), plugin)
	if err != nil {
		c.logger.WarnContext(ctx, "connector plugin locations not listed", "plugin", name, "reason", failure("list locations", err).Error())
		return nil, err
	}
	response, err := client.ListLocations(ctx, &connectorv1.ListLocationsRequest{TenantId: scope.TenantID(), OrganizationId: scope.OrganizationID()})
	if err != nil {
		c.logger.WarnContext(ctx, "connector plugin locations not listed", "plugin", name, "reason", failure("list locations", err).Error())
		return nil, err
	}
	var locations []domain.PluginLocation
	seen := map[string]bool{}
	for _, choice := range response.GetLocations() {
		location, err := domain.NormalizePluginLocation(domain.PluginLocation{Plugin: name, Reference: choice.GetReference(), Label: choice.GetLabel()})
		if err != nil || seen[location.Reference] || len(locations) == maxLocations {
			continue
		}
		seen[location.Reference] = true
		locations = append(locations, location)
	}
	return locations, nil
}
