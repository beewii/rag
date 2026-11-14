package cli

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/beewii/rag/internal/adapter/driven/persistence"
	indexing "github.com/beewii/rag/internal/core/indexing/domain"
)

// indexProfiles returns the target profile and every profile in use: the
// profiles the migrations registered and did not retire, each matched with
// its definition in the code. A registration this binary does not define, or
// defines otherwise, and a target that is unknown or retired, are refused
// before any index work.
func indexProfiles(ctx context.Context, pool *pgxpool.Pool, target string) (indexing.Profile, []indexing.Profile, error) {
	registered, err := persistence.ListIndexProfiles(ctx, pool)
	if err != nil {
		return indexing.Profile{}, nil, err
	}
	return resolveIndexProfiles(registered, target)
}

func resolveIndexProfiles(registered []persistence.IndexProfile, target string) (indexing.Profile, []indexing.Profile, error) {
	var (
		active  []indexing.Profile
		current indexing.Profile
		found   bool
	)
	for _, registration := range registered {
		if registration.Retired {
			if registration.ID == target {
				return indexing.Profile{}, nil, fmt.Errorf("index profile %s is retired", target)
			}
			continue
		}
		profile, ok := indexing.LookupProfile(registration.ID)
		if !ok {
			return indexing.Profile{}, nil, fmt.Errorf("index profile %s is registered but not defined by this binary", registration.ID)
		}
		if profile.Storage != registration.Storage || profile.Model.Dimension != registration.Dimension {
			return indexing.Profile{}, nil, fmt.Errorf("index profile %s is registered with storage %d and dimension %d, defined with %d and %d",
				registration.ID, registration.Storage, registration.Dimension, profile.Storage, profile.Model.Dimension)
		}
		active = append(active, profile)
		if profile.ID() == target {
			current, found = profile, true
		}
	}
	if !found {
		return indexing.Profile{}, nil, fmt.Errorf("index profile %s is not registered", target)
	}
	return current, active, nil
}
