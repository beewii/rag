package persistence

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5/pgxpool"
)

// PluginGrantStore persists the roles plugin permissions are granted to, for
// the whole instance. It only adds grants: a seed never removes a row, so a
// grant outlives a manifest that drops it.
type PluginGrantStore struct {
	pool *pgxpool.Pool
}

func NewPluginGrantStore(pool *pgxpool.Pool) *PluginGrantStore {
	return &PluginGrantStore{pool: pool}
}

// SeedDefaultGrants records the default roles of each permission of plugin,
// keyed by permission, and keeps every grant already stored. Rows are
// inserted in key and role order: two servers seeding the same new rows then
// wait on the same first row instead of on each other.
func (s *PluginGrantStore) SeedDefaultGrants(ctx context.Context, plugin string, defaults map[string][]string) error {
	var keys, roles []string
	for _, key := range slices.Sorted(maps.Keys(defaults)) {
		for _, role := range slices.Sorted(slices.Values(defaults[key])) {
			keys, roles = append(keys, key), append(roles, role)
		}
	}
	if len(keys) == 0 {
		return nil
	}
	_, err := s.pool.Exec(ctx, `INSERT INTO plugin_role_grants (plugin_name, permission_key, role)
		SELECT $1, key, role FROM unnest($2::text[], $3::text[]) WITH ORDINALITY AS input (key, role, position)
		ORDER BY position
		ON CONFLICT DO NOTHING`, plugin, keys, roles)
	if err != nil {
		return fmt.Errorf("seed plugin role grants: %w", err)
	}
	return nil
}

// GrantedPermissions returns, by plugin, the permission keys granted to any
// of roles, whether or not the plugin still declares them.
func (s *PluginGrantStore) GrantedPermissions(ctx context.Context, roles []string) (map[string][]string, error) {
	granted := map[string][]string{}
	if len(roles) == 0 {
		return granted, nil
	}
	rows, err := s.pool.Query(ctx, `SELECT DISTINCT plugin_name, permission_key FROM plugin_role_grants WHERE role = ANY($1) ORDER BY 1, 2`, roles)
	if err != nil {
		return nil, fmt.Errorf("read plugin role grants: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var plugin, key string
		if err := rows.Scan(&plugin, &key); err != nil {
			return nil, fmt.Errorf("read plugin role grants: %w", err)
		}
		granted[plugin] = append(granted[plugin], key)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read plugin role grants: %w", err)
	}
	return granted, nil
}
