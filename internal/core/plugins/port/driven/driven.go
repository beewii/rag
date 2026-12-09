// Package driven declares what the plugin activation use cases require.
package driven

import (
	"context"
	"time"

	"github.com/beewii/rag/internal/core/plugins/domain"
)

// Store keeps the offers and the activations.
type Store interface {
	// Offers returns every offer the platform recorded.
	Offers(ctx context.Context) ([]domain.Offer, error)
	// ReplaceOffer stores offer if the current revision is expected, then
	// turns the plugin off for every live tenant it no longer covers, in the
	// same transaction, and returns those tenants.
	ReplaceOffer(ctx context.Context, actor domain.PlatformActor, offer domain.Offer, expected int64) (withdrawn []string, err error)
	// OfferToAllTenants offers the plugin to every tenant, without a
	// platform actor, unless it already is: such an offer withdraws nothing.
	OfferToAllTenants(ctx context.Context, plugin string) error
	// Activations returns, for one tenant, every plugin offered to it or
	// enabled by it once.
	Activations(ctx context.Context, tenantID string) ([]domain.Activation, error)
	// Enable turns the plugin on for the tenant if it is offered there and
	// reports whether it was off.
	Enable(ctx context.Context, actor domain.TenantActor, plugin string) (bool, error)
	// Disable turns the plugin off for the tenant and reports whether it was
	// on.
	Disable(ctx context.Context, actor domain.TenantActor, plugin string) (bool, error)
}

// Hooks calls the lifecycle hooks of the plugins.
type Hooks interface {
	OnEnable(ctx context.Context, plugin, tenantID string) error
	OnDisable(ctx context.Context, plugin, tenantID string) error
	// OnTenantPurge tells the listed tenant plugins and every platform
	// plugin about the purge of the tenant, each failure logged.
	OnTenantPurge(ctx context.Context, tenantID string, tenantPlugins []string)
}

// EventStore keeps the position of each subscribed plugin in the change
// feed and the event it is being delivered.
type EventStore interface {
	// Subscribe gives plugin a position at the safe horizon of the feed
	// unless it has one.
	Subscribe(ctx context.Context, plugin string) error
	// Claim leases, for lease, the first event of eventTypes after the
	// position of plugin, once its next attempt is due and no unexpired
	// lease holds it. It returns false when there is none, after moving the
	// position past the events of other types up to the horizon.
	Claim(ctx context.Context, plugin string, eventTypes []string, lease time.Duration) (domain.EventClaim, bool, error)
	// Complete moves the position past the claimed event; delivered tells
	// a delivery from an event the plugin does not receive.
	Complete(ctx context.Context, claim domain.EventClaim, delivered bool) error
	// Retry counts a failed attempt and makes the event due after delay.
	Retry(ctx context.Context, claim domain.EventClaim, failure domain.Failure, delay time.Duration) error
	// Release makes the event due after delay without counting an attempt.
	Release(ctx context.Context, claim domain.EventClaim, delay time.Duration) error
	// Fail records the event as failed and moves the position past it.
	Fail(ctx context.Context, claim domain.EventClaim, failure domain.Failure) error
	// Statuses returns the delivery state of every plugin with a position.
	Statuses(ctx context.Context) ([]domain.EventStatus, error)
}

// EventDeliverer hands events to the running plugins.
type EventDeliverer interface {
	// Subscription returns what the running process of plugin subscribes
	// to; false when it is not loaded.
	Subscription(plugin string) (domain.Subscription, bool)
	// DeliverEvent calls the plugin under ctx if its running process still
	// has the scope platform says, the one the caller checked the tenant
	// against. It returns an error wrapping domain.ErrPluginUnavailable for
	// a process that is not running or changed scope, and
	// domain.ErrNotSubscribed for one that no longer subscribes to the type.
	DeliverEvent(ctx context.Context, plugin string, platform bool, event domain.Event) error
}
