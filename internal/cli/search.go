package cli

import (
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/beewii/rag/internal/adapter/driven/amoxtli"
	"github.com/beewii/rag/internal/adapter/driven/collectionaccess"
	"github.com/beewii/rag/internal/adapter/driven/indexsearch"
	"github.com/beewii/rag/internal/adapter/driven/persistence"
	"github.com/beewii/rag/internal/config"
	collectionservice "github.com/beewii/rag/internal/core/collections/service"
	indexingdomain "github.com/beewii/rag/internal/core/indexing/domain"
	"github.com/beewii/rag/internal/core/indexing/reindex"
	searchservice "github.com/beewii/rag/internal/core/search/service"
)

// newSearch composes the search of the Search screen: the effective access
// service, the catalog store, and an index adapter of its own. The web
// process only searches and reads passages through it, and a keyword search
// embeds no query; opening a tenant index still runs the first-use setup of
// amoxtli, as in the workers. The caller closes the index before the
// application pool.
func newSearch(cfg config.Config, pool *pgxpool.Pool) (*searchservice.Catalog, func(), error) {
	access, err := collectionservice.NewAccess(persistence.NewCollectionStore(pool))
	if err != nil {
		return nil, nil, err
	}
	searchAccess, err := collectionaccess.NewSearch(access)
	if err != nil {
		return nil, nil, err
	}
	indexAccess, err := collectionaccess.New(access)
	if err != nil {
		return nil, nil, err
	}
	base, err := pgxpool.ParseConfig(cfg.DatabaseURL)
	if err != nil {
		return nil, nil, fmt.Errorf("parse PostgreSQL configuration: %w", err)
	}
	index, err := amoxtli.New(base, pool)
	if err != nil {
		return nil, nil, err
	}
	searcher, err := reindex.NewSearcher(persistence.NewReindexStore(pool), index, indexAccess, nil, indexingdomain.Profiles())
	if err != nil {
		index.Close()
		return nil, nil, err
	}
	keywords, err := indexsearch.New(searcher)
	if err != nil {
		index.Close()
		return nil, nil, err
	}
	catalog, err := searchservice.New(searchAccess, persistence.NewSearchStore(pool), keywords)
	if err != nil {
		index.Close()
		return nil, nil, err
	}
	return catalog, index.Close, nil
}
