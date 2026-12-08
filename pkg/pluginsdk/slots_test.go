// SPDX-License-Identifier: Apache-2.0

package pluginsdk

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/beewii/rag/pkg/pluginsdk/pluginv1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type slotPlugin struct {
	describingPlugin
	err error
}

func (p slotPlugin) RenderSlot(_ context.Context, request SlotRequest) (string, error) {
	return fmt.Sprintf("<p>%s %s %s %s %s %v</p>", request.Slot, request.TenantID, request.UserID, request.OrganizationSlug, request.Locale, request.HasPermission("billing.read")), p.err
}

func TestRenderSlotReachesTheRenderer(t *testing.T) {
	client := dispense(t, &slotPlugin{})
	response, err := client.Plugin.RenderSlot(t.Context(), &pluginv1.RenderSlotRequest{Slot: SlotTenantHome, TenantId: "t1", UserId: "u1", OrganizationSlug: "main", Locale: "fr", Permissions: []string{"billing.read"}})
	if err != nil || response.GetHtml() != "<p>tenant.home t1 u1 main fr true</p>" {
		t.Fatalf("RenderSlot = %q, %v", response.GetHtml(), err)
	}
	if _, err := dispense(t, &slotPlugin{err: errors.New("boom")}).Plugin.RenderSlot(t.Context(), &pluginv1.RenderSlotRequest{}); status.Code(err) == codes.OK {
		t.Fatalf("a failing renderer = %v", err)
	}
	// A plugin without slots answers an empty slot.
	if response, err := dispense(t, &describingPlugin{}).Plugin.RenderSlot(t.Context(), &pluginv1.RenderSlotRequest{Slot: SlotTenantHome}); err != nil || response.GetHtml() != "" {
		t.Fatalf("plugin without slots = %q, %v", response.GetHtml(), err)
	}
}
