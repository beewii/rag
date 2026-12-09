// Package service orchestrates the offers and activations of tenant plugins
// and the lifecycle hooks that report them.
package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"

	"github.com/beewii/rag/internal/core/plugins/domain"
	"github.com/beewii/rag/internal/core/plugins/port/driven"
)

type Service struct {
	store  driven.Store
	hooks  driven.Hooks
	logger *slog.Logger
	// withdrawals tracks the disable hooks of withdrawals, which run after
	// the request that made them.
	withdrawals sync.WaitGroup
}

func New(store driven.Store, hooks driven.Hooks, logger *slog.Logger) (*Service, error) {
	if store == nil || hooks == nil || logger == nil {
		return nil, errors.New("plugin activation requires a store, hooks and a logger")
	}
	return &Service{store: store, hooks: hooks, logger: logger}, nil
}

// Offers returns the offers by plugin.
func (s *Service) Offers(ctx context.Context) (map[string]domain.Offer, error) {
	offers, err := s.store.Offers(ctx)
	if err != nil {
		return nil, fmt.Errorf("list plugin offers: %w", err)
	}
	byPlugin := make(map[string]domain.Offer, len(offers))
	for _, offer := range offers {
		byPlugin[offer.Plugin] = offer
	}
	return byPlugin, nil
}

// SetOffer replaces the offer of a plugin read at revision expected, then
// tells the plugin, one tenant after another and without holding the
// request, about every tenant the change turned it off for.
func (s *Service) SetOffer(ctx context.Context, actor domain.PlatformActor, offer domain.Offer, expected int64) error {
	offer, err := domain.NormalizeOffer(offer)
	if err != nil {
		return err
	}
	if _, err := domain.NormalizeID("principal_id", actor.PrincipalID); err != nil {
		return err
	}
	withdrawn, err := s.store.ReplaceOffer(ctx, actor, offer, expected)
	if err != nil {
		return fmt.Errorf("replace plugin offer: %w", err)
	}
	if len(withdrawn) > 0 {
		ctx = context.WithoutCancel(ctx)
		s.withdrawals.Go(func() {
			for _, tenant := range withdrawn {
				// A later offer and enable may have turned the plugin on
				// again while earlier hooks ran: a stale disable would then
				// reach an active plugin.
				active, err := s.Active(ctx, tenant, offer.Plugin)
				if err != nil {
					s.logger.WarnContext(ctx, "plugin disable hook skipped", "plugin", offer.Plugin, "tenant_id", tenant, "error", err)
					continue
				}
				if !active {
					s.disabled(ctx, offer.Plugin, tenant)
				}
			}
		})
	}
	return nil
}

// OfferToAllTenants offers every listed plugin to every tenant. A managed
// deployment has no platform console to offer a plugin from: each tenant
// plugin it runs is offered everywhere, and the tenants alone enable it.
func (s *Service) OfferToAllTenants(ctx context.Context, plugins []string) error {
	for _, plugin := range plugins {
		if _, err := domain.NormalizePlugin(plugin); err != nil {
			return err
		}
		if err := s.store.OfferToAllTenants(ctx, plugin); err != nil {
			return fmt.Errorf("offer plugin %s to every tenant: %w", plugin, err)
		}
	}
	return nil
}

// Activations returns the plugins offered to a tenant or enabled by it once.
func (s *Service) Activations(ctx context.Context, tenantID string) ([]domain.Activation, error) {
	if _, err := domain.NormalizeID("tenant_id", tenantID); err != nil {
		return nil, err
	}
	activations, err := s.store.Activations(ctx, tenantID)
	if err != nil {
		return nil, fmt.Errorf("list plugin activations: %w", err)
	}
	return activations, nil
}

// Active reports whether plugin serves the tenant: offered there and enabled.
func (s *Service) Active(ctx context.Context, tenantID, plugin string) (bool, error) {
	activation, err := s.activation(ctx, tenantID, plugin)
	return activation.Active(), err
}

// Enable turns an offered plugin on for the actor's tenant. OnEnable runs
// first, while the plugin is still off; its failure leaves it off. Enabling
// an active plugin does nothing.
func (s *Service) Enable(ctx context.Context, actor domain.TenantActor, plugin string) error {
	activation, err := s.activation(ctx, actor.TenantID, plugin)
	if err != nil {
		return err
	}
	if activation.Active() {
		return nil
	}
	if !activation.Offered {
		return domain.ErrNotOffered
	}
	if err := s.hooks.OnEnable(ctx, plugin, actor.TenantID); err != nil {
		return fmt.Errorf("%w: %w", domain.ErrHook, err)
	}
	// The store checks the offer and the tenant again: either may have
	// changed during the hook, which must then be idempotent.
	if _, err := s.store.Enable(ctx, actor, plugin); err != nil {
		return fmt.Errorf("enable plugin: %w", err)
	}
	return nil
}

// Disable turns a plugin off for the actor's tenant, then tells the plugin.
// Disabling a plugin that is off does nothing.
func (s *Service) Disable(ctx context.Context, actor domain.TenantActor, plugin string) error {
	if _, err := domain.NormalizeID("tenant_id", actor.TenantID); err != nil {
		return err
	}
	if _, err := domain.NormalizePlugin(plugin); err != nil {
		return err
	}
	changed, err := s.store.Disable(ctx, actor, plugin)
	if err != nil {
		return fmt.Errorf("disable plugin: %w", err)
	}
	if changed {
		s.disabled(ctx, plugin, actor.TenantID)
	}
	return nil
}

// NotifyTenantPurge tells every tenant plugin the tenant enabled once, and
// every platform plugin, that the tenant is about to be purged. It never
// fails: the purge goes on whatever the plugins answer.
func (s *Service) NotifyTenantPurge(ctx context.Context, tenantID string) {
	var plugins []string
	activations, err := s.Activations(ctx, tenantID)
	if err != nil {
		s.logger.ErrorContext(ctx, "list the plugins of a purged tenant", "error", err)
	}
	for _, activation := range activations {
		if activation.Recorded {
			plugins = append(plugins, activation.Plugin)
		}
	}
	s.hooks.OnTenantPurge(ctx, tenantID, plugins)
}

func (s *Service) activation(ctx context.Context, tenantID, plugin string) (domain.Activation, error) {
	if _, err := domain.NormalizePlugin(plugin); err != nil {
		return domain.Activation{}, err
	}
	activations, err := s.Activations(ctx, tenantID)
	if err != nil {
		return domain.Activation{}, err
	}
	for _, activation := range activations {
		if activation.Plugin == plugin {
			return activation, nil
		}
	}
	return domain.Activation{Plugin: plugin}, nil
}

// disabled tells the plugin about a committed change, which holds whatever
// it answers, even when the request that made it is gone.
func (s *Service) disabled(ctx context.Context, plugin, tenantID string) {
	ctx = context.WithoutCancel(ctx)
	if err := s.hooks.OnDisable(ctx, plugin, tenantID); err != nil {
		s.logger.WarnContext(ctx, "plugin disable hook failed", "plugin", plugin, "tenant_id", tenantID, "error", err)
	}
}
