package persistence

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/kvitrvn/go-saas/internal/core/auth/domain"
)

func (s *SessionStore) RevokePrincipalSessions(ctx context.Context, claims domain.LogoutClaims) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin principal logout: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	issuerHash, idHash := sha256.Sum256([]byte(claims.Issuer)), sha256.Sum256([]byte(claims.ID))
	tag, err := tx.Exec(ctx, `INSERT INTO logout_replays(issuer_hash,jti_hash,expires_at)
 SELECT $1,$2,$3 WHERE $3 > clock_timestamp() ON CONFLICT DO NOTHING`, issuerHash[:], idHash[:], claims.ExpiresAt)
	if err != nil {
		return fmt.Errorf("record logout replay guard: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return domain.ErrInvalidLogout
	}
	var principalID string
	// Serialize revocation with handoff creation and completion on the principal.
	err = tx.QueryRow(ctx, `SELECT p.id FROM principals p JOIN external_identities i ON i.principal_id=p.id WHERE i.issuer=$1 AND i.subject=$2 FOR UPDATE OF p`, claims.Issuer, claims.Subject).Scan(&principalID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("resolve logout principal: %w", err)
	}
	if err == nil {
		if _, err = tx.Exec(ctx, `UPDATE principals SET logout_at=clock_timestamp() WHERE id=$1`, principalID); err != nil {
			return fmt.Errorf("fence pending sign-ins: %w", err)
		}
		if _, err = tx.Exec(ctx, `DELETE FROM sessions WHERE principal_id=$1`, principalID); err != nil {
			return fmt.Errorf("delete principal sessions: %w", err)
		}
		if _, err = tx.Exec(ctx, `DELETE FROM session_handoffs WHERE principal_id=$1`, principalID); err != nil {
			return fmt.Errorf("delete principal handoffs: %w", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit principal logout: %w", err)
	}
	return nil
}
