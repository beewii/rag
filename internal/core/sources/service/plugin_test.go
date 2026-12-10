package service

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/beewii/rag/internal/core/sources/domain"
	"github.com/beewii/rag/internal/core/sources/port/driven"
)

// fakeOffers is what the connector plugins offer the organization.
type fakeOffers struct {
	connectors []domain.PluginConnector
	err        error
	calls      int
}

func (f *fakeOffers) PluginConnectors(context.Context, domain.Scope) ([]domain.PluginConnector, error) {
	f.calls++
	return f.connectors, f.err
}

func offers() *fakeOffers {
	return &fakeOffers{connectors: []domain.PluginConnector{{Plugin: "drive", DisplayName: "Drive", Locations: []domain.PluginLocation{
		{Plugin: "drive", Reference: "loc-1", Label: "Team folder"},
		{Plugin: "drive", Reference: "loc-2", Label: "Archive"},
	}}}}
}

func newPluginSources(t *testing.T, store *fakeStore, connector *fakeConnector, listing driven.PluginConnectors) *Sources {
	t.Helper()
	// No keyring: a plugin source needs none.
	sources, err := New(store, nil, map[domain.Provider]driven.Connector{domain.ProviderPlugin: connector}, listing, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	return sources
}

func pluginDraft(reference string) domain.Source {
	return domain.Source{Provider: domain.ProviderPlugin, Name: "Drive", Plugin: &domain.PluginLocation{Plugin: "drive", Reference: reference, Label: "typed by the caller"}}
}

func TestNewTakesThePluginConnectorAndItsListingTogether(t *testing.T) {
	store := newFakeStore()
	if _, err := New(store, nil, map[domain.Provider]driven.Connector{domain.ProviderPlugin: &fakeConnector{}}, nil, time.Second); err == nil {
		t.Error("a plugin connector without its listing was accepted")
	}
	if _, err := New(store, nil, nil, offers(), time.Second); err == nil {
		t.Error("a listing without the plugin connector was accepted")
	}
}

func TestPluginConnectorsIsEmptyWithoutPlugins(t *testing.T) {
	connectors, err := newSources(t, newFakeStore(), &fakeConnector{}).PluginConnectors(context.Background(), scope(t))
	if err != nil || connectors != nil {
		t.Fatalf("connectors = %v, %v", connectors, err)
	}
}

func TestDeclareTakesTheLocationItsPluginOffers(t *testing.T) {
	sources := newPluginSources(t, newFakeStore(), &fakeConnector{}, offers())
	created, err := sources.Declare(context.Background(), scope(t), actor, pluginDraft("loc-2"))
	if err != nil {
		t.Fatal(err)
	}
	if got := *created.Plugin; got != (domain.PluginLocation{Plugin: "drive", Reference: "loc-2", Label: "Archive"}) {
		t.Fatalf("location = %+v, want the label of the plugin", got)
	}
}

func TestDeclareRefusesALocationNoPluginOffers(t *testing.T) {
	for name, draft := range map[string]domain.Source{
		"unknown reference": pluginDraft("loc-9"),
		"unknown plugin":    {Provider: domain.ProviderPlugin, Name: "Drive", Plugin: &domain.PluginLocation{Plugin: "other", Reference: "loc-1"}},
	} {
		store := newFakeStore()
		_, err := newPluginSources(t, store, &fakeConnector{}, offers()).Declare(context.Background(), scope(t), actor, draft)
		if !errors.Is(err, domain.ErrInvalidSource) || slices.Contains(store.calls, "create") {
			t.Errorf("%s: error = %v, calls = %v", name, err, store.calls)
		}
	}
	failing := &fakeOffers{err: errors.New("activation unreadable")}
	if _, err := newPluginSources(t, newFakeStore(), &fakeConnector{}, failing).Declare(context.Background(), scope(t), actor, pluginDraft("loc-1")); err == nil || errors.Is(err, domain.ErrInvalidSource) {
		t.Errorf("a failed listing = %v, want its own error", err)
	}
}

func TestEditKeepsAPluginLocationWithoutItsPlugin(t *testing.T) {
	listing := offers()
	sources := newPluginSources(t, newFakeStore(), &fakeConnector{}, listing)
	ctx := context.Background()
	created, err := sources.Declare(ctx, scope(t), actor, pluginDraft("loc-1"))
	if err != nil {
		t.Fatal(err)
	}
	// The plugin stops offering anything: a rename still succeeds.
	listing.connectors, listing.calls = nil, 0
	change := pluginDraft("loc-1")
	change.ID, change.Name, change.UpdatedAt = created.ID, "Renamed", created.UpdatedAt
	renamed, err := sources.Edit(ctx, scope(t), actor, change)
	if err != nil || listing.calls != 0 {
		t.Fatalf("rename = %v, listing calls = %d", err, listing.calls)
	}
	if renamed.Name != "Renamed" || renamed.Plugin.Label != "Team folder" {
		t.Fatalf("renamed = %+v %+v", renamed, renamed.Plugin)
	}
	// Another location must be offered.
	change = pluginDraft("loc-2")
	change.ID, change.UpdatedAt = created.ID, renamed.UpdatedAt
	if _, err := sources.Edit(ctx, scope(t), actor, change); !errors.Is(err, domain.ErrInvalidSource) {
		t.Fatalf("moving to a withdrawn location = %v, want ErrInvalidSource", err)
	}
}

func TestTestConnectionOfAPluginSourceNeedsNoCredential(t *testing.T) {
	connector := &fakeConnector{outcome: domain.TestSucceeded}
	sources := newPluginSources(t, newFakeStore(), connector, offers())
	ctx := context.Background()
	created, err := sources.Declare(ctx, scope(t), actor, pluginDraft("loc-1"))
	if err != nil {
		t.Fatal(err)
	}
	result, err := sources.TestConnection(ctx, scope(t), created.ID)
	if err != nil || result.Outcome != domain.TestSucceeded {
		t.Fatalf("result = %+v, %v", result, err)
	}
	if secret := connector.secrets[0]; secret.Provider != domain.ProviderPlugin || secret.S3 != nil || secret.SMB != nil {
		t.Fatal("the connector of a plugin source received a credential")
	}
	if _, err := sources.SetCredential(ctx, scope(t), actor, created.ID, created.UpdatedAt, secret()); !errors.Is(err, domain.ErrCredentialUnavailable) {
		t.Fatalf("saving a credential = %v", err)
	}
}
