package persistence

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/beewii/rag/internal/core/auth/domain"
	"github.com/beewii/rag/internal/core/auth/port/driven"
)

var _ driven.APIMemberStore = (*UserStore)(nil)

// ResolveAPIMember resolves the member a delegated access token stands for,
// in one transaction, with the identity rules of ResolvePrincipal: the
// principal of the issuer and subject, else of a verified email, created with
// its external identity when unknown, its verified email kept current, and
// the matching accounts that declare no other identity attached. It never
// selects or writes the platform role, records no sign-in and creates no
// session. It then requires the active account of the principal in the
// tenant and its active membership of an active organization. A refusal at
// any step rolls everything back.
func (s *UserStore) ResolveAPIMember(ctx context.Context, claims domain.Claims, tenantID, organizationID string, at time.Time) (domain.APIMember, error) {
	email := domain.NormalizeEmail(claims.Email)
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return domain.APIMember{}, fmt.Errorf("begin API member resolution: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var principalID, principalEmail string
	err = tx.QueryRow(ctx, `
		SELECT p.id, COALESCE(p.email, '')
		FROM principals p JOIN external_identities i ON i.principal_id = p.id
		WHERE i.issuer = $1 AND i.subject = $2
		FOR UPDATE OF p`, claims.Issuer, claims.Subject).Scan(&principalID, &principalEmail)
	if errors.Is(err, pgx.ErrNoRows) {
		if !claims.EmailVerified || email == "" {
			return domain.APIMember{}, domain.ErrAPIMemberRefused
		}
		// Concurrent first requests of one member converge: a conflicting
		// insert waits for the other transaction, then yields to its rows.
		if _, err := tx.Exec(ctx, `INSERT INTO principals (email, created_at, updated_at) VALUES ($1, $2, $2) ON CONFLICT (email) DO NOTHING`, email, at); err != nil {
			return domain.APIMember{}, fmt.Errorf("create API principal: %w", err)
		}
		if err := tx.QueryRow(ctx, `SELECT id, email FROM principals WHERE email = $1 FOR UPDATE`, email).Scan(&principalID, &principalEmail); err != nil {
			return domain.APIMember{}, fmt.Errorf("resolve API principal by email: %w", err)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO external_identities (principal_id, issuer, subject, created_at) VALUES ($1, $2, $3, $4) ON CONFLICT (issuer, subject) DO NOTHING`, principalID, claims.Issuer, claims.Subject, at); err != nil {
			return domain.APIMember{}, fmt.Errorf("link API external identity: %w", err)
		}
		var linkedID string
		if err := tx.QueryRow(ctx, `SELECT principal_id FROM external_identities WHERE issuer = $1 AND subject = $2`, claims.Issuer, claims.Subject).Scan(&linkedID); err != nil {
			return domain.APIMember{}, fmt.Errorf("read API external identity: %w", err)
		}
		if linkedID != principalID {
			return domain.APIMember{}, domain.ErrAPIMemberRefused
		}
	} else if err != nil {
		return domain.APIMember{}, fmt.Errorf("query API external identity: %w", err)
	}

	if claims.EmailVerified && email != "" {
		if email != principalEmail {
			if _, err := tx.Exec(ctx, `UPDATE principals SET email = $2, updated_at = $3 WHERE id = $1`, principalID, email, at); err != nil {
				if isUnique(err) {
					return domain.APIMember{}, domain.ErrAPIMemberRefused
				}
				return domain.APIMember{}, fmt.Errorf("update API principal email: %w", err)
			}
		}
		if _, err := tx.Exec(ctx, `SELECT attach_principal_accounts($1, $2)`, principalID, email); err != nil {
			return domain.APIMember{}, fmt.Errorf("attach API principal accounts: %w", err)
		}
	}

	// The account is resolved outside a tenant context, then the
	// membership inside it.
	var accountID string
	err = tx.QueryRow(ctx, `SELECT user_id FROM resolve_active_principal_account($1, $2)`, principalID, tenantID).Scan(&accountID)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.APIMember{}, domain.ErrAPIMemberRefused
	}
	if err != nil {
		return domain.APIMember{}, fmt.Errorf("resolve API account: %w", err)
	}
	if _, err := tx.Exec(ctx, `SELECT set_config('app.tenant_id', $1, true)`, tenantID); err != nil {
		return domain.APIMember{}, fmt.Errorf("set API tenant context: %w", err)
	}
	var member bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM organizations o
		JOIN organization_memberships m ON m.tenant_id = o.tenant_id AND m.organization_id = o.id
		WHERE o.tenant_id = $1 AND o.id = $2 AND o.disabled_at IS NULL AND o.deleted_at IS NULL
		  AND m.user_id = $3 AND m.disabled_at IS NULL)`, tenantID, organizationID, accountID).Scan(&member); err != nil {
		return domain.APIMember{}, fmt.Errorf("check API membership: %w", err)
	}
	if !member {
		return domain.APIMember{}, domain.ErrAPIMemberRefused
	}
	if err := tx.Commit(ctx); err != nil {
		return domain.APIMember{}, fmt.Errorf("commit API member resolution: %w", err)
	}
	return domain.APIMember{PrincipalID: principalID, TenantID: tenantID, AccountID: accountID, OrganizationID: organizationID}, nil
}
