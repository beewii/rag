package amoxtli

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/bornholm/amoxtli/index"
	"github.com/bornholm/amoxtli/model"

	"github.com/beewii/rag/internal/core/indexing/domain"
)

// hybridCandidates is the depth of each ranking of a hybrid search: amoxtli
// fuses the candidates both rankings return, so a passage second in both,
// which fuses best, must be among them whatever the limit.
const hybridCandidates = 40

// HybridSearch runs the full-text and the vector rankings of amoxtli on the
// hybrid index, both filtered by the organization collection and the entry
// key inside their query, and fused by amoxtli by reciprocal rank. The
// vector is the one the caller computed for the query: the index serves it
// from the context and calls no model. Each ranking returns its best
// hybridCandidates chunks, or limit when it is larger, and amoxtli as many
// documents, each scored by its best passage; the best limit passages of
// those candidates always lie among them.
func (a *Adapter) HybridSearch(ctx context.Context, scope domain.Scope, profile domain.Profile, query string, embedding []float32, limit int, documentIDs []string) ([]domain.ScoredPassage, error) {
	if err := validate(scope, profile); err != nil {
		return nil, err
	}
	if strings.TrimSpace(query) == "" || !utf8.ValidString(query) {
		return nil, fmt.Errorf("%w: a hybrid search needs a query", domain.ErrInvalidSearch)
	}
	if len(embedding) != profile.Model.Dimension {
		return nil, fmt.Errorf("%w: the query vector does not have the dimension of the profile", domain.ErrInvalidSearch)
	}
	if limit < 1 || limit > domain.MaxSearchLimit {
		return nil, fmt.Errorf("%w: limit must be between 1 and %d", domain.ErrInvalidSearch, domain.MaxSearchLimit)
	}
	if err := domain.ValidateSearchDocuments(documentIDs); err != nil {
		return nil, err
	}
	values := make([]any, len(documentIDs))
	for i, id := range documentIDs {
		values[i] = id
	}
	key := indexKey{scope.TenantID(), profile.Storage}
	tenant, err := a.acquire(ctx, key, profile)
	if err != nil {
		return nil, err
	}
	found, err := tenant.hybrid.SearchFiltered(withQueryVector(ctx, query, embedding), query, index.Filter{index.In(entryKey, values...)}, index.SearchOptions{
		MaxResults:  max(limit, hybridCandidates),
		Collections: []model.CollectionID{model.CollectionID(scope.OrganizationID())},
	})
	tenant.use.RUnlock()
	if err != nil {
		return nil, a.failed(key, tenant, "hybrid search", err)
	}
	return scoredPassages(scope.OrganizationID(), found, limit), nil
}

// scoredPassages flattens the passages of the documents amoxtli found, with
// their fused scores, best first, and keeps the best limit of them. Equal
// scores fall back to the document, then the passage, so one search always
// returns one order. A source of another organization is dropped.
func scoredPassages(organizationID string, found []*index.SearchResult, limit int) []domain.ScoredPassage {
	var passages []domain.ScoredPassage
	for _, item := range found {
		id, ok := documentID(organizationID, item.Source)
		if !ok {
			continue
		}
		for section, score := range item.SectionScores {
			passages = append(passages, domain.ScoredPassage{PassageRef: domain.PassageRef{DocumentID: id, PassageID: string(section)}, Score: score})
		}
	}
	slices.SortFunc(passages, func(x, y domain.ScoredPassage) int {
		if c := cmp.Compare(y.Score, x.Score); c != 0 {
			return c
		}
		if c := strings.Compare(x.DocumentID, y.DocumentID); c != 0 {
			return c
		}
		return strings.Compare(x.PassageID, y.PassageID)
	})
	if len(passages) > limit {
		passages = passages[:limit]
	}
	return passages
}
