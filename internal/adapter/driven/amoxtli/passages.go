package amoxtli

import (
	"context"
	"net/url"

	"github.com/jackc/pgx/v5"

	"github.com/beewii/rag/internal/core/indexing/domain"
)

// Passages reads the text of passages back from the chunks amoxtli keeps,
// which it offers no method to read: the query is tied to its tables, and an
// amoxtli upgrade reviews it as a schema change. It runs on the pool of the
// tenant schema, selects each passage by its document source, which names
// the organization, and its section, and keeps only chunks of the amoxtli
// collection of the organization, the boundary of every search.
func (a *Adapter) Passages(ctx context.Context, scope domain.Scope, profile domain.Profile, passages []domain.PassageRef) ([]domain.PassageText, error) {
	if err := validate(scope, profile); err != nil {
		return nil, err
	}
	if len(passages) == 0 {
		return nil, nil
	}
	sources, sections := make([]string, len(passages)), make([]string, len(passages))
	for i, passage := range passages {
		if err := domain.ValidateDocumentID(passage.DocumentID); err != nil {
			return nil, err
		}
		sources[i], sections[i] = source(scope.OrganizationID(), passage.DocumentID).String(), passage.PassageID
	}
	key := indexKey{scope.TenantID(), profile.Storage}
	tenant, err := a.acquire(ctx, key, profile)
	if err != nil {
		return nil, err
	}
	rows, err := tenant.pool.Query(ctx, `
		SELECT c.source, c.section_id, string_agg(c.content, '' ORDER BY c.chunk_index)
		FROM amoxtli_chunks c
		JOIN unnest($1::text[], $2::text[]) AS asked (source, section_id) ON asked.source = c.source AND asked.section_id = c.section_id
		WHERE EXISTS (SELECT 1 FROM amoxtli_chunk_collections cc WHERE cc.chunk_id = c.id AND cc.collection_id = $3)
		GROUP BY c.source, c.section_id`, sources, sections, scope.OrganizationID())
	var texts []domain.PassageText
	if err == nil {
		texts, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (domain.PassageText, error) {
			var raw string
			var text domain.PassageText
			if err := row.Scan(&raw, &text.PassageID, &text.Text); err != nil {
				return text, err
			}
			text.DocumentID = raw
			return text, nil
		})
	}
	tenant.use.RUnlock()
	if err != nil {
		return nil, a.failed(key, tenant, "read passages", err)
	}
	// A source of another organization never matches the sources asked for;
	// mapping it back drops it all the same.
	kept := texts[:0]
	for _, text := range texts {
		raw, err := url.Parse(text.DocumentID)
		if err != nil {
			continue
		}
		if id, ok := documentID(scope.OrganizationID(), raw); ok {
			text.DocumentID = id
			kept = append(kept, text)
		}
	}
	return kept, nil
}
