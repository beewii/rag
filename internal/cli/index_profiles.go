package cli

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/spf13/cobra"

	"github.com/beewii/rag/internal/adapter/driven/persistence"
	"github.com/beewii/rag/internal/config"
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

func newIndexCommand(options Options) *cobra.Command {
	root := &cobra.Command{Use: "index", Short: "Maintain the indexing profiles", Args: cobra.NoArgs}
	root.AddCommand(&cobra.Command{
		Use:   "retire-profile PROFILE",
		Short: "Drop the index of a profile no organization serves or builds",
		Long: "Drops the index schemas of PROFILE in every tenant and marks it retired, through the migration owner connection. " +
			"It refuses the target of RAG_INDEX_PROFILE, the target the indexing worker recorded, and a profile an organization serves or builds. " +
			"What the index held under that profile is lost; a later profile is built from the sources.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := options.LoadConfig()
			if err != nil {
				return err
			}
			if args[0] == cfg.IndexProfile {
				return fmt.Errorf("index profile %s is the target of RAG_INDEX_PROFILE", args[0])
			}
			dropped, err := options.RetireProfile(cmd.Context(), cfg, args[0])
			if err != nil {
				return err
			}
			_, err = fmt.Fprintf(options.Out, "Retired index profile %s; dropped %d index schemas.\n", args[0], dropped)
			return err
		},
	})
	return root
}

func retireIndexProfile(ctx context.Context, cfg config.Config, id string) (int, error) {
	pool, err := persistence.Open(ctx, cfg.DatabaseMigrationURL, cfg.DatabaseMaxConns)
	if err != nil {
		return 0, err
	}
	defer pool.Close()
	return persistence.RetireIndexProfile(ctx, pool, id)
}
