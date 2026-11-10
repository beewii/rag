// Package driven declares the search engine seam consumed by indexing.
package driven

import (
	"context"

	"github.com/beewii/rag/internal/core/indexing/domain"
)

// Index stores and searches passages within one tenant and organization.
// Every method takes a Scope: an unscoped search does not exist.
type Index interface {
	// Replace indexes the document, replacing the passages previously indexed
	// under the same identifier in the same scope.
	Replace(ctx context.Context, scope domain.Scope, document domain.Document) error
	// Delete removes the document from the scope. Deleting an absent document
	// succeeds.
	Delete(ctx context.Context, scope domain.Scope, documentID string) error
	Search(ctx context.Context, scope domain.Scope, query string, limit int) ([]domain.SearchResult, error)
}
