package persistence

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	indexing "github.com/beewii/rag/internal/core/indexing/domain"
	"github.com/beewii/rag/internal/core/indexing/retrieval"
)

// RetrievalStore names the documents and the collection of the passages a
// retrieval returns, within the tenant and organization of the scope, under
// row-level security.
type RetrievalStore struct{ pool *pgxpool.Pool }

var _ retrieval.MetadataStore = (*RetrievalStore)(nil)

func NewRetrievalStore(pool *pgxpool.Pool) *RetrievalStore { return &RetrievalStore{pool: pool} }

// Describe returns the collection and, by identifier, each of the documents
// named that is still in it, with its source. A document no longer in the
// catalog or in the collection is left out, and a collection that no longer
// exists names nothing.
func (s *RetrievalStore) Describe(ctx context.Context, scope indexing.Scope, collectionID string, documentIDs []string) (retrieval.Collection, map[string]retrieval.Document, error) {
	if len(documentIDs) == 0 {
		return retrieval.Collection{}, nil, nil
	}
	var collection retrieval.Collection
	documents := make(map[string]retrieval.Document, len(documentIDs))
	err := withTenantReadOnly(ctx, s.pool, scope.TenantID(), func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `SELECT id, name FROM collections
			WHERE tenant_id = $1 AND organization_id = $2 AND id = $3`,
			scope.TenantID(), scope.OrganizationID(), collectionID).Scan(&collection.ID, &collection.Name)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT e.id, e.name, e.path, s.id, s.name
			FROM collection_documents d
			JOIN catalog_entries e ON e.tenant_id = d.tenant_id AND e.organization_id = d.organization_id AND e.id = d.entry_id
			JOIN sources s ON s.tenant_id = e.tenant_id AND s.organization_id = e.organization_id AND s.id = e.source_id
			WHERE d.tenant_id = $1 AND d.organization_id = $2 AND d.collection_id = $3 AND d.entry_id = ANY($4::uuid[])`,
			scope.TenantID(), scope.OrganizationID(), collectionID, documentIDs)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var document retrieval.Document
			if err := rows.Scan(&document.ID, &document.Name, &document.Path, &document.Source.ID, &document.Source.Name); err != nil {
				return err
			}
			documents[document.ID] = document
		}
		return rows.Err()
	})
	if err != nil {
		return retrieval.Collection{}, nil, fmt.Errorf("describe the retrieved documents: %w", err)
	}
	return collection, documents, nil
}
