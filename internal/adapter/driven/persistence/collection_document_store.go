package persistence

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/beewii/rag/internal/core/collections/domain"
)

type collectionLink struct {
	collectionID, entryID string
	createdAt             time.Time
}

func recordCollectionLink(ctx context.Context, tx pgx.Tx, tenantID, organizationID string, actor domain.Actor, link collectionLink, action string) error {
	return RecordResourceEvent(ctx, tx, ResourceEvent{
		TenantID: tenantID, ActorUserID: actor.UserID, RequestID: actor.RequestID,
		Action: action, ResourceType: domain.DocumentSubject, SubjectID: link.collectionID + ":" + link.entryID,
		Key:       map[string]string{"tenant_id": tenantID, "organization_id": organizationID, "collection_id": link.collectionID, "entry_id": link.entryID},
		UpdatedAt: link.createdAt,
	})
}

// removeCollectionLinks deletes the links of an organization that condition
// selects in the caller's transaction, with one fact each for the member who
// asked for the removal. A nil actor records none: links that leave with the
// catalog entries synchronization removes have no member, catalog
// synchronization records no fact, and the data plane role may only name a
// member as the actor of a fact. condition starts its own parameters at $3:
// $1 and $2 are the tenant and the organization. Every removal of a
// collection or a catalog entry calls it first, after it has locked the rows
// it removes, so a link added meanwhile is either seen here or refused by its
// foreign key.
func removeCollectionLinks(ctx context.Context, tx pgx.Tx, tenantID, organizationID string, actor *domain.Actor, condition string, args ...any) (int, error) {
	rows, err := tx.Query(ctx, `DELETE FROM collection_documents WHERE tenant_id = $1 AND organization_id = $2 AND `+condition+`
		RETURNING collection_id, entry_id, created_at`, append([]any{tenantID, organizationID}, args...)...)
	if err != nil {
		return 0, err
	}
	links, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (collectionLink, error) {
		var link collectionLink
		err := row.Scan(&link.collectionID, &link.entryID, &link.createdAt)
		return link, err
	})
	if err != nil {
		return 0, err
	}
	if actor != nil {
		for _, link := range links {
			if err := recordCollectionLink(ctx, tx, tenantID, organizationID, *actor, link, domain.EventDocumentRemoved); err != nil {
				return 0, err
			}
		}
	}
	return len(links), nil
}

// lockCollection holds the collection row for a link change: FOR KEY SHARE is
// the weakest lock its removal waits for, which takes FOR UPDATE first.
func lockCollection(ctx context.Context, tx pgx.Tx, scope domain.Scope, id string) error {
	err := tx.QueryRow(ctx, `SELECT 1 FROM collections WHERE tenant_id=$1 AND organization_id=$2 AND id=$3 FOR KEY SHARE`,
		scope.TenantID(), scope.OrganizationID(), id).Scan(new(int))
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.ErrNotFound
	}
	return err
}

func requireCollection(ctx context.Context, tx pgx.Tx, scope domain.Scope, id string) error {
	err := tx.QueryRow(ctx, `SELECT 1 FROM collections WHERE tenant_id=$1 AND organization_id=$2 AND id=$3`,
		scope.TenantID(), scope.OrganizationID(), id).Scan(new(int))
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.ErrNotFound
	}
	return err
}

const documentColumns = `e.id, e.source_id, s.name, e.name, e.path, e.missed`

// documentSources joins the source of each entry: an entry whose source was
// removed waits for its cleanup and is never listed.
const documentSources = ` JOIN sources s ON s.tenant_id = e.tenant_id AND s.organization_id = e.organization_id AND s.id = e.source_id`

// listDocuments runs a listing of entries ordered by path and identifier,
// reading one more than asked to know whether a next page exists. from holds
// the FROM and WHERE clauses over e and s, whose parameters args holds;
// cursor reads the path of the cursor entry, or no row when it is no longer
// listed.
func listDocuments(ctx context.Context, tx pgx.Tx, query domain.DocumentQuery, from string, args []any, cursor func(after string) pgx.Row) (domain.DocumentPage, error) {
	statement := `SELECT ` + documentColumns + ` ` + from
	add := func(condition string, value any) {
		args = append(args, value)
		statement += fmt.Sprintf(condition, "$"+strconv.Itoa(len(args)))
	}
	if query.After != "" {
		var path string
		err := cursor(query.After).Scan(&path)
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.DocumentPage{}, domain.ErrStaleCursor
		}
		if err != nil {
			return domain.DocumentPage{}, err
		}
		add(` AND (e.path, e.id) > (%s`, path)
		add(`, %s::uuid)`, query.After)
	}
	if query.SourceID != "" {
		add(` AND e.source_id = %s`, query.SourceID)
	}
	if query.Contains != "" {
		// strpos matches the text literally: no pattern character to escape.
		// The path is stored COLLATE "C", under which lower folds ASCII only.
		add(` AND (strpos(lower(e.name), lower(%[1]s)) > 0 OR strpos(lower(e.path COLLATE "default"), lower(%[1]s)) > 0)`, query.Contains)
	}
	add(` ORDER BY e.path, e.id LIMIT %s`, query.Limit+1)
	rows, err := tx.Query(ctx, statement, args...)
	if err != nil {
		return domain.DocumentPage{}, err
	}
	documents, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (domain.Document, error) {
		var item domain.Document
		err := row.Scan(&item.EntryID, &item.SourceID, &item.SourceName, &item.Name, &item.Path, &item.Missed)
		return item, err
	})
	if err != nil {
		return domain.DocumentPage{}, err
	}
	var page domain.DocumentPage
	if len(documents) > query.Limit {
		documents = documents[:query.Limit]
		page.Next = documents[len(documents)-1].EntryID
	}
	page.Documents = documents
	return page, nil
}

func (s *CollectionStore) Documents(ctx context.Context, scope domain.Scope, collectionID string, query domain.DocumentQuery) (domain.DocumentPage, error) {
	var page domain.DocumentPage
	err := withTenantReadOnly(ctx, s.pool, scope.TenantID(), func(tx pgx.Tx) error {
		if err := requireCollection(ctx, tx, scope, collectionID); err != nil {
			return err
		}
		const linked = `FROM collection_documents d
			JOIN catalog_entries e ON e.tenant_id = d.tenant_id AND e.organization_id = d.organization_id AND e.id = d.entry_id`
		var err error
		page, err = listDocuments(ctx, tx, domain.DocumentQuery{After: query.After, Limit: query.Limit},
			linked+documentSources+` WHERE d.tenant_id = $1 AND d.organization_id = $2 AND d.collection_id = $3`,
			[]any{scope.TenantID(), scope.OrganizationID(), collectionID},
			func(after string) pgx.Row {
				return tx.QueryRow(ctx, `SELECT e.path `+linked+` WHERE d.tenant_id = $1 AND d.organization_id = $2 AND d.collection_id = $3 AND d.entry_id = $4`,
					scope.TenantID(), scope.OrganizationID(), collectionID, after)
			})
		return err
	})
	if err := collectionError(err, "list collection documents"); err != nil {
		return domain.DocumentPage{}, err
	}
	return page, nil
}

func (s *CollectionStore) Candidates(ctx context.Context, scope domain.Scope, collectionID string, query domain.DocumentQuery) (domain.DocumentPage, error) {
	var page domain.DocumentPage
	err := withTenantReadOnly(ctx, s.pool, scope.TenantID(), func(tx pgx.Tx) error {
		if err := requireCollection(ctx, tx, scope, collectionID); err != nil {
			return err
		}
		var err error
		page, err = listDocuments(ctx, tx, query,
			`FROM catalog_entries e`+documentSources+` WHERE e.tenant_id = $1 AND e.organization_id = $2
				AND NOT EXISTS (SELECT 1 FROM collection_documents d WHERE d.tenant_id = e.tenant_id AND d.organization_id = e.organization_id AND d.collection_id = $3 AND d.entry_id = e.id)`,
			[]any{scope.TenantID(), scope.OrganizationID(), collectionID},
			func(after string) pgx.Row {
				return tx.QueryRow(ctx, `SELECT path FROM catalog_entries WHERE tenant_id = $1 AND organization_id = $2 AND id = $3`,
					scope.TenantID(), scope.OrganizationID(), after)
			})
		return err
	})
	if err := collectionError(err, "list collection candidates"); err != nil {
		return domain.DocumentPage{}, err
	}
	return page, nil
}

func (s *CollectionStore) Sources(ctx context.Context, scope domain.Scope) ([]domain.Source, error) {
	var items []domain.Source
	err := withTenantReadOnly(ctx, s.pool, scope.TenantID(), func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT id, name FROM sources WHERE tenant_id=$1 AND organization_id=$2 ORDER BY lower(name), id`,
			scope.TenantID(), scope.OrganizationID())
		if err != nil {
			return err
		}
		items, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (domain.Source, error) {
			var item domain.Source
			err := row.Scan(&item.ID, &item.Name)
			return item, err
		})
		return err
	})
	return items, collectionError(err, "list collection sources")
}

// AddDocuments locks the collection, then the sources and the entries of the
// selection in identifier order, as the catalog writes and synchronization
// lock them, so a removal of any of them waits for the links or refuses them.
func (s *CollectionStore) AddDocuments(ctx context.Context, scope domain.Scope, actor domain.Actor, collectionID string, entryIDs []string) (int, error) {
	var added int
	err := s.writeCollection(ctx, scope, "add collection documents", func(tx pgx.Tx) error {
		if err := lockCollection(ctx, tx, scope, collectionID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `SELECT 1 FROM sources WHERE tenant_id = $1 AND organization_id = $2
			AND id IN (SELECT source_id FROM catalog_entries WHERE tenant_id = $1 AND organization_id = $2 AND id = ANY($3::uuid[]))
			ORDER BY id FOR KEY SHARE`, scope.TenantID(), scope.OrganizationID(), entryIDs); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT e.id FROM catalog_entries e WHERE e.tenant_id = $1 AND e.organization_id = $2 AND e.id = ANY($3::uuid[])
			AND EXISTS (SELECT 1 FROM sources s WHERE s.tenant_id = e.tenant_id AND s.organization_id = e.organization_id AND s.id = e.source_id)
			ORDER BY e.id FOR KEY SHARE`, scope.TenantID(), scope.OrganizationID(), entryIDs)
		if err != nil {
			return err
		}
		present, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		if len(present) != len(entryIDs) {
			return domain.ErrDocumentGone
		}
		rows, err = tx.Query(ctx, `INSERT INTO collection_documents (tenant_id, organization_id, collection_id, entry_id)
			SELECT $1, $2, $3, unnest($4::uuid[])
			ON CONFLICT DO NOTHING
			RETURNING collection_id, entry_id, created_at`, scope.TenantID(), scope.OrganizationID(), collectionID, entryIDs)
		if err != nil {
			return err
		}
		links, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (collectionLink, error) {
			var link collectionLink
			err := row.Scan(&link.collectionID, &link.entryID, &link.createdAt)
			return link, err
		})
		if err != nil {
			return err
		}
		for _, link := range links {
			if err := recordCollectionLink(ctx, tx, scope.TenantID(), scope.OrganizationID(), actor, link, domain.EventDocumentAdded); err != nil {
				return err
			}
		}
		added = len(links)
		return nil
	})
	return added, err
}

func (s *CollectionStore) RemoveDocuments(ctx context.Context, scope domain.Scope, actor domain.Actor, collectionID string, entryIDs []string) (int, error) {
	var removed int
	err := s.writeCollection(ctx, scope, "remove collection documents", func(tx pgx.Tx) error {
		if err := lockCollection(ctx, tx, scope, collectionID); err != nil {
			return err
		}
		var err error
		removed, err = removeCollectionLinks(ctx, tx, scope.TenantID(), scope.OrganizationID(), &actor,
			`collection_id = $3 AND entry_id = ANY($4::uuid[])`, collectionID, entryIDs)
		return err
	})
	return removed, err
}
