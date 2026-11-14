package persistence

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"
)

// IndexProfile is the registration of an indexing profile by a migration:
// its identifier, the storage number of its index schemas and the dimension
// of its vectors. The code holds the rest of its definition.
type IndexProfile struct {
	ID        string
	Storage   int
	Dimension int
	Retired   bool
}

// ListIndexProfiles returns every registered profile, in storage order.
func ListIndexProfiles(ctx context.Context, pool *pgxpool.Pool) ([]IndexProfile, error) {
	rows, err := pool.Query(ctx, `SELECT id, storage_number, dimension, retired_at IS NOT NULL FROM index_profiles ORDER BY storage_number`)
	if err != nil {
		return nil, fmt.Errorf("list index profiles: %w", err)
	}
	defer rows.Close()
	var profiles []IndexProfile
	for rows.Next() {
		var profile IndexProfile
		if err := rows.Scan(&profile.ID, &profile.Storage, &profile.Dimension, &profile.Retired); err != nil {
			return nil, fmt.Errorf("read index profile: %w", err)
		}
		profiles = append(profiles, profile)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list index profiles: %w", err)
	}
	return profiles, nil
}
