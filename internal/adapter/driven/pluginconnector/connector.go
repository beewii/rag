package pluginconnector

import (
	"context"
	"errors"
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
	Extension(ctx context.Context, name, service string) (grpc.ClientConnInterface, error)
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

func (c *Connector) Capabilities() domain.Capabilities { return domain.Capabilities{} }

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
		ok, err := c.served(ctx, plugin, tenantID)
		if err != nil {
			// The plugin was not asked: the failure says nothing of the
			// external system, and the class alone would hide its cause.
			c.logger.WarnContext(ctx, "plugin activation not read", "plugin", name, "error", err)
			return nil, errUnavailable
		}
		if !ok {
			break
		}
		conn, err := c.host.Extension(ctx, name, pluginsdk.ConnectorServiceName)
		switch {
		case errors.Is(err, pluginhost.ErrUnavailable):
			return nil, errUnavailable
		case err != nil:
			// The process restarted without the service, or left.
			return nil, domain.ErrProviderUnavailable
		}
		return connectorv1.NewConnectorClient(conn), nil
	}
	return nil, domain.ErrProviderUnavailable
}

// errUnavailable is a plugin that cannot be asked now: a process that cannot
// start yet, or an activation that cannot be read.
var errUnavailable = errors.New("plugin unavailable")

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
		return classify(err)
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
	for index, item := range response.GetItems() {
		page.Items[index] = domain.Item{ID: item.GetId(), Name: item.GetName(), Path: item.GetPath(), Size: item.GetSize(), ContentType: item.GetContentType(), Version: item.GetVersion()}
		if item.GetModifiedAt() != nil {
			page.Items[index].ModifiedAt = item.GetModifiedAt().AsTime()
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
// plugins are asked together, under one deadline for the whole listing. A
// plugin that fails to answer is listed without a location, a plugin whose
// activation cannot be read is left out, and a location the domain refuses is
// left out: one plugin never hides the others, nor fails the page.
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
			connector.Locations = c.locations(ctx, scope, plugin.Name)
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

func (c *Connector) locations(ctx context.Context, scope domain.Scope, name string) []domain.PluginLocation {
	client, err := c.client(ctx, scope.TenantID(), name)
	if err != nil {
		c.logger.WarnContext(ctx, "connector plugin locations not listed", "plugin", name, "reason", failure("list locations", err).Error())
		return nil
	}
	response, err := client.ListLocations(ctx, &connectorv1.ListLocationsRequest{TenantId: scope.TenantID(), OrganizationId: scope.OrganizationID()})
	if err != nil {
		c.logger.WarnContext(ctx, "connector plugin locations not listed", "plugin", name, "reason", failure("list locations", err).Error())
		return nil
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
	return locations
}
