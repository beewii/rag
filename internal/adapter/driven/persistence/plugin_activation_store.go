package persistence

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	plugindomain "github.com/beewii/rag/internal/core/plugins/domain"
	tenancydomain "github.com/beewii/rag/internal/core/tenancy/domain"
)

// PluginActivationStore keeps the offers of tenant plugins, instance-wide,
// and their activations, under the row security of each tenant.
type PluginActivationStore struct {
	pool *pgxpool.Pool
}

func NewPluginActivationStore(pool *pgxpool.Pool) *PluginActivationStore {
	return &PluginActivationStore{pool: pool}
}

func (s *PluginActivationStore) Offers(ctx context.Context) ([]plugindomain.Offer, error) {
	rows, err := s.pool.Query(ctx, `SELECT o.plugin_name, o.all_tenants, o.revision,
		COALESCE(array_agg(t.tenant_id::text ORDER BY t.tenant_id) FILTER (WHERE t.tenant_id IS NOT NULL), '{}')
		FROM plugin_offers o LEFT JOIN plugin_offer_tenants t ON t.plugin_name = o.plugin_name
		GROUP BY o.plugin_name ORDER BY o.plugin_name`)
	if err != nil {
		return nil, fmt.Errorf("read plugin offers: %w", err)
	}
	offers, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (plugindomain.Offer, error) {
		var offer plugindomain.Offer
		err := row.Scan(&offer.Plugin, &offer.AllTenants, &offer.Revision, &offer.TenantIDs)
		return offer, err
	})
	if err != nil {
		return nil, fmt.Errorf("read plugin offers: %w", err)
	}
	return offers, nil
}

// ReplaceOffer locks the offer row, so it is serialized with every enable of
// the plugin, which holds that row in share mode until it commits.
func (s *PluginActivationStore) ReplaceOffer(ctx context.Context, actor plugindomain.PlatformActor, offer plugindomain.Offer, expected int64) ([]string, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return nil, fmt.Errorf("begin plugin offer change: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := LockLifecycleWrites(ctx, tx); err != nil {
		return nil, err
	}
	var current int64
	err = tx.QueryRow(ctx, `SELECT revision FROM plugin_offers WHERE plugin_name = $1 FOR UPDATE`, offer.Plugin).Scan(&current)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		if expected != 0 {
			return nil, plugindomain.ErrRevisionConflict
		}
		// A concurrent first offer commits the row this insert waits on.
		tag, err := tx.Exec(ctx, `INSERT INTO plugin_offers (plugin_name, all_tenants, revision, updated_by) VALUES ($1, $2, 1, $3) ON CONFLICT DO NOTHING`, offer.Plugin, offer.AllTenants, actor.PrincipalID)
		if err != nil {
			return nil, fmt.Errorf("record plugin offer: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return nil, plugindomain.ErrRevisionConflict
		}
	case err != nil:
		return nil, fmt.Errorf("read plugin offer: %w", err)
	case current != expected:
		return nil, plugindomain.ErrRevisionConflict
	default:
		if _, err := tx.Exec(ctx, `UPDATE plugin_offers SET all_tenants = $2, revision = revision + 1, updated_by = $3, updated_at = now() WHERE plugin_name = $1`, offer.Plugin, offer.AllTenants, actor.PrincipalID); err != nil {
			return nil, fmt.Errorf("record plugin offer: %w", err)
		}
		if _, err := tx.Exec(ctx, `DELETE FROM plugin_offer_tenants WHERE plugin_name = $1`, offer.Plugin); err != nil {
			return nil, fmt.Errorf("record plugin offer: %w", err)
		}
	}
	if len(offer.TenantIDs) > 0 {
		if _, err := tx.Exec(ctx, `INSERT INTO plugin_offer_tenants (plugin_name, tenant_id) SELECT $1, unnest($2::uuid[])`, offer.Plugin, offer.TenantIDs); err != nil {
			if isForeignKey(err) {
				return nil, plugindomain.ErrUnknownTenant
			}
			return nil, fmt.Errorf("record plugin offer: %w", err)
		}
	}
	rows, err := tx.Query(ctx, `SELECT tenant_id::text FROM plugin_enabled_tenants($1) AS enabled(tenant_id)`, offer.Plugin)
	if err != nil {
		return nil, fmt.Errorf("read plugin activations: %w", err)
	}
	enabled, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read plugin activations: %w", err)
	}
	var withdrawn []string
	for _, tenant := range enabled {
		if offer.Covers(tenant) {
			continue
		}
		if _, err := tx.Exec(ctx, `SELECT set_config('app.tenant_id', $1, true)`, tenant); err != nil {
			return nil, fmt.Errorf("set tenant transaction context: %w", err)
		}
		// A tenant pending deletion is frozen: the offer alone turns the
		// plugin off there.
		tag, err := tx.Exec(ctx, `UPDATE plugin_activations SET enabled = false, updated_at = now()
			WHERE tenant_id = $1 AND plugin_name = $2 AND enabled
			AND NOT EXISTS (SELECT 1 FROM tenants WHERE id = $1 AND deleted_at IS NOT NULL)`, tenant, offer.Plugin)
		if err != nil {
			return nil, fmt.Errorf("withdraw plugin: %w", err)
		}
		if tag.RowsAffected() == 0 {
			continue
		}
		if err := recordActivation(ctx, tx, tenant, offer.Plugin, "withdrawn", actor.PrincipalID); err != nil {
			return nil, err
		}
		withdrawn = append(withdrawn, tenant)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit plugin offer change: %w", err)
	}
	return withdrawn, nil
}

// OfferToAllTenants records an offer to every tenant without an actor, and
// changes an existing one, its revision included, only when it is narrower.
func (s *PluginActivationStore) OfferToAllTenants(ctx context.Context, plugin string) error {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return fmt.Errorf("begin plugin offer change: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := LockLifecycleWrites(ctx, tx); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `INSERT INTO plugin_offers (plugin_name, all_tenants, revision) VALUES ($1, true, 1)
		ON CONFLICT (plugin_name) DO UPDATE SET all_tenants = true, revision = plugin_offers.revision + 1, updated_by = NULL, updated_at = now()
		WHERE NOT plugin_offers.all_tenants`, plugin)
	if err != nil {
		return fmt.Errorf("record plugin offer: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, `DELETE FROM plugin_offer_tenants WHERE plugin_name = $1`, plugin); err != nil {
		return fmt.Errorf("record plugin offer: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit plugin offer change: %w", err)
	}
	return nil
}

func (s *PluginActivationStore) Activations(ctx context.Context, tenantID string) ([]plugindomain.Activation, error) {
	var activations []plugindomain.Activation
	err := withTenantReadOnly(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT p.plugin_name,
			COALESCE(o.all_tenants, false) OR t.tenant_id IS NOT NULL,
			COALESCE(a.enabled, false), a.tenant_id IS NOT NULL
			FROM (SELECT plugin_name FROM plugin_offers UNION SELECT plugin_name FROM plugin_activations WHERE tenant_id = $1) p
			LEFT JOIN plugin_offers o ON o.plugin_name = p.plugin_name
			LEFT JOIN plugin_offer_tenants t ON t.plugin_name = p.plugin_name AND t.tenant_id = $1
			LEFT JOIN plugin_activations a ON a.plugin_name = p.plugin_name AND a.tenant_id = $1
			ORDER BY p.plugin_name`, tenantID)
		if err != nil {
			return err
		}
		activations, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (plugindomain.Activation, error) {
			var activation plugindomain.Activation
			err := row.Scan(&activation.Plugin, &activation.Offered, &activation.Enabled, &activation.Recorded)
			return activation, err
		})
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("read plugin activations: %w", err)
	}
	return activations, nil
}

func (s *PluginActivationStore) Enable(ctx context.Context, actor plugindomain.TenantActor, plugin string) (bool, error) {
	changed := false
	err := withTenant(ctx, s.pool, actor.TenantID, func(tx pgx.Tx) error {
		if err := RequireLiveResource(ctx, tx, "tenant", actor.TenantID, actor.TenantID); err != nil {
			return err
		}
		// Held until commit, so an offer change waits for this enable and
		// then sees it.
		var all bool
		err := tx.QueryRow(ctx, `SELECT all_tenants FROM plugin_offers WHERE plugin_name = $1 FOR SHARE`, plugin).Scan(&all)
		if errors.Is(err, pgx.ErrNoRows) {
			return plugindomain.ErrNotOffered
		}
		if err != nil {
			return err
		}
		if !all {
			var listed bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM plugin_offer_tenants WHERE plugin_name = $1 AND tenant_id = $2)`, plugin, actor.TenantID).Scan(&listed); err != nil {
				return err
			}
			if !listed {
				return plugindomain.ErrNotOffered
			}
		}
		tag, err := tx.Exec(ctx, `INSERT INTO plugin_activations (tenant_id, plugin_name, enabled) VALUES ($1, $2, true)
			ON CONFLICT (tenant_id, plugin_name) DO UPDATE SET enabled = true, updated_at = now() WHERE NOT plugin_activations.enabled`, actor.TenantID, plugin)
		if err != nil {
			return err
		}
		if changed = tag.RowsAffected() == 1; !changed {
			return nil
		}
		return recordActivation(ctx, tx, actor.TenantID, plugin, "enabled", actor.UserID)
	})
	return changed, activationError(err)
}

func (s *PluginActivationStore) Disable(ctx context.Context, actor plugindomain.TenantActor, plugin string) (bool, error) {
	changed := false
	err := withTenant(ctx, s.pool, actor.TenantID, func(tx pgx.Tx) error {
		if err := RequireLiveResource(ctx, tx, "tenant", actor.TenantID, actor.TenantID); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `UPDATE plugin_activations SET enabled = false, updated_at = now() WHERE tenant_id = $1 AND plugin_name = $2 AND enabled`, actor.TenantID, plugin)
		if err != nil {
			return err
		}
		if changed = tag.RowsAffected() == 1; !changed {
			return nil
		}
		return recordActivation(ctx, tx, actor.TenantID, plugin, "disabled", actor.UserID)
	})
	return changed, activationError(err)
}

func recordActivation(ctx context.Context, tx pgx.Tx, tenantID, plugin, action, actorID string) error {
	if _, err := tx.Exec(ctx, `INSERT INTO plugin_activation_events (tenant_id, plugin_name, action, actor_id) VALUES ($1, $2, $3, $4)`, tenantID, plugin, action, actorID); err != nil {
		return fmt.Errorf("record plugin activation: %w", err)
	}
	return nil
}

func activationError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, tenancydomain.ErrDeleted):
		return plugindomain.ErrFrozen
	}
	return fmt.Errorf("change plugin activation: %w", err)
}
