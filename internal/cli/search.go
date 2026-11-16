package cli

import (
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/beewii/rag/internal/adapter/driven/amoxtli"
	"github.com/beewii/rag/internal/adapter/driven/collectionaccess"
	"github.com/beewii/rag/internal/adapter/driven/indecisserve"
	"github.com/beewii/rag/internal/adapter/driven/indexsearch"
	"github.com/beewii/rag/internal/adapter/driven/persistence"
	"github.com/beewii/rag/internal/config"
	collectionservice "github.com/beewii/rag/internal/core/collections/service"
	indexingdomain "github.com/beewii/rag/internal/core/indexing/domain"
	"github.com/beewii/rag/internal/core/indexing/port/driven"
	"github.com/beewii/rag/internal/core/indexing/reindex"
	"github.com/beewii/rag/internal/core/indexing/retrieval"
	searchservice "github.com/beewii/rag/internal/core/search/service"
)

// newSearch composes the search of the Search screen and the retrieval of
// the retrieval API on one effective access service, one catalog store and
// one index adapter of the web process, which only searches and reads
// passages through it: a keyword search embeds no query, and opening a
// tenant index still runs the first-use setup of amoxtli, as in the workers.
// Retrieval embeds its query through indecis-serve when RAG_EMBEDDING_URL is
// set, and answers unavailable otherwise. The caller closes the returned
// function, which closes the index and the embedding client, before the
// application pool.
func newSearch(cfg config.Config, pool *pgxpool.Pool) (*searchservice.Catalog, *retrieval.Service, func(), error) {
	access, err := collectionservice.NewAccess(persistence.NewCollectionStore(pool))
	if err != nil {
		return nil, nil, nil, err
	}
	searchAccess, err := collectionaccess.NewSearch(access)
	if err != nil {
		return nil, nil, nil, err
	}
	indexAccess, err := collectionaccess.New(access)
	if err != nil {
		return nil, nil, nil, err
	}
	base, err := pgxpool.ParseConfig(cfg.DatabaseURL)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("parse PostgreSQL configuration: %w", err)
	}
	index, err := amoxtli.New(base, pool)
	if err != nil {
		return nil, nil, nil, err
	}
	closeAll := index.Close
	var embedder driven.Embedder
	if cfg.EmbeddingEnabled() {
		client, err := indecisserve.New(indecisserve.Options{URL: cfg.EmbeddingURL, APIKey: cfg.EmbeddingAPIKey, Timeout: cfg.EmbeddingTimeout,
			BatchSize: cfg.EmbeddingBatchSize, Concurrency: cfg.EmbeddingConcurrency})
		if err != nil {
			index.Close()
			return nil, nil, nil, err
		}
		embedder = client
		closeAll = func() {
			client.Close()
			index.Close()
		}
	}
	searcher, err := reindex.NewSearcher(persistence.NewReindexStore(pool), index, indexAccess, embedder, indexingdomain.Profiles())
	if err != nil {
		closeAll()
		return nil, nil, nil, err
	}
	keywords, err := indexsearch.New(searcher)
	if err != nil {
		closeAll()
		return nil, nil, nil, err
	}
	catalog, err := searchservice.New(searchAccess, persistence.NewSearchStore(pool), keywords)
	if err != nil {
		closeAll()
		return nil, nil, nil, err
	}
	retriever, err := retrieval.New(searcher, persistence.NewRetrievalStore(pool))
	if err != nil {
		closeAll()
		return nil, nil, nil, err
	}
	return catalog, retriever, closeAll, nil
}
