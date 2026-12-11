package pluginconnector

import (
	"errors"
	"testing"
	"time"

	"google.golang.org/grpc"

	"github.com/beewii/rag/internal/core/sources/domain"
	"github.com/beewii/rag/pkg/pluginsdk"
)

func TestDiscoverKeepsTheChangeTokenOfTheLastPageOnly(t *testing.T) {
	f := newFixture(t)
	f.drive.page = pluginsdk.ConnectorPage{Items: []pluginsdk.ConnectorItem{{ID: "a", Name: "a.txt", Path: "a.txt", ModifiedAt: time.Unix(1700000000, 0)}}, ChangeToken: "token-1"}
	page, err := f.connector.Discover(t.Context(), scope(t, tenant), source(), domain.Credential{}, "", 10)
	if err != nil || page.ChangeToken != "token-1" {
		t.Fatalf("page = %+v, %v", page, err)
	}
	// A token before the end names a listing that is not over.
	f.drive.page.Next = "cursor-1"
	page, err = f.connector.Discover(t.Context(), scope(t, tenant), source(), domain.Credential{}, "", 10)
	if err != nil || page.ChangeToken != "" || page.Next != "cursor-1" {
		t.Fatalf("page = %+v, %v", page, err)
	}
}

func TestChangesHandsThePluginTheTokenAndReadsItemsAndRemovals(t *testing.T) {
	f := newFixture(t)
	modified := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	f.drive.changes = pluginsdk.ConnectorChangePage{
		Changes: []pluginsdk.ConnectorChange{
			{Item: pluginsdk.ConnectorItem{ID: "a", Name: "a.txt", Path: "dir/a.txt", Size: 3, ContentType: "text/plain", ModifiedAt: modified, Version: "rev-2"}},
			{Item: pluginsdk.ConnectorItem{ID: "b"}, Removed: true},
		},
		Next: "token-2", More: true,
	}
	page, err := f.connector.Changes(t.Context(), scope(t, tenant), source(), domain.Credential{}, "token-1", 10)
	if err != nil || page.Next != "token-2" || !page.More || len(page.Changes) != 2 {
		t.Fatalf("page = %+v, %v", page, err)
	}
	want := domain.Item{ID: "a", Name: "a.txt", Path: "dir/a.txt", Size: 3, ContentType: "text/plain", ModifiedAt: modified, Version: "rev-2"}
	if page.Changes[0].Removed || page.Changes[0].Item != want {
		t.Fatalf("item = %+v", page.Changes[0])
	}
	if !page.Changes[1].Removed || page.Changes[1].Item != (domain.Item{ID: "b"}) {
		t.Fatalf("removal = %+v", page.Changes[1])
	}
	if f.drive.token != "token-1" || f.drive.limit != 10 || len(f.drive.locations) != 1 ||
		f.drive.locations[0] != (pluginsdk.ConnectorLocation{TenantID: tenant, OrganizationID: organization, Reference: "loc-1"}) {
		t.Fatalf("the plugin received token %q, limit %d, %+v", f.drive.token, f.drive.limit, f.drive.locations)
	}
}

func TestChangesAreRefusedRatherThanGuessed(t *testing.T) {
	f := newFixture(t)
	f.drive.err = pluginsdk.ErrConnectorChangesRefused
	if _, err := f.connector.Changes(t.Context(), scope(t, tenant), source(), domain.Credential{}, "token-1", 10); !errors.Is(err, domain.ErrChangesRefused) {
		t.Fatalf("a refused token: %v", err)
	}
	// A page that ends nowhere could never be resumed.
	f.drive.err, f.drive.changes = nil, pluginsdk.ConnectorChangePage{Changes: []pluginsdk.ConnectorChange{{Item: pluginsdk.ConnectorItem{ID: "a"}}}}
	if _, err := f.connector.Changes(t.Context(), scope(t, tenant), source(), domain.Credential{}, "token-1", 10); !errors.Is(err, domain.ErrChangesRefused) {
		t.Fatalf("a page without a next token: %v", err)
	}
	// A changed item without what the contract requires would be skipped.
	f.drive.changes.Next = "token-2"
	var failed domain.Classified
	if _, err := f.connector.Changes(t.Context(), scope(t, tenant), source(), domain.Credential{}, "token-1", 10); !errors.As(err, &failed) || failed.Outcome() != domain.TestFailed {
		t.Fatalf("an incomplete item: %v", err)
	}
	// A change that says nothing would be lost with the token that follows.
	f.drive.changes.Changes = []pluginsdk.ConnectorChange{{Removed: true}}
	if _, err := f.connector.Changes(t.Context(), scope(t, tenant), source(), domain.Credential{}, "token-1", 10); !errors.Is(err, domain.ErrChangesRefused) {
		t.Fatalf("an empty change: %v", err)
	}
	// No token: the plugin is not asked.
	f.drive.locations = nil
	if _, err := f.connector.Changes(t.Context(), scope(t, tenant), source(), domain.Credential{}, "", 10); !errors.Is(err, domain.ErrChangesRefused) || len(f.drive.locations) != 0 {
		t.Fatalf("an empty token: %v, plugin called %d times", err, len(f.drive.locations))
	}
	// A plugin that does not serve the call reports no changes.
	f.host.conns = map[string]grpc.ClientConnInterface{"drive": serve(t, plain{f.drive})}
	if _, err := f.connector.Changes(t.Context(), scope(t, tenant), source(), domain.Credential{}, "token-1", 10); !errors.Is(err, domain.ErrChangesRefused) {
		t.Fatalf("a plugin without changes: %v", err)
	}
}

func TestChangesFailLikeADiscovery(t *testing.T) {
	f := newFixture(t)
	f.drive.err = &pluginsdk.ConnectorError{Outcome: pluginsdk.ConnectorCredentialRefused, Err: errors.New("the system said something private")}
	_, err := f.connector.Changes(t.Context(), scope(t, tenant), source(), domain.Credential{}, "token-1", 10)
	var classified domain.Classified
	if !errors.As(err, &classified) || classified.Outcome() != domain.TestCredentialRefused || errors.Is(err, domain.ErrChangesRefused) {
		t.Fatalf("err = %v", err)
	}
	// More changes than asked for is a page the host refuses.
	f.drive.err, f.drive.changes = nil, pluginsdk.ConnectorChangePage{Changes: make([]pluginsdk.ConnectorChange, 3), Next: "token-2"}
	if _, err := f.connector.Changes(t.Context(), scope(t, tenant), source(), domain.Credential{}, "token-1", 2); !errors.As(err, &classified) || classified.Outcome() != domain.TestFailed {
		t.Fatalf("err = %v", err)
	}
	// An inactive plugin is never asked.
	f.connector.activations = fakeActivations{}
	f.drive.locations = nil
	if _, err := f.connector.Changes(t.Context(), scope(t, tenant), source(), domain.Credential{}, "token-1", 10); err == nil || len(f.drive.locations) != 0 {
		t.Fatalf("err = %v, plugin called %d times", err, len(f.drive.locations))
	}
}
