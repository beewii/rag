package httpadapter

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	sourcedomain "github.com/beewii/rag/internal/core/sources/domain"
	tenantdomain "github.com/beewii/rag/internal/core/tenancy/domain"
)

const httpPluginSourceID = "00000000-0000-0000-0000-000000000305"

func driveConnectors() []sourcedomain.PluginConnector {
	return []sourcedomain.PluginConnector{{Plugin: "drive", DisplayName: "Team Drive", Locations: []sourcedomain.PluginLocation{
		{Plugin: "drive", Reference: "loc/1", Label: "Legal folder"},
		{Plugin: "drive", Reference: "loc/2", Label: "Archive"},
	}}}
}

func newPluginFakeSources() *fakeSources {
	sources := newFakeSources()
	sources.keys = false
	sources.connectors = driveConnectors()
	sources.items = append(sources.items, sourcedomain.Source{ID: httpPluginSourceID, Provider: sourcedomain.ProviderPlugin, Name: "Drive documents", State: sourcedomain.StateActive, UpdatedAt: sourceVersionAt,
		Plugin: &sourcedomain.PluginLocation{Plugin: "drive", Reference: "loc/1", Label: "Legal folder"}})
	return sources
}

func TestPluginProviderIsOfferedOnlyWhileAConnectorPluginServes(t *testing.T) {
	sources := newFakeSources()
	handler := newSourceTestHandler(tenantdomain.OrganizationRoleAdmin, sources, nil, nil)
	if body := getSource(t, handler, "/o/main/sources/new", false).Body.String(); strings.Contains(body, "provider=plugin") {
		t.Error("the plugin provider is offered without a connector plugin")
	}
	if body := getSource(t, handler, "/o/main/sources/new?provider=plugin", false).Body.String(); !strings.Contains(body, "Choose a provider") {
		t.Error("the plugin form is served without a connector plugin")
	}
	form := url.Values{"provider": {"plugin"}, "intent": {sourceIntentSave}, "name": {"Drive"}, "location": {"drive/loc/1"}}
	if rec := postSource(t, handler, "/o/main/sources", form); rec.Code != http.StatusBadRequest || len(sources.calls) != 0 {
		t.Errorf("a plugin source without a connector plugin: status=%d calls=%v", rec.Code, sources.calls)
	}

	sources.connectors = driveConnectors()
	if body := getSource(t, handler, "/o/main/sources/new", false).Body.String(); !strings.Contains(body, `href="/o/main/sources/new?provider=plugin"`) || !strings.Contains(body, "Connector plugin") {
		t.Error("the plugin provider is not offered")
	}
}

func TestPluginSourcePagesAskForALocationAndNoCredential(t *testing.T) {
	handler := newSourceTestHandler(tenantdomain.OrganizationRoleAdmin, newPluginFakeSources(), nil, nil)
	for path, want := range map[string][]string{
		"/o/main/sources/new?provider=plugin": {`name="provider" value="plugin"`, `<select id="source-location" name="location"`, `<optgroup label="Team Drive">`, `<option value="drive/loc/1">Legal folder</option>`,
			`<option value="drive/loc/2">Archive</option>`, "The plugin of this source keeps its credential.", `name="intent" value="test"`},
		"/o/main/sources/" + httpPluginSourceID: {"Drive documents", "drive: Legal folder", `<option value="drive/loc/1" selected>Legal folder</option>`, "Kept by the plugin",
			`action="/o/main/sources/` + httpPluginSourceID + `/test"`, "The plugin of this source keeps its credential."},
		"/o/main/sources": {"Drive documents", "Connector plugin", "drive: Legal folder", "Kept by the plugin"},
	} {
		body := getSource(t, handler, path, false).Body.String()
		for _, fragment := range want {
			if !strings.Contains(body, fragment) {
				t.Errorf("GET %s lacks %q", path, fragment)
			}
		}
		// The deployment holds no credential key: a plugin source needs none.
		for _, absent := range []string{`type="password"`, "/credential\"", "Save a credential to test the connection.", " data-disabled "} {
			if path != "/o/main/sources" && strings.Contains(body, absent) {
				t.Errorf("GET %s renders %q", path, absent)
			}
		}
	}
}

func TestPluginSourceFormsSayWhenNothingIsOffered(t *testing.T) {
	sources := newPluginFakeSources()
	sources.connectors = []sourcedomain.PluginConnector{{Plugin: "drive", DisplayName: "Team Drive"}}
	handler := newSourceTestHandler(tenantdomain.OrganizationRoleAdmin, sources, nil, nil)
	if body := getSource(t, handler, "/o/main/sources/new?provider=plugin", false).Body.String(); !strings.Contains(body, "No connector plugin offers a location yet.") || strings.Contains(body, "<select") {
		t.Error("the form without a location does not say so")
	}
	// The stored location stays a choice of its own source.
	if body := getSource(t, handler, "/o/main/sources/"+httpPluginSourceID, false).Body.String(); !strings.Contains(body, `<option value="drive/loc/1" selected>Legal folder</option>`) {
		t.Error("the page of a source lost its stored location")
	}
}

func TestCreatePluginSourceDeclaresWithoutACredential(t *testing.T) {
	sources := newPluginFakeSources()
	handler := newSourceTestHandler(tenantdomain.OrganizationRoleAdmin, sources, nil, nil)
	form := url.Values{"provider": {"plugin"}, "intent": {sourceIntentTest}, "name": {"Drive"}, "location": {"drive/loc/2"}}
	rec := postSource(t, handler, "/o/main/sources", form)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/o/main/sources/00000000-0000-0000-0000-000000000399" {
		t.Fatalf("status=%d location=%q", rec.Code, rec.Header().Get("Location"))
	}
	if want := []string{"declare", "test:00000000-0000-0000-0000-000000000399"}; !slices.Equal(sources.calls, want) {
		t.Fatalf("calls = %v, want %v", sources.calls, want)
	}
	// The label comes from the plugin, through the sources context.
	if got := sources.declared.Plugin; got == nil || *got != (sourcedomain.PluginLocation{Plugin: "drive", Reference: "loc/2"}) {
		t.Fatalf("declared location = %+v", got)
	}

	for name, location := range map[string]string{"nothing chosen": "", "no reference": "drive/", "no plugin": "/loc", "no separator": "drive"} {
		sources := newPluginFakeSources()
		form.Set("location", location)
		rec := postSource(t, newSourceTestHandler(tenantdomain.OrganizationRoleAdmin, sources, nil, nil), "/o/main/sources", form)
		if rec.Code != http.StatusBadRequest || len(sources.calls) != 0 || !strings.Contains(rec.Body.String(), "Choose a location.") {
			t.Errorf("%s: status=%d calls=%v", name, rec.Code, sources.calls)
		}
	}

	sources = newPluginFakeSources()
	sources.errs["declare"] = sourcedomain.ErrInvalidSource
	form.Set("location", "drive/withdrawn")
	if rec := postSource(t, newSourceTestHandler(tenantdomain.OrganizationRoleAdmin, sources, nil, nil), "/o/main/sources", form); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "Check the name and the location") {
		t.Errorf("a location the plugin withdrew: status=%d", rec.Code)
	}
}

func TestEditPluginSourceSendsTheChosenLocation(t *testing.T) {
	sources := newPluginFakeSources()
	form := url.Values{"version": {sourceVersionAt.Format("2006-01-02T15:04:05.999999999Z07:00")}, "name": {"Renamed"}, "location": {"drive/loc/2"}}
	rec := postSource(t, newSourceTestHandler(tenantdomain.OrganizationRoleAdmin, sources, nil, nil), "/o/main/sources/"+httpPluginSourceID, form)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status=%d", rec.Code)
	}
	if got := sources.edited; got.Name != "Renamed" || got.Plugin == nil || got.Plugin.Plugin != "drive" || got.Plugin.Reference != "loc/2" {
		t.Fatalf("edited = %+v %+v", got, got.Plugin)
	}
}

func TestSourceLocationOfAPluginSource(t *testing.T) {
	item := sourcedomain.Source{Provider: sourcedomain.ProviderPlugin, Plugin: &sourcedomain.PluginLocation{Plugin: "drive", Reference: "loc-1", Label: "Legal folder"}}
	if got := sourceLocation(item); got != "drive: Legal folder" {
		t.Fatalf("location = %q", got)
	}
}
