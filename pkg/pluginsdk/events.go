// SPDX-License-Identifier: Apache-2.0

package pluginsdk

import (
	"context"
	"encoding/json"
	"time"

	"github.com/beewii/rag/pkg/pluginsdk/pluginv1"
)

// Event is one fact of the application's change feed: a resource of a tenant
// was created, changed or deleted. It names the resource, not its content,
// which the plugin reads through the plugin_api views when it needs it.
type Event struct {
	// ID identifies the event across deliveries: a handler that sees an ID
	// again has already been given it.
	ID string
	// Sequence orders the events of the feed.
	Sequence     int64
	Type         string
	TenantID     string
	ResourceType string
	// ResourceKey is the key of the resource, a JSON object.
	ResourceKey json.RawMessage
	ETag        string
	OccurredAt  time.Time
}

// EventHandler receives the events of the types the manifest lists in
// EventTypes: a tenant plugin those of the tenants that enabled it, a
// platform plugin those of every tenant. Delivery is at least once and in
// order, under a deadline: the host retries an event the handler failed,
// with a growing delay, and moves past it once the attempts are exhausted,
// so a handler must be idempotent on Event.ID.
type EventHandler interface {
	HandleEvent(ctx context.Context, event Event) error
}

func (s *pluginServer) HandleEvent(ctx context.Context, request *pluginv1.HandleEventRequest) (*pluginv1.HookResponse, error) {
	if handler, ok := s.impl.(EventHandler); ok {
		event := Event{
			ID:           request.GetId(),
			Sequence:     request.GetSequence(),
			Type:         request.GetType(),
			TenantID:     request.GetTenantId(),
			ResourceType: request.GetResourceType(),
			ResourceKey:  json.RawMessage(request.GetResourceKey()),
			ETag:         request.GetEtag(),
			OccurredAt:   time.UnixMicro(request.GetOccurredAtUnixMicros()).UTC(),
		}
		if err := handler.HandleEvent(ctx, event); err != nil {
			return nil, hookError(ctx, err)
		}
	}
	return &pluginv1.HookResponse{}, nil
}
