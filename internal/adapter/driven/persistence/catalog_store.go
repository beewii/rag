package persistence

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/beewii/rag/internal/core/sources/catalog"
	"github.com/beewii/rag/internal/core/sources/domain"
	"github.com/beewii/rag/internal/core/sources/port/driven"
	tenancy "github.com/beewii/rag/internal/core/tenancy/domain"
)

// CatalogStore persists the document catalog of sources. Every statement names
// the tenant, the organization and the source, so forced row-level security
// keeps tenants apart and the predicates keep organizations and sources apart.
type CatalogStore struct{ pool *pgxpool.Pool }

var _ driven.Catalog = (*CatalogStore)(nil)

func NewCatalogStore(pool *pgxpool.Pool) *CatalogStore { return &CatalogStore{pool: pool} }

const entryColumns = `id, source_id, provider_id, name, path, size, content_type, modified_at, version, fingerprint,
	content_state, last_seen_run_id, missed, content_revision, extraction_state, COALESCE(extraction_reason, ''), extraction_ocr,
	created_at, updated_at`

func scanEntry(row pgx.Row) (catalog.Entry, error) {
	var item catalog.Entry
	err := row.Scan(&item.ID, &item.SourceID, &item.ProviderID, &item.Name, &item.Path, &item.Size, &item.ContentType,
		&item.ModifiedAt, &item.Version, &item.Fingerprint, &item.State, &item.LastSeenRunID, &item.Missed,
		&item.Revision, &item.Extraction.State, &item.Extraction.Reason, &item.Extraction.OCR,
		&item.CreatedAt, &item.UpdatedAt)
	return item, err
}

// catalogError translates storage and lifecycle errors into the errors of the
// sources context. Errors carry the operation, never a stored value.
func catalogError(err error, operation string) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, tenancy.ErrDeleted):
		return domain.ErrOwnerDeleted
	case errors.Is(err, domain.ErrNotFound), errors.Is(err, domain.ErrOwnerDeleted), errors.Is(err, catalog.ErrInvalidEntry), errors.Is(err, catalog.ErrStaleCursor),
		errors.Is(err, catalog.ErrStaleRevision):
		return err
	default:
		return fmt.Errorf("%s: %w", operation, err)
	}
}

func validateCatalogScope(scope domain.Scope, sourceID string) error {
	if err := scope.Validate(); err != nil {
		return err
	}
	return domain.ValidateID(sourceID)
}

func validateEntryUUID(id, label string) error {
	if domain.ValidateID(id) != nil {
		return fmt.Errorf("%w: the %s is not a canonical UUID", catalog.ErrInvalidEntry, label)
	}
	return nil
}

// lockCatalogSource takes the lock every catalog write holds on its source
// row, inside a write transaction that already holds the lifecycle barrier,
// and refuses an absent source. FOR KEY SHARE is the weakest lock the DELETE
// of the source waits for, so no catalog write commits after a removal while
// edits of the source and other catalog writes proceed.
func lockCatalogSource(ctx context.Context, tx pgx.Tx, scope domain.Scope, sourceID string) error {
	err := tx.QueryRow(ctx, `SELECT 1 FROM sources WHERE tenant_id=$1 AND organization_id=$2 AND id=$3 FOR KEY SHARE`,
		scope.TenantID(), scope.OrganizationID(), sourceID).Scan(new(int))
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.ErrNotFound
	}
	return err
}

// recordCatalogPage writes a validated page inside the caller's transaction,
// after lockCatalogSource, so that synchronization can commit it with its
// cursor. The known entries whose content changed, by provider identifier,
// get a new revision and a pending extraction first; a rename, or a page
// written again, keeps both. It returns the stored entries in the order
// given.
func recordCatalogPage(ctx context.Context, tx pgx.Tx, scope domain.Scope, sourceID, runID string, entries []catalog.Entry, changed []string) ([]catalog.Entry, error) {
	// The state of the organization is locked before its entries, in the
	// order the switch of an index profile takes.
	storages, err := lockOrganization(ctx, tx, scope)
	if err != nil {
		return nil, err
	}
	if len(changed) > 0 {
		if _, err := tx.Exec(ctx, `
			UPDATE catalog_entries SET content_revision = content_revision + 1, extraction_state = 'pending', extraction_reason = NULL, extraction_ocr = false
			WHERE tenant_id = $1 AND organization_id = $2 AND source_id = $3 AND provider_id = ANY($4::text[])`,
			scope.TenantID(), scope.OrganizationID(), sourceID, changed); err != nil {
			return nil, err
		}
	}
	var (
		providerIDs, names, paths, contentTypes, versions, fingerprints, states []string
		sizes                                                                   []int64
		modified                                                                []time.Time
	)
	for _, entry := range entries {
		providerIDs = append(providerIDs, entry.ProviderID)
		names = append(names, entry.Name)
		paths = append(paths, entry.Path)
		sizes = append(sizes, entry.Size)
		contentTypes = append(contentTypes, entry.ContentType)
		modified = append(modified, entry.ModifiedAt)
		versions = append(versions, entry.Version)
		fingerprints = append(fingerprints, entry.Fingerprint)
		states = append(states, string(entry.State))
	}
	rows, err := tx.Query(ctx, `
		INSERT INTO catalog_entries (tenant_id, organization_id, source_id, last_seen_run_id,
			provider_id, name, path, size, content_type, modified_at, version, fingerprint, content_state)
		SELECT $1, $2, $3, $4, item.*
		FROM unnest($5::text[], $6::text[], $7::text[], $8::bigint[], $9::text[], $10::timestamptz[], $11::text[], $12::text[], $13::text[])
			AS item(provider_id, name, path, size, content_type, modified_at, version, fingerprint, content_state)
		ON CONFLICT (tenant_id, organization_id, source_id, provider_id) DO UPDATE SET
			name = EXCLUDED.name, path = EXCLUDED.path, size = EXCLUDED.size, content_type = EXCLUDED.content_type,
			modified_at = EXCLUDED.modified_at, version = EXCLUDED.version, fingerprint = EXCLUDED.fingerprint,
			-- Indexing records unchanged or failed once it processed a
			-- revision. An identical item carries the state synchronization
			-- read before, so an entry whose content did not change keeps the
			-- state indexing recorded since.
			content_state = CASE
				WHEN catalog_entries.content_state IN ('unchanged', 'failed') AND EXCLUDED.content_state IN ('new', 'changed')
				     AND NOT (EXCLUDED.provider_id = ANY(COALESCE($14::text[], '{}'))) THEN catalog_entries.content_state
				ELSE EXCLUDED.content_state END,
			last_seen_run_id = EXCLUDED.last_seen_run_id, missed = false, updated_at = now()
		RETURNING `+entryColumns,
		scope.TenantID(), scope.OrganizationID(), sourceID, runID,
		providerIDs, names, paths, sizes, contentTypes, modified, versions, fingerprints, states, changed)
	if err != nil {
		return nil, err
	}
	stored, err := collectEntries(rows)
	if err != nil {
		return nil, err
	}
	if err := ensureTasks(ctx, tx, scope, sourceID, providerIDs, storages); err != nil {
		return nil, err
	}
	byProvider := make(map[string]catalog.Entry, len(stored))
	for _, entry := range stored {
		byProvider[entry.ProviderID] = entry
	}
	ordered := make([]catalog.Entry, 0, len(entries))
	for _, entry := range entries {
		ordered = append(ordered, byProvider[entry.ProviderID])
	}
	return ordered, nil
}

func collectEntries(rows pgx.Rows) ([]catalog.Entry, error) {
	defer rows.Close()
	var items []catalog.Entry
	for rows.Next() {
		item, err := scanEntry(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func (s *CatalogStore) RecordPage(ctx context.Context, scope domain.Scope, sourceID, runID string, entries []catalog.Entry) ([]catalog.Entry, error) {
	if err := validateCatalogScope(scope, sourceID); err != nil {
		return nil, err
	}
	if err := validateEntryUUID(runID, "run"); err != nil {
		return nil, err
	}
	if err := catalog.ValidatePage(entries); err != nil {
		return nil, err
	}
	var stored []catalog.Entry
	err := withTenant(ctx, s.pool, scope.TenantID(), func(tx pgx.Tx) error {
		if err := RequireLiveResource(ctx, tx, "organization", scope.TenantID(), scope.OrganizationID()); err != nil {
			return err
		}
		if err := lockCatalogSource(ctx, tx, scope, sourceID); err != nil {
			return err
		}
		var err error
		stored, err = recordCatalogPage(ctx, tx, scope, sourceID, runID, entries, nil)
		return err
	})
	if err := catalogError(err, "record catalog page"); err != nil {
		return nil, err
	}
	return stored, nil
}

// readCatalog runs a catalog read once the source is known to exist: the
// entries of a removed source are left to its cleanup. One repeatable-read
// snapshot keeps the check and the read consistent with a concurrent removal
// or purge.
func (s *CatalogStore) readCatalog(ctx context.Context, scope domain.Scope, sourceID, operation string, read func(pgx.Tx) error) error {
	options := pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}
	err := withTenantTx(ctx, s.pool, options, scope.TenantID(), func(tx pgx.Tx) error {
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM sources WHERE tenant_id=$1 AND organization_id=$2 AND id=$3)`,
			scope.TenantID(), scope.OrganizationID(), sourceID).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return domain.ErrNotFound
		}
		return read(tx)
	})
	return catalogError(err, operation)
}

func (s *CatalogStore) Lookup(ctx context.Context, scope domain.Scope, sourceID string, providerIDs []string) (map[string]catalog.Entry, error) {
	if err := validateCatalogScope(scope, sourceID); err != nil {
		return nil, err
	}
	if err := catalog.ValidateProviderIDs(providerIDs); err != nil {
		return nil, err
	}
	found := make(map[string]catalog.Entry, len(providerIDs))
	err := s.readCatalog(ctx, scope, sourceID, "look up catalog entries", func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+entryColumns+` FROM catalog_entries
			WHERE tenant_id=$1 AND organization_id=$2 AND source_id=$3 AND provider_id = ANY($4::text[])`,
			scope.TenantID(), scope.OrganizationID(), sourceID, providerIDs)
		if err != nil {
			return err
		}
		items, err := collectEntries(rows)
		for _, item := range items {
			found[item.ProviderID] = item
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	return found, nil
}

func (s *CatalogStore) Get(ctx context.Context, scope domain.Scope, sourceID, entryID string) (catalog.Entry, error) {
	if err := validateCatalogScope(scope, sourceID); err != nil {
		return catalog.Entry{}, err
	}
	if err := validateEntryUUID(entryID, "entry"); err != nil {
		return catalog.Entry{}, err
	}
	var item catalog.Entry
	err := s.readCatalog(ctx, scope, sourceID, "read catalog entry", func(tx pgx.Tx) error {
		var err error
		item, err = scanEntry(tx.QueryRow(ctx, `SELECT `+entryColumns+` FROM catalog_entries
			WHERE tenant_id=$1 AND organization_id=$2 AND source_id=$3 AND id=$4`,
			scope.TenantID(), scope.OrganizationID(), sourceID, entryID))
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.ErrNotFound
		}
		return err
	})
	if err != nil {
		return catalog.Entry{}, err
	}
	return item, nil
}

// List reads one more entry than asked to know whether a next page exists. It
// continues after the path and UUID of the cursor entry, which must still be
// in the catalog of the source.
func (s *CatalogStore) List(ctx context.Context, scope domain.Scope, sourceID string, request catalog.ListRequest) (catalog.Page, error) {
	if err := validateCatalogScope(scope, sourceID); err != nil {
		return catalog.Page{}, err
	}
	if err := request.Validate(); err != nil {
		return catalog.Page{}, err
	}
	var page catalog.Page
	err := s.readCatalog(ctx, scope, sourceID, "list catalog entries", func(tx pgx.Tx) error {
		query := `SELECT ` + entryColumns + ` FROM catalog_entries WHERE tenant_id=$1 AND organization_id=$2 AND source_id=$3`
		args := []any{scope.TenantID(), scope.OrganizationID(), sourceID}
		add := func(condition string, value any) {
			args = append(args, value)
			query += fmt.Sprintf(condition, "$"+strconv.Itoa(len(args)))
		}
		if request.After != "" {
			var path string
			err := tx.QueryRow(ctx, `SELECT path FROM catalog_entries WHERE tenant_id=$1 AND organization_id=$2 AND source_id=$3 AND id=$4`,
				scope.TenantID(), scope.OrganizationID(), sourceID, request.After).Scan(&path)
			if errors.Is(err, pgx.ErrNoRows) {
				return catalog.ErrStaleCursor
			}
			if err != nil {
				return err
			}
			add(` AND (path, id) > (%s`, path)
			add(`, %s::uuid)`, request.After)
		}
		if request.Filter.State != nil {
			add(` AND content_state = %s`, string(*request.Filter.State))
		}
		if request.Filter.Missed != nil {
			add(` AND missed = %s`, *request.Filter.Missed)
		}
		add(` ORDER BY path, id LIMIT %s`, request.Limit+1)
		rows, err := tx.Query(ctx, query, args...)
		if err != nil {
			return err
		}
		items, err := collectEntries(rows)
		if err != nil {
			return err
		}
		if len(items) > request.Limit {
			items = items[:request.Limit]
			page.Next = items[len(items)-1].ID
		}
		page.Entries = items
		return nil
	})
	if err != nil {
		return catalog.Page{}, err
	}
	return page, nil
}

// RecordExtraction keeps the outcome of the extraction of one revision of an
// entry, under the write barrier and the source lock of every catalog
// write. A content that changed since is catalog.ErrStaleRevision, and an
// entry that left the catalog domain.ErrNotFound: neither writes anything.
// It stores no text.
func (s *CatalogStore) RecordExtraction(ctx context.Context, scope domain.Scope, sourceID, entryID string, revision int64, outcome catalog.Extraction) error {
	if err := validateCatalogScope(scope, sourceID); err != nil {
		return err
	}
	if err := validateEntryUUID(entryID, "entry"); err != nil {
		return err
	}
	if err := outcome.Validate(); err != nil {
		return err
	}
	err := withTenant(ctx, s.pool, scope.TenantID(), func(tx pgx.Tx) error {
		if err := RequireLiveResource(ctx, tx, "organization", scope.TenantID(), scope.OrganizationID()); err != nil {
			return err
		}
		if err := lockCatalogSource(ctx, tx, scope, sourceID); err != nil {
			return err
		}
		var current int64
		err := tx.QueryRow(ctx, `SELECT content_revision FROM catalog_entries WHERE tenant_id=$1 AND organization_id=$2 AND source_id=$3 AND id=$4 FOR UPDATE`,
			scope.TenantID(), scope.OrganizationID(), sourceID, entryID).Scan(&current)
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.ErrNotFound
		}
		if err != nil {
			return err
		}
		if current != revision {
			return catalog.ErrStaleRevision
		}
		_, err = tx.Exec(ctx, `
			UPDATE catalog_entries SET extraction_state = $5, extraction_reason = NULLIF($6, ''), extraction_ocr = $7
			WHERE tenant_id=$1 AND organization_id=$2 AND source_id=$3 AND id=$4`,
			scope.TenantID(), scope.OrganizationID(), sourceID, entryID, string(outcome.State), string(outcome.Reason), outcome.OCR)
		return err
	})
	return catalogError(err, "record extraction outcome")
}
