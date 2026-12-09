// Package driven declares what the plugin activation use cases require.
package driven

import (
	"context"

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
