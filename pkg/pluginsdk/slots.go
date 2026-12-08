// SPDX-License-Identifier: Apache-2.0

package pluginsdk

import (
	"context"
	"slices"

	"github.com/beewii/rag/pkg/pluginsdk/pluginv1"
)

// SlotRequest is the page a slot renders into: the tenant and the visitor,
// the organization on SlotTenantHome, the language to answer in and the
// permissions of the plugin the visitor is granted.
type SlotRequest struct {
	Slot             string
	TenantID         string
	UserID           string
	OrganizationSlug string
	Locale           string
	Permissions      []string
}

// HasPermission reports whether the visitor is granted key.
func (r SlotRequest) HasPermission(key string) bool { return slices.Contains(r.Permissions, key) }

// SlotRenderer answers the HTML of the slots the manifest declares, which
// the host inserts into its page as it is, under the host Content Security
// Policy: no inline script or style. The host calls it on every render of
// the page under a short deadline, for a tenant that enabled the plugin and
// a visitor granted the slot's permission; an error, a timeout or an empty
// answer leaves the slot empty.
type SlotRenderer interface {
	RenderSlot(ctx context.Context, request SlotRequest) (string, error)
}

func (s *pluginServer) RenderSlot(ctx context.Context, request *pluginv1.RenderSlotRequest) (*pluginv1.RenderSlotResponse, error) {
	renderer, ok := s.impl.(SlotRenderer)
	if !ok {
		return &pluginv1.RenderSlotResponse{}, nil
	}
	html, err := renderer.RenderSlot(ctx, SlotRequest{
		Slot:             request.GetSlot(),
		TenantID:         request.GetTenantId(),
		UserID:           request.GetUserId(),
		OrganizationSlug: request.GetOrganizationSlug(),
		Locale:           request.GetLocale(),
		Permissions:      slices.Clone(request.GetPermissions()),
	})
	if err != nil {
		return nil, hookError(ctx, err)
	}
	return &pluginv1.RenderSlotResponse{Html: html}, nil
}
