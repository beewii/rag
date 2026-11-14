// Package driven declares the search engine and embedding seams consumed by
// indexing.
package driven

import (
	"context"

	"github.com/beewii/rag/internal/core/indexing/domain"
)

// Index stores and searches passages within one tenant and organization.
// Every method takes a Scope: an unscoped search does not exist.
type Index interface {
	// Replace indexes the document, replacing the passages previously indexed
	// under the same identifier in the same scope. Replace and Delete refuse
	// a scope whose tenant or organization is deleted with ErrOwnerDeleted.
	Replace(ctx context.Context, scope domain.Scope, document domain.Document) error
	// Delete removes the document from the scope. Deleting an absent document
	// succeeds.
	Delete(ctx context.Context, scope domain.Scope, documentID string) error
	// Search returns the best matching passages, at most limit of them,
	// grouped by document, best document first. The limit bounds passages,
	// not documents: several passages of one document count separately, and
	// so do the pieces of a passage long enough for the engine to split.
	// Those pieces come back as one passage, so a search may return fewer
	// passages than limit even when more match.
	Search(ctx context.Context, scope domain.Scope, query string, limit int) ([]domain.SearchResult, error)
}

// Embedder computes the vectors of texts with the model of a profile. It
// returns one vector per text, in the order of the texts, each of exactly the
// dimension of the model, or an error and no vector. A failure wraps
// ErrEmbeddingRefused, ErrEmbeddingUnavailable or ErrEmbeddingMisconfigured,
// or is the error of ctx. The texts are document content: an implementation
// never keeps, logs or quotes them.
type Embedder interface {
	Embed(ctx context.Context, model domain.EmbeddingModel, texts []string) (domain.Embeddings, error)
}
