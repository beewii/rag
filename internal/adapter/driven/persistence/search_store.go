package persistence

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/beewii/rag/internal/core/search/domain"
	"github.com/beewii/rag/internal/core/search/port/driven"
)

// SearchStore reads the catalog for the search context. Every query names
// the tenant and the organization and takes the readable set as a bound
// uuid[] parameter, applied in its WHERE clause before the ordering and the
// limit.
type SearchStore struct{ pool *pgxpool.Pool }

var _ driven.Store = (*SearchStore)(nil)

func NewSearchStore(pool *pgxpool.Pool) *SearchStore { return &SearchStore{pool: pool} }

func (s *SearchStore) SearchEntries(ctx context.Context, scope domain.Scope, entryIDs, collectionIDs []string, request domain.Request, limit int) (domain.Page, error) {
	if len(entryIDs) == 0 {
		return domain.Page{}, nil
	}
	var page domain.Page
	err := withTenantReadOnly(ctx, s.pool, scope.TenantID(), func(tx pgx.Tx) error {
		query := `SELECT e.id, e.source_id, s.name, e.name, e.path, e.content_type, e.modified_at
			FROM catalog_entries e
			JOIN sources s ON s.tenant_id = e.tenant_id AND s.organization_id = e.organization_id AND s.id = e.source_id
			WHERE e.tenant_id = $1 AND e.organization_id = $2 AND e.id = ANY($3::uuid[])`
		args := []any{scope.TenantID(), scope.OrganizationID(), entryIDs}
		add := func(condition string, value any) {
			args = append(args, value)
			query += fmt.Sprintf(condition, "$"+strconv.Itoa(len(args)))
		}
		if request.After != "" {
			// The cursor positions the page by the path of its entry, read
			// from the catalog whatever its access, and never returned.
			var path string
			err := tx.QueryRow(ctx, `SELECT path FROM catalog_entries WHERE tenant_id = $1 AND organization_id = $2 AND id = $3`,
				scope.TenantID(), scope.OrganizationID(), request.After).Scan(&path)
			if errors.Is(err, pgx.ErrNoRows) {
				return domain.ErrStaleCursor
			}
			if err != nil {
				return err
			}
			add(` AND (e.path, e.id) > (%s`, path)
			add(`, %s::uuid)`, request.After)
		}
		filterEntries(request.Filter, add)
		add(` ORDER BY e.path, e.id LIMIT %s`, limit+1)
		rows, err := tx.Query(ctx, query, args...)
		if err != nil {
			return err
		}
		results, err := pgx.CollectRows(rows, scanResult)
		if err != nil {
			return err
		}
		if len(results) > limit {
			results = results[:limit]
			page.Next = results[len(results)-1].EntryID
		}
		if err := labelResults(ctx, tx, scope, results, collectionIDs); err != nil {
			return err
		}
		page.Results = results
		return nil
	})
	if err != nil {
		if errors.Is(err, domain.ErrStaleCursor) {
			return domain.Page{}, err
		}
		return domain.Page{}, fmt.Errorf("search the catalog: %w", err)
	}
	return page, nil
}

// filterEntries adds the conditions of a filter on the entry e; the
// collection is applied by the readable set.
func filterEntries(filter domain.Filter, add func(condition string, value any)) {
	if filter.Contains != "" {
		// strpos matches the text literally: no pattern character to escape.
		// The path is stored COLLATE "C", under which lower folds ASCII only,
		// so it is folded under the default collation, as the name and the
		// text are.
		add(` AND (strpos(lower(e.name), lower(%[1]s)) > 0 OR strpos(lower(e.path COLLATE "default"), lower(%[1]s)) > 0)`, filter.Contains)
	}
	if filter.ContentType != "" {
		add(` AND lower(e.content_type) = lower(%s)`, filter.ContentType)
	}
	if filter.SourceID != "" {
		add(` AND e.source_id = %s::uuid`, filter.SourceID)
	}
	if filter.ModifiedFrom != nil {
		add(` AND e.modified_at >= %s`, *filter.ModifiedFrom)
	}
	if filter.ModifiedTo != nil {
		add(` AND e.modified_at <= %s`, *filter.ModifiedTo)
	}
}

func (s *SearchStore) FilterEntries(ctx context.Context, scope domain.Scope, entryIDs []string, filter domain.Filter) ([]string, error) {
	if len(entryIDs) == 0 {
		return nil, nil
	}
	var ids []string
	err := withTenantReadOnly(ctx, s.pool, scope.TenantID(), func(tx pgx.Tx) error {
		query := `SELECT e.id FROM catalog_entries e
			JOIN sources s ON s.tenant_id = e.tenant_id AND s.organization_id = e.organization_id AND s.id = e.source_id
			WHERE e.tenant_id = $1 AND e.organization_id = $2 AND e.id = ANY($3::uuid[])`
		args := []any{scope.TenantID(), scope.OrganizationID(), entryIDs}
		filterEntries(filter, func(condition string, value any) {
			args = append(args, value)
			query += fmt.Sprintf(condition, "$"+strconv.Itoa(len(args)))
		})
		rows, err := tx.Query(ctx, query, args...)
		if err != nil {
			return err
		}
		ids, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("filter the readable set: %w", err)
	}
	return ids, nil
}

func (s *SearchStore) DescribeEntries(ctx context.Context, scope domain.Scope, entryIDs, collectionIDs []string) ([]domain.Result, error) {
	if len(entryIDs) == 0 {
		return nil, nil
	}
	var results []domain.Result
	err := withTenantReadOnly(ctx, s.pool, scope.TenantID(), func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT e.id, e.source_id, s.name, e.name, e.path, e.content_type, e.modified_at
			FROM catalog_entries e
			JOIN sources s ON s.tenant_id = e.tenant_id AND s.organization_id = e.organization_id AND s.id = e.source_id
			WHERE e.tenant_id = $1 AND e.organization_id = $2 AND e.id = ANY($3::uuid[])`,
			scope.TenantID(), scope.OrganizationID(), entryIDs)
		if err != nil {
			return err
		}
		if results, err = pgx.CollectRows(rows, scanResult); err != nil {
			return err
		}
		return labelResults(ctx, tx, scope, results, collectionIDs)
	})
	if err != nil {
		return nil, fmt.Errorf("describe entries: %w", err)
	}
	return results, nil
}

func scanResult(row pgx.CollectableRow) (domain.Result, error) {
	var item domain.Result
	err := row.Scan(&item.EntryID, &item.SourceID, &item.SourceName, &item.Name, &item.Path, &item.ContentType, &item.ModifiedAt)
	return item, err
}

// labelResults names, for each result, the readable collections that hold
// it, by name: a collection outside collectionIDs is never named.
func labelResults(ctx context.Context, tx pgx.Tx, scope domain.Scope, results []domain.Result, collectionIDs []string) error {
	if len(results) == 0 || len(collectionIDs) == 0 {
		return nil
	}
	ids := make([]string, len(results))
	index := make(map[string]int, len(results))
	for i, item := range results {
		ids[i], index[item.EntryID] = item.EntryID, i
	}
	rows, err := tx.Query(ctx, `SELECT d.entry_id, c.id, c.name FROM collection_documents d
		JOIN collections c ON c.tenant_id = d.tenant_id AND c.organization_id = d.organization_id AND c.id = d.collection_id
		WHERE d.tenant_id = $1 AND d.organization_id = $2 AND d.entry_id = ANY($3::uuid[]) AND d.collection_id = ANY($4::uuid[])
		ORDER BY lower(c.name), c.id`, scope.TenantID(), scope.OrganizationID(), ids, collectionIDs)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var entryID string
		var label domain.Collection
		if err := rows.Scan(&entryID, &label.ID, &label.Name); err != nil {
			return err
		}
		results[index[entryID]].Collections = append(results[index[entryID]].Collections, label)
	}
	return rows.Err()
}

func (s *SearchStore) SearchChoices(ctx context.Context, scope domain.Scope, collectionIDs []string) (domain.Choices, error) {
	var choices domain.Choices
	if len(collectionIDs) == 0 {
		return choices, nil
	}
	err := withTenantReadOnly(ctx, s.pool, scope.TenantID(), func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT s.id, s.name FROM sources s
			WHERE s.tenant_id = $1 AND s.organization_id = $2
			  AND EXISTS (SELECT 1 FROM collection_documents d
				JOIN catalog_entries e ON e.tenant_id = d.tenant_id AND e.organization_id = d.organization_id AND e.id = d.entry_id
				WHERE d.tenant_id = s.tenant_id AND d.organization_id = s.organization_id AND d.collection_id = ANY($3::uuid[]) AND e.source_id = s.id)
			ORDER BY lower(s.name), s.id`, scope.TenantID(), scope.OrganizationID(), collectionIDs)
		if err != nil {
			return err
		}
		if choices.Sources, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (domain.Source, error) {
			var item domain.Source
			err := row.Scan(&item.ID, &item.Name)
			return item, err
		}); err != nil {
			return err
		}
		rows, err = tx.Query(ctx, `SELECT id, name FROM collections WHERE tenant_id = $1 AND organization_id = $2 AND id = ANY($3::uuid[]) ORDER BY lower(name), id`,
			scope.TenantID(), scope.OrganizationID(), collectionIDs)
		if err != nil {
			return err
		}
		choices.Collections, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (domain.Collection, error) {
			var item domain.Collection
			err := row.Scan(&item.ID, &item.Name)
			return item, err
		})
		return err
	})
	if err != nil {
		return domain.Choices{}, fmt.Errorf("list search choices: %w", err)
	}
	return choices, nil
}
