package httpadapter

import (
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	plugindomain "github.com/beewii/rag/internal/core/plugins/domain"
	"github.com/beewii/rag/pkg/pluginsdk"
)

func newActivationTestHandler(auth *fakeAuth, tenancy *fakeTenancy, plugins PluginHost, activation PluginActivation) http.Handler {
	return NewHandler(Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Readiness: fakeReadiness{}, Auth: auth, Tenancy: tenancy, Platform: fakePlatform{}, Plugins: plugins, PluginActivation: activation, BaseURL: "http://app.localhost:8080", SourceCodeURL: "https://git.example.test/app", SessionTTL: time.Hour, AuthRequestTTL: 10 * time.Minute, AuthHandoffTTL: time.Minute, AuthRateLimitPerClient: 30, AuthRateLimitGlobal: 100, TenantConsoleWrites: true, Standalone: true, PlatformPlugins: true, Development: true})
}

// A tenant plugin that is off for the tenant is unknown on every tenant
// surface, read again on each request, and never reached.
func TestInactivePluginIsUnknownOnEveryTenantSurface(t *testing.T) {
	upstream := frameUpstream(t)
	auth, tenancy := ownerFakes()
	store := tenantPlugin("store", anonymous("/", pluginsdk.RouteHostTenant))
	host := &fakePluginHost{target: PluginTarget{Port: upstream.port(t), Token: "s3cret"}, plugins: []PluginInfo{reportsPlugin(), store}}
	activation := newFakeActivation(host)
	handler := newActivationTestHandler(auth, tenancy, host, activation)
	surfaces := []string{
		"http://demo.localhost/plugins/example/",
		"http://app.localhost:8080/plugins/example/",
		"http://demo.localhost/o/main/plugins/reports/view",
		"http://app.localhost:8080/o/main/plugins/reports/view",
		"http://demo.localhost/plugins/reports/",
		"http://demo.localhost/p/store/catalog",
	}
	get := func(target string, fragment bool) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodGet, target, nil)
		request.AddCookie(session())
		if fragment {
			request.Header.Set("HX-Request", "true")
		}
		return serve(handler, request)
	}
	for _, target := range surfaces {
		if response := get(target, false); response.Code != http.StatusOK {
			t.Fatalf("active %s: %d", target, response.Code)
		}
	}
	activation.off = map[string]bool{"example": true, "reports": true, "store": true}
	before := upstream.count()
	for _, target := range surfaces {
		for _, fragment := range []bool{false, true} {
			if response := get(target, fragment); response.Code != http.StatusNotFound {
				t.Errorf("inactive %s fragment=%v: %d", target, fragment, response.Code)
			}
		}
	}
	if upstream.count() != before {
		t.Fatal("a request for an inactive plugin reached it")
	}

	// Its navigation entries and its Open link leave the shells, and the
	// owner is offered to enable it again.
	for _, fragment := range []bool{false, true} {
		body := get("http://demo.localhost/admin/plugins", fragment).Body.String()
		if strings.Contains(body, `href="/plugins/reports/"`) || strings.Contains(body, `href="/plugins/example/"`) || strings.Contains(body, "Report settings") || !strings.Contains(body, `name="action" value="enable"`) || !strings.Contains(body, "Off for this tenant") {
			t.Fatalf("console fragment=%v: %s", fragment, body)
		}
		if body := get("http://demo.localhost/o/main", fragment).Body.String(); strings.Contains(body, "/o/main/plugins/reports/view") {
			t.Fatalf("organization navigation fragment=%v lists an inactive plugin: %s", fragment, body)
		}
	}

	// Enabled again, it serves at once.
	activation.off = map[string]bool{}
	body := get("http://demo.localhost/admin/plugins", false).Body.String()
	if !strings.Contains(body, `href="/plugins/reports/"`) || !strings.Contains(body, "Report settings") || !strings.Contains(body, `name="action" value="disable"`) {
		t.Fatalf("console of an active plugin: %s", body)
	}
	if response := get("http://demo.localhost/o/main/plugins/reports/view", false); response.Code != http.StatusOK {
		t.Fatalf("re-enabled: %d", response.Code)
	}

	// A failed read refuses the request without reaching the plugin.
	activation.err = errors.New("down")
	before = upstream.count()
	if response := get("http://demo.localhost/o/main/plugins/reports/view", false); response.Code != http.StatusServiceUnavailable || upstream.count() != before {
		t.Fatalf("failed read: %d", response.Code)
	}

	// Without an activation service, no tenant plugin serves.
	unwired := newActivationTestHandler(auth, tenancy, host, nil)
	request := pluginRequest(http.MethodGet, "/plugins/example/", nil, false)
	if response := serve(unwired, request); response.Code != http.StatusNotFound {
		t.Fatalf("without activation: %d", response.Code)
	}
}

// Platform plugins are never offered and serve whatever the activations say.
func TestPlatformPluginsIgnoreActivations(t *testing.T) {
	upstream := frameUpstream(t)
	auth, tenancy := ownerFakes()
	auth.identity.PrincipalID, auth.identity.PlatformRole = platformAdmin.PrincipalID, "admin:platform"
	host := &fakePluginHost{target: PluginTarget{Port: upstream.port(t), Token: "s3cret"}, plugins: []PluginInfo{portalPlugin()}}
	activation := newFakeActivation(host)
	activation.err = errors.New("down")
	handler := newActivationTestHandler(auth, tenancy, host, activation)
	if response := serve(handler, platformRequest(http.MethodGet, "/platform/plugins/portal/", nil, false)); response.Code != http.StatusOK {
		t.Fatalf("platform page: %d", response.Code)
	}
	if activation.reads != 0 {
		t.Fatalf("a platform page read %d activations", activation.reads)
	}
}

func TestOwnerEnablesAndDisablesAPlugin(t *testing.T) {
	auth, tenancy := ownerFakes()
	host := &fakePluginHost{plugins: []PluginInfo{reportsPlugin(), portalPlugin()}}
	activation := newFakeActivation(host)
	handler := newActivationTestHandler(auth, tenancy, host, activation)
	post := func(form url.Values) *httptest.ResponseRecorder {
		request := pluginRequest(http.MethodPost, "/admin/plugins", strings.NewReader(form.Encode()), false)
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		request.Header.Set("Origin", "http://demo.localhost")
		return serve(handler, request)
	}
	for _, action := range []string{"enable", "disable"} {
		if response := post(url.Values{"plugin": {"reports"}, "action": {action}}); response.Code != http.StatusSeeOther || response.Header().Get("Location") != "/admin/plugins" {
			t.Fatalf("%s: %d %v", action, response.Code, response.Header())
		}
	}
	want := []string{"enable reports for " + httpTenantID + " by " + httpUserID, "disable reports for " + httpTenantID + " by " + httpUserID}
	if strings.Join(activation.changes, "|") != strings.Join(want, "|") {
		t.Fatalf("changes = %v, want %v", activation.changes, want)
	}
	for name, test := range map[string]struct {
		form   url.Values
		status int
	}{
		"platform plugin": {url.Values{"plugin": {"portal"}, "action": {"enable"}}, http.StatusNotFound},
		"unknown plugin":  {url.Values{"plugin": {"missing"}, "action": {"enable"}}, http.StatusNotFound},
		"unknown action":  {url.Values{"plugin": {"reports"}, "action": {"remove"}}, http.StatusBadRequest},
	} {
		if response := post(test.form); response.Code != test.status {
			t.Errorf("%s: %d, want %d", name, response.Code, test.status)
		}
	}
	if len(activation.changes) != 2 {
		t.Fatalf("a refused form changed the activation: %v", activation.changes)
	}
	// A plugin this replica failed to load may still serve from another one:
	// its owner can still disable it.
	if response := post(url.Values{"plugin": {"missing"}, "action": {"disable"}}); response.Code != http.StatusSeeOther || len(activation.changes) != 3 || activation.changes[2] != "disable missing for "+httpTenantID+" by "+httpUserID {
		t.Fatalf("disable an unloaded plugin: %d %v", response.Code, activation.changes)
	}
	activation.changes = activation.changes[:2]
	for err, test := range map[error]struct {
		status  int
		message string
	}{
		plugindomain.ErrNotOffered: {http.StatusConflict, "no longer offered"},
		plugindomain.ErrFrozen:     {http.StatusConflict, "pending deletion"},
		plugindomain.ErrHook:       {http.StatusBadGateway, "refused to be enabled"},
	} {
		activation.changeErr = err
		response := post(url.Values{"plugin": {"reports"}, "action": {"enable"}})
		if response.Code != test.status || !strings.Contains(response.Body.String(), test.message) || !strings.Contains(response.Body.String(), "<html") {
			t.Errorf("%v: %d %s", err, response.Code, response.Body)
		}
	}

	// Only the tenant owner manages plugins.
	auth.identity.TenantRole = "member"
	activation.changeErr = nil
	if response := post(url.Values{"plugin": {"reports"}, "action": {"enable"}}); response.Code != http.StatusForbidden {
		t.Fatalf("member: %d", response.Code)
	}
}

func TestPlatformOffersATenantPlugin(t *testing.T) {
	auth, tenancy := ownerFakes()
	auth.identity.PrincipalID, auth.identity.PlatformRole = platformAdmin.PrincipalID, "admin:platform"
	host := &fakePluginHost{plugins: []PluginInfo{reportsPlugin(), portalPlugin()}}
	activation := newFakeActivation(host)
	activation.offers["reports"] = plugindomain.Offer{Plugin: "reports", TenantIDs: []string{httpTenantID}, Revision: 3}
	handler := newActivationTestHandler(auth, tenancy, host, activation)
	for _, fragment := range []bool{false, true} {
		response := serve(handler, platformRequest(http.MethodGet, "/platform/plugins", nil, fragment))
		assertDocumentShape(t, response, fragment)
		body := response.Body.String()
		if response.Code != http.StatusOK || !strings.Contains(body, `name="revision" value="3"`) || !strings.Contains(body, `value="`+httpTenantID+`" checked`) || strings.Count(body, `action="/platform/plugins"`) != 1 {
			t.Fatalf("offer form fragment=%v: %d %s", fragment, response.Code, body)
		}
	}
	post := func(form url.Values) *httptest.ResponseRecorder {
		request := platformRequest(http.MethodPost, "/platform/plugins", strings.NewReader(form.Encode()), false)
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		request.Header.Set("Origin", "http://app.localhost:8080")
		return serve(handler, request)
	}
	for _, form := range []url.Values{
		{"plugin": {"reports"}, "audience": {"all"}, "revision": {"3"}, "tenant": {httpTenantID}},
		{"plugin": {"reports"}, "audience": {"listed"}, "revision": {"4"}, "tenant": {httpTenantID}},
		{"plugin": {"reports"}, "audience": {"listed"}, "revision": {"5"}},
	} {
		if response := post(form); response.Code != http.StatusSeeOther || response.Header().Get("Location") != "/platform/plugins" {
			t.Fatalf("offer %v: %d", form, response.Code)
		}
	}
	want := []string{
		"offer reports all=true tenants=[] revision=3 by " + platformAdmin.PrincipalID,
		"offer reports all=false tenants=[" + httpTenantID + "] revision=4 by " + platformAdmin.PrincipalID,
		"offer reports all=false tenants=[] revision=5 by " + platformAdmin.PrincipalID,
	}
	if strings.Join(activation.changes, "|") != strings.Join(want, "|") {
		t.Fatalf("changes = %v, want %v", activation.changes, want)
	}
	for name, test := range map[string]struct {
		form   url.Values
		status int
	}{
		"platform plugin": {url.Values{"plugin": {"portal"}, "audience": {"all"}, "revision": {"0"}}, http.StatusNotFound},
		"no audience":     {url.Values{"plugin": {"reports"}, "revision": {"0"}}, http.StatusBadRequest},
		"no revision":     {url.Values{"plugin": {"reports"}, "audience": {"all"}}, http.StatusBadRequest},
	} {
		if response := post(test.form); response.Code != test.status {
			t.Errorf("%s: %d, want %d", name, response.Code, test.status)
		}
	}
	activation.changeErr = plugindomain.ErrRevisionConflict
	if response := post(url.Values{"plugin": {"reports"}, "audience": {"all"}, "revision": {"1"}}); response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "The offer changed") || !strings.Contains(response.Body.String(), `name="revision" value="3"`) {
		t.Fatalf("stale offer: %d %s", response.Code, response.Body)
	}
	activation.changeErr = plugindomain.ErrUnknownTenant
	if response := post(url.Values{"plugin": {"reports"}, "audience": {"listed"}, "revision": {"3"}, "tenant": {"00000000-0000-0000-0000-00000000dead"}}); response.Code != http.StatusBadRequest {
		t.Fatalf("unknown tenant: %d", response.Code)
	}

	// Offers stay with the platform administrator of a standalone server.
	auth.identity.PlatformRole = ""
	activation.changeErr = nil
	if response := post(url.Values{"plugin": {"reports"}, "audience": {"all"}, "revision": {"3"}}); response.Code == http.StatusSeeOther {
		t.Fatal("a principal without the platform role changed an offer")
	}
	managed := NewHandler(Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Readiness: fakeReadiness{}, Auth: auth, Tenancy: tenancy, Platform: fakePlatform{}, Plugins: host, PluginActivation: activation, BaseURL: "http://app.localhost:8080", SourceCodeURL: "https://git.example.test/app", SessionTTL: time.Hour, AuthRequestTTL: 10 * time.Minute, AuthHandoffTTL: time.Minute, AuthRateLimitPerClient: 30, AuthRateLimitGlobal: 100, Development: true})
	auth.identity.PlatformRole = "admin:platform"
	request := platformRequest(http.MethodPost, "/platform/plugins", strings.NewReader(url.Values{"plugin": {"reports"}, "audience": {"all"}, "revision": {"3"}}.Encode()), false)
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Origin", "http://app.localhost:8080")
	if response := serve(managed, request); response.Code != http.StatusNotFound {
		t.Fatalf("managed mode: %d", response.Code)
	}
	// The stale and unknown-tenant offers reached the service, which refused
	// them; the two refused here never did.
	if len(activation.changes) != 5 {
		t.Fatalf("offers asked = %v", activation.changes)
	}
}
