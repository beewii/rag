// Package driven declares the search engine and embedding seams consumed by
// indexing.
package driven

import (
	"context"

	"github.com/beewii/rag/internal/core/indexing/domain"
)

// Index stores and searches passages within one tenant and organization,
// under one indexing profile. Every method takes a Scope and a Profile: an
// unscoped search does not exist, and a search reads the passages of its
// profile only, so vectors of two profiles never mix.
type Index interface {
	// Replace indexes the document under the profile, replacing the passages
	// previously indexed there under the same identifier in the same scope.
	// Every passage carries its vector, of exactly the dimension of the
	// profile; a document that fails Document.ValidateFor is refused before
	// any write. Replace and Delete refuse a scope whose tenant or
	// organization is deleted with ErrOwnerDeleted.
	Replace(ctx context.Context, scope domain.Scope, profile domain.Profile, document domain.Document) error
	// Delete removes the document from the scope under the profile only.
	// Deleting an absent document succeeds.
	Delete(ctx context.Context, scope domain.Scope, profile domain.Profile, documentID string) error
	// Apply writes the passages of an indexing task under the profile: it
	// replaces the document as Replace does, or deletes it when it has no
	// passage. It writes only while the task of fence exists, at its
	// revision and under its lease, and holds the task until the write ends,
	// so neither a stale worker nor a removal that deleted the task first
	// is undone; otherwise it is ErrFenced and writes nothing.
	Apply(ctx context.Context, scope domain.Scope, profile domain.Profile, fence domain.Fence, document domain.Document) error
	// Search returns the best matching passages of the profile among the
	// documents named, at most limit of them, grouped by document, best
	// document first. The filter applies before ranking and the limit, so a
	// passage of another document never takes a place; an empty or oversized
	// filter is refused, never read as no filter. A document indexed without
	// its identifier as filterable metadata matches nothing. It is lexical:
	// no query is embedded. The limit bounds passages, not documents: several
	// passages of one document count separately. Only reindex.Searcher calls
	// it, with the documents the effective access of the member allows.
	Search(ctx context.Context, scope domain.Scope, profile domain.Profile, query string, limit int, documentIDs []string) ([]domain.SearchResult, error)
	// HybridSearch returns the best passages of the profile among the
	// documents named, at most limit of them, best first by the score that
	// fuses a full-text ranking of query and a vector ranking of embedding,
	// the vector of query under the model of the profile, of exactly its
	// dimension. The filter applies inside both rankings, before their
	// fusion and the limit; an empty or oversized filter is refused. The
	// limit counts passages, several of one document included. The index
	// calls no model: the caller embedded the query. Only reindex.Searcher
	// calls it, with the documents the effective access of the member allows.
	HybridSearch(ctx context.Context, scope domain.Scope, profile domain.Profile, query string, embedding []float32, limit int, documentIDs []string) ([]domain.ScoredPassage, error)
	// Passages reads back the text the index keeps for the passages named,
	// under the profile and within the organization of the scope: a passage
	// of another organization, or no longer indexed, is omitted. Only
	// reindex.Searcher calls it, for passages its search just returned.
	Passages(ctx context.Context, scope domain.Scope, profile domain.Profile, passages []domain.PassageRef) ([]domain.PassageText, error)
}

// Access answers the documents a member may read, from the effective access
// service of the collections context, which an adapter wires to this port.
type Access interface {
	// ReadableDocuments returns the documents of the organization the
	// account may read, or of the one collection it names, without
	// duplicates. A collection it may not read is ErrUnknownCollection, and a
	// set above MaxSearchDocuments is ErrTooManyDocuments.
	ReadableDocuments(ctx context.Context, scope domain.Scope, accountID, collectionID string) ([]string, error)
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
