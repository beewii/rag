package httpadapter

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	plugindomain "github.com/beewii/rag/internal/core/plugins/domain"
	"github.com/beewii/rag/pkg/pluginsdk"
)

// fakeSlots answers each plugin with its function, or its name in a
// paragraph, and records every request.
type fakeSlots struct {
	mu       sync.Mutex
	requests map[string]PluginSlotRequest
	calls    []string
	answer   map[string]func(context.Context) (string, error)
}

func newFakeSlots() *fakeSlots {
	return &fakeSlots{requests: map[string]PluginSlotRequest{}, answer: map[string]func(context.Context) (string, error){}}
}

func (f *fakeSlots) RenderSlot(ctx context.Context, plugin string, request PluginSlotRequest) (string, error) {
	f.mu.Lock()
	f.calls = append(f.calls, plugin)
	f.requests[plugin] = request
	answer := f.answer[plugin]
	f.mu.Unlock()
	if answer != nil {
		return answer(ctx)
	}
	return `<p class="from-` + plugin + `">` + plugin + ` block</p>`, nil
}

func (f *fakeSlots) called() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	calls := slices.Clone(f.calls)
	slices.Sort(calls)
	f.calls = nil
	return calls
}

func slotPlugin(name string, scope pluginsdk.Scope, slots ...pluginsdk.Slot) PluginInfo {
	permissions := []pluginsdk.Permission{{Key: "widgets.view"}}
	return PluginInfo{Name: name, Version: "1.0.0", Manifest: pluginsdk.Manifest{Scope: scope, Slots: slots, Permissions: permissions}}
}

func slotFixture() (*fakePluginHost, *fakeSlots) {
	home, console := pluginsdk.Slot{Name: pluginsdk.SlotTenantHome}, pluginsdk.Slot{Name: pluginsdk.SlotTenantConsoleOverview}
	host := &fakePluginHost{plugins: []PluginInfo{
		// Declared out of order: blocks come in plugin name order.
		slotPlugin("beta", pluginsdk.ScopeTenant, pluginsdk.Slot{Name: pluginsdk.SlotTenantHome, Permission: "widgets.view"}),
		slotPlugin("alpha", pluginsdk.ScopeTenant, home, console),
		slotPlugin("gamma", pluginsdk.ScopePlatform, home, console),
	}}
	return host, newFakeSlots()
}

func newSlotHandler(t *testing.T, owner bool, host *fakePluginHost, activation PluginActivation, slots PluginSlots, timeout time.Duration) http.Handler {
	t.Helper()
	auth, tenancy := defaultFakes()
	if owner {
		auth, tenancy = ownerFakes()
	}
	return NewHandler(Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Readiness: fakeReadiness{}, Auth: auth, Tenancy: tenancy, Teams: &fakeTeams{},
		Plugins: host, PluginActivation: activation, PluginSlots: slots, PluginSlotTimeout: timeout,
		BaseURL: "http://app.localhost:8080", SessionTTL: time.Hour, AuthRequestTTL: 10 * time.Minute, AuthHandoffTTL: time.Minute, AuthRateLimitPerClient: 30, AuthRateLimitGlobal: 100,
		TenantConsoleWrites: true, Development: true})
}

func TestPluginSlotsRenderOnTheOrganizationHome(t *testing.T) {
	host, slots := slotFixture()
	handler := newSlotHandler(t, false, host, newFakeActivation(host), slots, time.Second)
	for _, fragment := range []bool{false, true} {
		response := shellRequest(t, handler, "/o/main/", fragment)
		if response.Code != http.StatusOK {
			t.Fatalf("fragment=%v: status %d", fragment, response.Code)
		}
		body := response.Body.String()
		alpha, beta := strings.Index(body, `<section data-plugin-slot="alpha"><p class="from-alpha">alpha block</p></section>`), strings.Index(body, `data-plugin-slot="beta"`)
		if alpha < 0 || beta < alpha || strings.Contains(body, "gamma") {
			t.Fatalf("fragment=%v: slots alpha at %d, beta at %d:\n%s", fragment, alpha, beta, body)
		}
		if got := slots.called(); !slices.Equal(got, []string{"alpha", "beta"}) {
			t.Fatalf("calls = %v", got)
		}
	}
	request := slots.requests["beta"]
	if request.Slot != pluginsdk.SlotTenantHome || request.TenantID != httpTenantID || request.UserID != httpUserID || request.OrganizationSlug != "main" || request.Locale != "en" || !slices.Equal(request.Permissions, []string{"widgets.view"}) {
		t.Fatalf("request = %+v", request)
	}
	if got := host.grantRoles[len(host.grantRoles)-1]; !slices.Equal(got, []string{"tenant:member", "organization:member"}) {
		t.Fatalf("roles = %v", got)
	}
}

func TestPluginSlotsRenderOnTheTenantConsoleOverview(t *testing.T) {
	host, slots := slotFixture()
	handler := newSlotHandler(t, true, host, newFakeActivation(host), slots, time.Second)
	for _, fragment := range []bool{false, true} {
		response := shellRequest(t, handler, "/admin", fragment)
		body := response.Body.String()
		if response.Code != http.StatusOK || !strings.Contains(body, `data-plugin-slot="alpha"`) || strings.Contains(body, `data-plugin-slot="beta"`) {
			t.Fatalf("fragment=%v: status %d:\n%s", fragment, response.Code, body)
		}
	}
	if request := slots.requests["alpha"]; request.Slot != pluginsdk.SlotTenantConsoleOverview || request.OrganizationSlug != "" {
		t.Fatalf("request = %+v", request)
	}
	if got := host.grantRoles[len(host.grantRoles)-1]; !slices.Equal(got, []string{"tenant:owner"}) {
		t.Fatalf("roles = %v", got)
	}
}

// Each plugin waits for the other to start: rendered one after the other,
// the first would time out.
func TestPluginSlotsRenderConcurrently(t *testing.T) {
	host, slots := slotFixture()
	var started sync.WaitGroup
	started.Add(2)
	both := make(chan struct{})
	go func() { started.Wait(); close(both) }()
	for _, plugin := range []string{"alpha", "beta"} {
		slots.answer[plugin] = func(ctx context.Context) (string, error) {
			started.Done()
			select {
			case <-both:
				return "<p>" + plugin + " together</p>", nil
			case <-ctx.Done():
				return "", ctx.Err()
			}
		}
	}
	body := shellRequest(t, newSlotHandler(t, false, host, newFakeActivation(host), slots, 2*time.Second), "/o/main/", false).Body.String()
	if !strings.Contains(body, "alpha together") || !strings.Contains(body, "beta together") {
		t.Fatalf("slots were not rendered together:\n%s", body)
	}
}

func TestPluginSlotsLeaveAFailingPluginOut(t *testing.T) {
	for name, answer := range map[string]func(context.Context) (string, error){
		"timeout": func(ctx context.Context) (string, error) { <-ctx.Done(); return "", ctx.Err() },
		"error":   func(context.Context) (string, error) { return "", errors.New("refused") },
		"empty":   func(context.Context) (string, error) { return "  ", nil },
	} {
		t.Run(name, func(t *testing.T) {
			host, slots := slotFixture()
			slots.answer["beta"] = answer
			handler := newSlotHandler(t, false, host, newFakeActivation(host), slots, 50*time.Millisecond)
			for _, fragment := range []bool{false, true} {
				started := time.Now()
				response := shellRequest(t, handler, "/o/main/", fragment)
				body := response.Body.String()
				if response.Code != http.StatusOK || !strings.Contains(body, "alpha block") || strings.Contains(body, `data-plugin-slot="beta"`) {
					t.Fatalf("fragment=%v: status %d:\n%s", fragment, response.Code, body)
				}
				if elapsed := time.Since(started); elapsed > 2*time.Second {
					t.Fatalf("the page waited %s", elapsed)
				}
			}
		})
	}
}

// The slot permission is read on every request: a grant removed between two
// requests stops the plugin from being asked.
func TestPluginSlotsFollowTheGrantsOfEveryRequest(t *testing.T) {
	host, slots := slotFixture()
	host.grants = map[string]map[string][]string{"organization:member": {"beta": {"widgets.view"}}}
	handler := newSlotHandler(t, false, host, newFakeActivation(host), slots, time.Second)
	shellRequest(t, handler, "/o/main/", false)
	if got := slots.called(); !slices.Equal(got, []string{"alpha", "beta"}) {
		t.Fatalf("granted calls = %v", got)
	}
	host.grants = map[string]map[string][]string{}
	body := shellRequest(t, handler, "/o/main/", false).Body.String()
	if got := slots.called(); !slices.Equal(got, []string{"alpha"}) || strings.Contains(body, "beta block") {
		t.Fatalf("calls after the grant was removed = %v", got)
	}
	host.grantsErr = errors.New("database down")
	if response := shellRequest(t, handler, "/o/main/", false); response.Code != http.StatusOK || len(slots.called()) != 0 {
		t.Fatalf("unreadable grants: status %d", response.Code)
	}
}

func TestPluginSlotsServeActivePluginsOnly(t *testing.T) {
	host, slots := slotFixture()
	activation := newFakeActivation(host)
	handler := newSlotHandler(t, false, host, activation, slots, time.Second)
	activation.off = map[string]bool{"alpha": true}
	if body := shellRequest(t, handler, "/o/main/", false).Body.String(); strings.Contains(body, "alpha block") {
		t.Fatal("a disabled plugin rendered its slot")
	}
	if got := slots.called(); !slices.Equal(got, []string{"beta"}) {
		t.Fatalf("calls = %v", got)
	}
	activation.err = errors.New("database down")
	if response := shellRequest(t, handler, "/o/main/", true); response.Code != http.StatusOK || len(slots.called()) != 0 {
		t.Fatalf("unreadable activations: status %d", response.Code)
	}
	// Without an activation service, no tenant plugin serves.
	none := newSlotHandler(t, false, host, nil, slots, time.Second)
	if response := shellRequest(t, none, "/o/main/", false); response.Code != http.StatusOK || len(slots.called()) != 0 {
		t.Fatalf("without activations: status %d", response.Code)
	}
}

type fakeEventStatuses struct {
	statuses []plugindomain.EventStatus
	err      error
	reads    int
}

func (f *fakeEventStatuses) Statuses(context.Context) ([]plugindomain.EventStatus, error) {
	f.reads++
	return f.statuses, f.err
}

func TestPlatformPluginsShowTheEventDelivery(t *testing.T) {
	at := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	later := at.Add(time.Hour)
	host := pluginsFixture(0)
	host.plugins = append(host.plugins, PluginInfo{Name: "crm", Version: "1.0.0", Manifest: pluginsdk.Manifest{Scope: pluginsdk.ScopePlatform, EventTypes: []string{"tenant.created.v1"}}})
	auth, tenancy := ownerFakes()
	auth.identity = platformAdmin
	events := &fakeEventStatuses{statuses: []plugindomain.EventStatus{{Plugin: "billing", Sequence: 40, PendingSequence: 41, Attempts: 3, LastError: plugindomain.FailureTimeout, NextAttemptAt: later,
		LastDeliveredAt: &at, Failures: 2, LastFailureAt: &at, HistoryLostAt: &at}}}
	handler := NewHandler(Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Readiness: fakeReadiness{}, Auth: auth, Tenancy: tenancy, Platform: fakePlatform{}, Plugins: host, PluginActivation: newFakeActivation(host), PluginEvents: events, BaseURL: "http://app.localhost:8080", SourceCodeURL: "https://git.example.test/app", SessionTTL: time.Hour, AuthRequestTTL: 10 * time.Minute, AuthHandoffTTL: time.Minute, AuthRateLimitPerClient: 30, AuthRateLimitGlobal: 100, TenantConsoleWrites: true, Standalone: true, PlatformPlugins: true, Development: true})
	for _, fragment := range []bool{false, true} {
		response := serve(handler, platformRequest(http.MethodGet, "/platform/plugins", nil, fragment))
		assertDocumentShape(t, response, fragment)
		assertContains(t, "platform plugins", response.Body.String(),
			`data-event-status="billing"`, "Last event delivered at 2026-12-09T10:00:00Z",
			"Retrying event 41 after 3 failed attempts (no answer in time), next attempt at 2026-12-09T11:00:00Z",
			"2 events failed every attempt, the last at 2026-12-09T10:00:00Z", "Events may have been deleted before delivery on 2026-12-09T10:00:00Z",
			"No event delivered yet: delivery starts with the server.")
	}
	events.err, events.statuses = errors.New("database down"), nil
	response := serve(handler, platformRequest(http.MethodGet, "/platform/plugins", nil, false))
	if body := response.Body.String(); response.Code != http.StatusOK || !strings.Contains(body, "The delivery state of events could not be read.") || !strings.Contains(body, "Billing") {
		t.Fatalf("unreadable statuses: status %d:\n%s", response.Code, body)
	}

	// The tenant console reads and shows none of it.
	reads := events.reads
	owner, ownerTenancy := ownerFakes()
	tenantHandler := NewHandler(Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Readiness: fakeReadiness{}, Auth: owner, Tenancy: ownerTenancy, Plugins: host, PluginActivation: newFakeActivation(host), PluginEvents: events, BaseURL: "http://app.localhost:8080", SessionTTL: time.Hour, AuthRequestTTL: 10 * time.Minute, AuthHandoffTTL: time.Minute, AuthRateLimitPerClient: 30, AuthRateLimitGlobal: 100, TenantConsoleWrites: true, Development: true})
	if body := shellRequest(t, tenantHandler, "/admin/plugins", false).Body.String(); strings.Contains(body, "data-event-status") || events.reads != reads {
		t.Fatalf("the tenant console shows event delivery:\n%s", body)
	}
}
