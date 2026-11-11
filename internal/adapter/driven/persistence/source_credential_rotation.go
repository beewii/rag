package persistence

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/beewii/rag/internal/core/sources/credential"
	"github.com/beewii/rag/internal/core/sources/domain"
)

// SourceCredentialRotation moves every source credential under the current
// key. It runs on the migration owner's pool: the owner reads the tenants
// and passes the guard that freezes the credentials of a deleted owner,
// which are still rotated since they are kept until their purge.
type SourceCredentialRotation struct{ pool *pgxpool.Pool }

func NewSourceCredentialRotation(pool *pgxpool.Pool) *SourceCredentialRotation {
	return &SourceCredentialRotation{pool: pool}
}

// RotationSummary counts the credentials a rotation moved and the ones still
// under another key, which a concurrent write held locked.
type RotationSummary struct {
	Rotated   int
	Remaining int
}

// Reseal moves one sealed credential under the current key.
type Reseal func(scope domain.Scope, sourceID string, sealed credential.Sealed) (credential.Sealed, error)

// Rotate re-encrypts, one committed row at a time, every credential not yet
// under currentKeyID. An interrupted rotation resumes where it stopped: each
// record names its key. A rotation changes neither the version of a source
// nor the date of its credential, and records no fact. A record that does not
// open stops the rotation with an error that names its source only.
func (r *SourceCredentialRotation) Rotate(ctx context.Context, currentKeyID string, reseal Reseal) (RotationSummary, error) {
	var summary RotationSummary
	if !credential.ValidKeyID(currentKeyID) {
		return summary, domain.ErrCredentialUnavailable
	}
	tenants, err := r.tenants(ctx)
	if err != nil {
		return summary, err
	}
	for _, tenant := range tenants {
		for {
			moved, err := r.rotateOne(ctx, tenant, currentKeyID, reseal)
			if err != nil {
				return summary, err
			}
			if !moved {
				break
			}
			summary.Rotated++
		}
		remaining, err := r.remaining(ctx, tenant, currentKeyID)
		if err != nil {
			return summary, err
		}
		summary.Remaining += remaining
	}
	return summary, nil
}

func (r *SourceCredentialRotation) tenants(ctx context.Context) ([]string, error) {
	rows, err := r.pool.Query(ctx, `SELECT id::text FROM tenants ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("list tenants: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// rotateOne moves one credential of the tenant and reports whether there was
// one. A row a concurrent write holds is skipped; that write seals under the
// current key anyway.
func (r *SourceCredentialRotation) rotateOne(ctx context.Context, tenant, currentKeyID string, reseal Reseal) (bool, error) {
	moved := false
	err := withTenant(ctx, r.pool, tenant, func(tx pgx.Tx) error {
		var (
			organization, source string
			sealed               credential.Sealed
		)
		err := tx.QueryRow(ctx, `
			SELECT organization_id::text, source_id::text, format_version, key_id, nonce, ciphertext FROM source_credentials
			WHERE tenant_id = $1 AND key_id <> $2
			ORDER BY organization_id, source_id LIMIT 1 FOR UPDATE SKIP LOCKED`, tenant, currentKeyID).
			Scan(&organization, &source, &sealed.Version, &sealed.KeyID, &sealed.Nonce, &sealed.Ciphertext)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		scope, err := domain.NewScope(tenant, organization)
		if err != nil {
			return err
		}
		resealed, err := reseal(scope, source, sealed)
		if err != nil {
			return fmt.Errorf("rotate the credential of source %s: %w", source, err)
		}
		if resealed.KeyID != currentKeyID {
			return fmt.Errorf("rotate the credential of source %s: resealed under another key", source)
		}
		if _, err := tx.Exec(ctx, `
			UPDATE source_credentials SET format_version = $4, key_id = $5, nonce = $6, ciphertext = $7
			WHERE tenant_id = $1 AND organization_id = $2 AND source_id = $3`,
			tenant, organization, source, resealed.Version, resealed.KeyID, resealed.Nonce, resealed.Ciphertext); err != nil {
			return err
		}
		moved = true
		return nil
	})
	if err != nil {
		return false, fmt.Errorf("rotate source credentials: %w", err)
	}
	return moved, nil
}

func (r *SourceCredentialRotation) remaining(ctx context.Context, tenant, currentKeyID string) (int, error) {
	var count int
	err := withTenantReadOnly(ctx, r.pool, tenant, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM source_credentials WHERE tenant_id = $1 AND key_id <> $2`, tenant, currentKeyID).Scan(&count)
	})
	if err != nil {
		return 0, fmt.Errorf("count source credentials: %w", err)
	}
	return count, nil
}
