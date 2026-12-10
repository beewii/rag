package persistence

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	collections "github.com/beewii/rag/internal/core/collections/domain"
	"github.com/beewii/rag/internal/core/sources/credential"
	"github.com/beewii/rag/internal/core/sources/domain"
	"github.com/beewii/rag/internal/core/sources/port/driven"
	tenancy "github.com/beewii/rag/internal/core/tenancy/domain"
)

// SourceStore persists the sources of organizations. Every statement names the
// tenant, the organization and the source, so forced row-level security keeps
// tenants apart and the predicates keep organizations apart.
type SourceStore struct{ pool *pgxpool.Pool }

var _ driven.Store = (*SourceStore)(nil)

func NewSourceStore(pool *pgxpool.Pool) *SourceStore { return &SourceStore{pool: pool} }

func isConstraint(err error, name string) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.ConstraintName == name
}

// sourceColumns reads a source and when its credential was saved, never the
// credential. The subquery names the sources row, so it also works in the
// RETURNING clause of a write.
const sourceColumns = `id, provider, name, location, disabled_at IS NULL, last_test_outcome, last_tested_at,
	(SELECT c.updated_at FROM source_credentials c WHERE c.tenant_id = sources.tenant_id AND c.organization_id = sources.organization_id AND c.source_id = sources.id),
	updated_at`

// sourceLocation is the stored form of a provider location. Only the fields
// of the source's provider are set.
type sourceLocation struct {
	Endpoint string `json:"endpoint,omitempty"`
	Region   string `json:"region,omitempty"`
	Bucket   string `json:"bucket,omitempty"`
	Prefix   string `json:"prefix,omitempty"`
	Host     string `json:"host,omitempty"`
	Port     int    `json:"port,omitempty"`
	Share    string `json:"share,omitempty"`
	Path     string `json:"path,omitempty"`
	// A plugin location: the plugin, the reference it issued and its label.
	Plugin    string `json:"plugin,omitempty"`
	Reference string `json:"reference,omitempty"`
	Label     string `json:"label,omitempty"`
}

func encodeLocation(item domain.Source) ([]byte, error) {
	var location sourceLocation
	switch {
	case item.Provider == domain.ProviderS3 && item.S3 != nil:
		location = sourceLocation{Endpoint: item.S3.Endpoint, Region: item.S3.Region, Bucket: item.S3.Bucket, Prefix: item.S3.Prefix}
	case item.Provider == domain.ProviderSMB && item.SMB != nil:
		location = sourceLocation{Host: item.SMB.Host, Port: item.SMB.Port, Share: item.SMB.Share, Path: item.SMB.Path}
	case item.Provider == domain.ProviderPlugin && item.Plugin != nil:
		location = sourceLocation{Plugin: item.Plugin.Plugin, Reference: item.Plugin.Reference, Label: item.Plugin.Label}
	default:
		return nil, fmt.Errorf("%w: the location does not match the provider", domain.ErrInvalidSource)
	}
	return json.Marshal(location)
}

func scanSource(row pgx.Row) (domain.Source, error) {
	var (
		item     domain.Source
		raw      []byte
		active   bool
		outcome  *string
		testedAt *time.Time
	)
	if err := row.Scan(&item.ID, &item.Provider, &item.Name, &raw, &active, &outcome, &testedAt, &item.CredentialSetAt, &item.UpdatedAt); err != nil {
		return domain.Source{}, err
	}
	var location sourceLocation
	if err := json.Unmarshal(raw, &location); err != nil {
		return domain.Source{}, fmt.Errorf("decode source location: %w", err)
	}
	switch item.Provider {
	case domain.ProviderS3:
		item.S3 = &domain.S3Location{Endpoint: location.Endpoint, Region: location.Region, Bucket: location.Bucket, Prefix: location.Prefix}
	case domain.ProviderSMB:
		item.SMB = &domain.SMBLocation{Host: location.Host, Port: location.Port, Share: location.Share, Path: location.Path}
	case domain.ProviderPlugin:
		item.Plugin = &domain.PluginLocation{Plugin: location.Plugin, Reference: location.Reference, Label: location.Label}
	}
	item.State = domain.StateDisabled
	if active {
		item.State = domain.StateActive
	}
	if outcome != nil && testedAt != nil {
		item.LastTest = &domain.TestResult{Outcome: domain.TestOutcome(*outcome), TestedAt: *testedAt}
	}
	return item, nil
}

// recordSource writes the identifier-only audit fact of one source change.
func recordSource(ctx context.Context, tx pgx.Tx, scope domain.Scope, actor domain.Actor, item domain.Source, action string) error {
	return RecordResourceEvent(ctx, tx, ResourceEvent{
		TenantID: scope.TenantID(), ActorUserID: actor.UserID, RequestID: actor.RequestID,
		Action: action, ResourceType: domain.Subject, SubjectID: item.ID,
		Key:       map[string]string{"tenant_id": scope.TenantID(), "organization_id": scope.OrganizationID(), "source_id": item.ID},
		UpdatedAt: item.UpdatedAt,
	})
}

// sourceError translates storage and lifecycle errors into the errors of the
// sources context, which never sees the tenancy ones. Only the foreign key on
// the organization means a missing owner; any other integrity failure, such
// as an unknown audit actor, stays an error.
func sourceError(err error, operation string) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, tenancy.ErrDeleted):
		return domain.ErrOwnerDeleted
	case isUnique(err):
		return domain.ErrConflict
	case isConstraint(err, "sources_organization_fkey"), isConstraint(err, "source_credentials_source_fkey"):
		return domain.ErrNotFound
	case errors.Is(err, domain.ErrNotFound), errors.Is(err, domain.ErrConflict), errors.Is(err, domain.ErrInvalidSource), errors.Is(err, domain.ErrOwnerDeleted), errors.Is(err, domain.ErrCredentialMissing):
		return err
	default:
		return fmt.Errorf("%s: %w", operation, err)
	}
}

// writeSource runs a source write inside the lifecycle write barrier, which
// withTenant takes, and refuses a deleted tenant or organization.
func (s *SourceStore) writeSource(ctx context.Context, scope domain.Scope, operation string, write func(pgx.Tx) error) error {
	err := withTenant(ctx, s.pool, scope.TenantID(), func(tx pgx.Tx) error {
		if err := RequireLiveResource(ctx, tx, "organization", scope.TenantID(), scope.OrganizationID()); err != nil {
			return err
		}
		return write(tx)
	})
	return sourceError(err, operation)
}

func (s *SourceStore) List(ctx context.Context, scope domain.Scope) ([]domain.Source, error) {
	var items []domain.Source
	err := withTenantReadOnly(ctx, s.pool, scope.TenantID(), func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+sourceColumns+` FROM sources WHERE tenant_id=$1 AND organization_id=$2 ORDER BY lower(name), id`,
			scope.TenantID(), scope.OrganizationID())
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			item, err := scanSource(rows)
			if err != nil {
				return err
			}
			items = append(items, item)
		}
		return rows.Err()
	})
	return items, sourceError(err, "list sources")
}

func (s *SourceStore) Get(ctx context.Context, scope domain.Scope, id string) (domain.Source, error) {
	var item domain.Source
	err := withTenantReadOnly(ctx, s.pool, scope.TenantID(), func(tx pgx.Tx) error {
		var err error
		item, err = scanSource(tx.QueryRow(ctx, `SELECT `+sourceColumns+` FROM sources WHERE tenant_id=$1 AND organization_id=$2 AND id=$3`,
			scope.TenantID(), scope.OrganizationID(), id))
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.ErrNotFound
		}
		return err
	})
	if err := sourceError(err, "read source"); err != nil {
		return domain.Source{}, err
	}
	return item, nil
}

func (s *SourceStore) Create(ctx context.Context, scope domain.Scope, actor domain.Actor, item domain.Source) (domain.Source, error) {
	location, err := encodeLocation(item)
	if err != nil {
		return domain.Source{}, err
	}
	err = s.writeSource(ctx, scope, "create source", func(tx pgx.Tx) error {
		created, err := scanSource(tx.QueryRow(ctx, `
			INSERT INTO sources (tenant_id, organization_id, provider, name, location, disabled_at)
			VALUES ($1, $2, $3, $4, $5, CASE WHEN $6 THEN now() END)
			RETURNING `+sourceColumns,
			scope.TenantID(), scope.OrganizationID(), item.Provider, item.Name, location, item.State == domain.StateDisabled))
		if err != nil {
			return err
		}
		item = created
		// A new source is due at once.
		if _, err := tx.Exec(ctx, `INSERT INTO source_schedules (source_id, tenant_id, organization_id) VALUES ($1, $2, $3)`,
			item.ID, scope.TenantID(), scope.OrganizationID()); err != nil {
			return err
		}
		return recordSource(ctx, tx, scope, actor, item, domain.EventCreated)
	})
	if err != nil {
		return domain.Source{}, err
	}
	return item, nil
}

// Update records a configuration change and a state change as distinct facts,
// both referring to the resulting version. A new location clears the last
// test result, which described the previous one.
func (s *SourceStore) Update(ctx context.Context, scope domain.Scope, actor domain.Actor, item domain.Source, version time.Time) (domain.Source, error) {
	location, err := encodeLocation(item)
	if err != nil {
		return domain.Source{}, err
	}
	err = s.writeSource(ctx, scope, "update source", func(tx pgx.Tx) error {
		var previousLocation []byte
		previous, err := scanSource(tx.QueryRow(ctx, `SELECT `+sourceColumns+` FROM sources WHERE tenant_id=$1 AND organization_id=$2 AND id=$3 FOR NO KEY UPDATE`,
			scope.TenantID(), scope.OrganizationID(), item.ID))
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.ErrNotFound
		}
		if err != nil {
			return err
		}
		if previous.Provider != item.Provider {
			return fmt.Errorf("%w: the provider of a source never changes", domain.ErrInvalidSource)
		}
		if !previous.UpdatedAt.Equal(version) {
			return domain.ErrConflict
		}
		if previousLocation, err = encodeLocation(previous); err != nil {
			return err
		}
		relocated := string(previousLocation) != string(location)
		configured := relocated || previous.Name != item.Name
		if !configured && previous.State == item.State {
			item = previous
			return nil
		}
		updated, err := scanSource(tx.QueryRow(ctx, `
			UPDATE sources SET
				name = $4,
				location = $5,
				disabled_at = CASE WHEN $6 THEN COALESCE(disabled_at, now()) END,
				last_test_outcome = CASE WHEN $7 THEN NULL ELSE last_test_outcome END,
				last_tested_at = CASE WHEN $7 THEN NULL ELSE last_tested_at END,
				updated_at = now()
			WHERE tenant_id=$1 AND organization_id=$2 AND id=$3
			RETURNING `+sourceColumns,
			scope.TenantID(), scope.OrganizationID(), item.ID, item.Name, location, item.State == domain.StateDisabled, relocated))
		if err != nil {
			return err
		}
		item = updated
		if configured {
			if err := recordSource(ctx, tx, scope, actor, item, domain.EventUpdated); err != nil {
				return err
			}
		}
		if previous.State != item.State {
			return recordSource(ctx, tx, scope, actor, item, domain.EventStatusChanged)
		}
		return nil
	})
	if err != nil {
		return domain.Source{}, err
	}
	return item, nil
}

// Delete removes a source, its credential, its runs and the collection links
// of its entries, and turns its schedule into the cleanup of the catalog
// entries it leaves, in one transaction. Taking the lease back fences a
// worker still synchronizing it.
func (s *SourceStore) Delete(ctx context.Context, scope domain.Scope, actor domain.Actor, id string) error {
	return s.writeSource(ctx, scope, "delete source", func(tx pgx.Tx) error {
		deleted, err := scanSource(tx.QueryRow(ctx, `DELETE FROM sources WHERE tenant_id=$1 AND organization_id=$2 AND id=$3 RETURNING `+sourceColumns,
			scope.TenantID(), scope.OrganizationID(), id))
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO source_schedules (source_id, tenant_id, organization_id, removed_at) VALUES ($1, $2, $3, now())
			ON CONFLICT (source_id) DO UPDATE SET next_due_at = now(), manual = false, failures = 0,
				lease_token = NULL, lease_expires_at = NULL, removed_at = now()`,
			id, scope.TenantID(), scope.OrganizationID()); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM source_runs WHERE tenant_id=$1 AND organization_id=$2 AND source_id=$3`,
			scope.TenantID(), scope.OrganizationID(), id); err != nil {
			return err
		}
		// The tasks of its entries go before the cleanup deletes their index
		// content, waiting for a fenced write in flight.
		if _, err := tx.Exec(ctx, `DELETE FROM indexing_tasks WHERE tenant_id=$1 AND organization_id=$2 AND source_id=$3`,
			scope.TenantID(), scope.OrganizationID(), id); err != nil {
			return err
		}
		// Its entries leave their collections now, though they wait for the
		// cleanup: the source row is gone, so no link to them can be added.
		if _, err := removeCollectionLinks(ctx, tx, scope.TenantID(), scope.OrganizationID(), &collections.Actor{UserID: actor.UserID, RequestID: actor.RequestID},
			`entry_id IN (SELECT id FROM catalog_entries WHERE tenant_id = $1 AND organization_id = $2 AND source_id = $3)`, id); err != nil {
			return err
		}
		return recordSource(ctx, tx, scope, actor, deleted, domain.EventDeleted)
	})
}

// RecordTest keeps a test result without changing the version of the source:
// a test is an observation, not a configuration change, and records no fact.
func (s *SourceStore) RecordTest(ctx context.Context, scope domain.Scope, id string, version time.Time, result domain.TestResult) error {
	return s.writeSource(ctx, scope, "record source test", func(tx pgx.Tx) error {
		var current time.Time
		err := tx.QueryRow(ctx, `SELECT updated_at FROM sources WHERE tenant_id=$1 AND organization_id=$2 AND id=$3 FOR NO KEY UPDATE`,
			scope.TenantID(), scope.OrganizationID(), id).Scan(&current)
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.ErrNotFound
		}
		if err != nil {
			return err
		}
		if !current.Equal(version) {
			return domain.ErrConflict
		}
		_, err = tx.Exec(ctx, `UPDATE sources SET last_test_outcome=$4, last_tested_at=$5 WHERE tenant_id=$1 AND organization_id=$2 AND id=$3`,
			scope.TenantID(), scope.OrganizationID(), id, string(result.Outcome), result.TestedAt)
		return err
	})
}

// ReplaceCredential stores a sealed credential and advances the version of
// its source in one transaction, so a connection test that started with the
// previous credential cannot record its result.
func (s *SourceStore) ReplaceCredential(ctx context.Context, scope domain.Scope, actor domain.Actor, id string, version time.Time, sealed credential.Sealed) (domain.Source, error) {
	var item domain.Source
	err := s.writeSource(ctx, scope, "replace source credential", func(tx pgx.Tx) error {
		var current time.Time
		err := tx.QueryRow(ctx, `SELECT updated_at FROM sources WHERE tenant_id=$1 AND organization_id=$2 AND id=$3 FOR NO KEY UPDATE`,
			scope.TenantID(), scope.OrganizationID(), id).Scan(&current)
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.ErrNotFound
		}
		if err != nil {
			return err
		}
		if !current.Equal(version) {
			return domain.ErrConflict
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO source_credentials (tenant_id, organization_id, source_id, format_version, key_id, nonce, ciphertext)
			VALUES ($1, $2, $3, $4, $5, $6, $7)
			ON CONFLICT (tenant_id, organization_id, source_id) DO UPDATE SET
				format_version = EXCLUDED.format_version, key_id = EXCLUDED.key_id,
				nonce = EXCLUDED.nonce, ciphertext = EXCLUDED.ciphertext, updated_at = now()`,
			scope.TenantID(), scope.OrganizationID(), id, sealed.Version, sealed.KeyID, sealed.Nonce, sealed.Ciphertext); err != nil {
			return err
		}
		item, err = scanSource(tx.QueryRow(ctx, `
			UPDATE sources SET last_test_outcome = NULL, last_tested_at = NULL, updated_at = now()
			WHERE tenant_id=$1 AND organization_id=$2 AND id=$3
			RETURNING `+sourceColumns, scope.TenantID(), scope.OrganizationID(), id))
		if err != nil {
			return err
		}
		return recordSource(ctx, tx, scope, actor, item, domain.EventCredentialReplaced)
	})
	if err != nil {
		return domain.Source{}, err
	}
	return item, nil
}

// LoadCredential reads the sealed credential of a source of a live owner. It
// runs under the shared lifecycle lock, so the owner cannot be deleted
// between the check and the read.
func (s *SourceStore) LoadCredential(ctx context.Context, scope domain.Scope, id string) (credential.Sealed, error) {
	var sealed credential.Sealed
	err := withTenantReadOnly(ctx, s.pool, scope.TenantID(), func(tx pgx.Tx) error {
		if err := LockLifecycleWrites(ctx, tx); err != nil {
			return err
		}
		if err := RequireLiveResource(ctx, tx, "organization", scope.TenantID(), scope.OrganizationID()); err != nil {
			return err
		}
		err := tx.QueryRow(ctx, `SELECT format_version, key_id, nonce, ciphertext FROM source_credentials WHERE tenant_id=$1 AND organization_id=$2 AND source_id=$3`,
			scope.TenantID(), scope.OrganizationID(), id).Scan(&sealed.Version, &sealed.KeyID, &sealed.Nonce, &sealed.Ciphertext)
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.ErrCredentialMissing
		}
		return err
	})
	if err := sourceError(err, "load source credential"); err != nil {
		return credential.Sealed{}, err
	}
	return sealed, nil
}
