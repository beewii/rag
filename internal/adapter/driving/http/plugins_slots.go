package httpadapter

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	plugindomain "github.com/beewii/rag/internal/core/plugins/domain"
	"github.com/beewii/rag/pkg/pluginsdk"
)

// defaultSlotTimeout bounds the plugin slots of one page when
// Options.PluginSlotTimeout is zero.
const defaultSlotTimeout = 500 * time.Millisecond

// PluginSlots renders a slot of a running tenant plugin, under ctx.
type PluginSlots interface {
	RenderSlot(ctx context.Context, plugin string, request PluginSlotRequest) (string, error)
}

// PluginSlotRequest is the page a slot renders into and its viewer, with
// the plugin permissions the viewer is granted there.
type PluginSlotRequest struct {
	Slot             string
	TenantID         string
	UserID           string
	OrganizationSlug string
	Locale           string
	Permissions      []string
}

// pluginSlot is the HTML one plugin answered for a slot.
type pluginSlot struct {
	Plugin string
	HTML   string
}

// pluginSlots renders slot for the viewer of r, whose plugin roles on the
// page are roles: every loaded tenant plugin that declares the slot, is
// active for the tenant, read now, and whose slot permission, if any, the
// viewer is granted. The plugins answer concurrently under one deadline; a
// failure, a timeout or an empty answer leaves a plugin out and never the
// page. The blocks come in plugin name order.
func (h *handler) pluginSlots(r *http.Request, slot string, roles []string, organizationSlug string) []pluginSlot {
	if h.plugins == nil || h.slots == nil {
		return nil
	}
	type candidate struct {
		plugin   string
		manifest pluginsdk.Manifest
		slot     pluginsdk.Slot
	}
	var candidates []candidate
	for _, plugin := range h.plugins.List() {
		if plugin.Manifest.Scope != pluginsdk.ScopeTenant {
			continue
		}
		if index := slices.IndexFunc(plugin.Manifest.Slots, func(declared pluginsdk.Slot) bool { return declared.Name == slot }); index >= 0 {
			candidates = append(candidates, candidate{plugin: plugin.Name, manifest: plugin.Manifest, slot: plugin.Manifest.Slots[index]})
		}
	}
	if len(candidates) == 0 {
		return nil
	}
	ctx := r.Context()
	active, err := h.activePlugins(ctx, tenantFromRequest(r).ID)
	if err != nil {
		h.logger.ErrorContext(ctx, "read plugin activations for slots", "error", err)
		return nil
	}
	candidates = slices.DeleteFunc(candidates, func(found candidate) bool { return !active[found.plugin] })
	if len(candidates) == 0 {
		return nil
	}
	granted, err := h.plugins.GrantedPermissions(ctx, roles)
	if err != nil {
		h.logger.ErrorContext(ctx, "read plugin grants for slots", "error", err)
		return nil
	}
	actor := actorFromRequest(r)
	ctx, cancel := context.WithTimeout(ctx, h.slotTimeout)
	defer cancel()
	results := make([]pluginSlot, len(candidates))
	var rendering sync.WaitGroup
	for index, found := range candidates {
		permissions := effectivePermissions(granted[found.plugin], found.manifest)
		if found.slot.Permission != "" && !slices.Contains(permissions, found.slot.Permission) {
			continue
		}
		request := PluginSlotRequest{Slot: slot, TenantID: actor.TenantID, UserID: actor.UserID, OrganizationSlug: organizationSlug, Locale: lang(ctx), Permissions: permissions}
		rendering.Go(func() {
			html, err := h.slots.RenderSlot(ctx, found.plugin, request)
			if err != nil {
				h.logger.WarnContext(ctx, "plugin slot left empty", "plugin", found.plugin, "slot", slot, "error", err)
				return
			}
			results[index] = pluginSlot{Plugin: found.plugin, HTML: html}
		})
	}
	rendering.Wait()
	slices.SortFunc(results, func(a, b pluginSlot) int { return strings.Compare(a.Plugin, b.Plugin) })
	return slices.DeleteFunc(results, func(block pluginSlot) bool { return strings.TrimSpace(block.HTML) == "" })
}

// PluginEventStatuses reports the event delivery of every subscribed
// plugin.
type PluginEventStatuses interface {
	Statuses(ctx context.Context) ([]plugindomain.EventStatus, error)
}

// eventTime writes a delivery time in UTC, as the audit does.
func eventTime(at time.Time) string { return at.UTC().Format(time.RFC3339) }

// eventFailureKey is the message key naming why a delivery failed.
func eventFailureKey(failure plugindomain.Failure) string {
	switch failure {
	case plugindomain.FailureTimeout:
		return "platform.plugins.events.failure.timeout"
	case plugindomain.FailureUnavailable:
		return "platform.plugins.events.failure.unavailable"
	}
	return "platform.plugins.events.failure.failed"
}
