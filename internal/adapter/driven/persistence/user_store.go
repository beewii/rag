package persistence

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/beewii/rag/internal/core/auth/domain"
	"github.com/beewii/rag/internal/core/auth/port/driven"
	tenantdomain "github.com/beewii/rag/internal/core/tenancy/domain"
)

type UserStore struct{ pool *pgxpool.Pool }

var _ driven.UserStore = (*UserStore)(nil)

func NewUserStore(pool *pgxpool.Pool) *UserStore { return &UserStore{pool: pool} }

var _ driven.PrincipalStore = (*UserStore)(nil)

func (s *UserStore) ResolvePrincipal(ctx context.Context, claims domain.Claims, platformRole string, allowPlatformOnly bool, at time.Time) (domain.Principal, []domain.TenantAccess, error) {
	email := domain.NormalizeEmail(claims.Email)
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return domain.Principal{}, nil, fmt.Errorf("begin principal resolution: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var principal domain.Principal
	var storedRole *string
	createdPrincipal := false
	err = tx.QueryRow(ctx, `
		SELECT p.id, COALESCE(p.email, ''), p.platform_role
		FROM principals p JOIN external_identities i ON i.principal_id = p.id
		WHERE i.issuer = $1 AND i.subject = $2
		FOR UPDATE OF p`, claims.Issuer, claims.Subject).
		Scan(&principal.ID, &principal.Email, &storedRole)
	if errors.Is(err, pgx.ErrNoRows) {
		if !claims.EmailVerified || email == "" {
			return domain.Principal{}, nil, domain.ErrNotFound
		}
		err = tx.QueryRow(ctx, `SELECT id, email, platform_role FROM principals WHERE email = $1 FOR UPDATE`, email).
			Scan(&principal.ID, &principal.Email, &storedRole)
		if errors.Is(err, pgx.ErrNoRows) {
			err = tx.QueryRow(ctx, `INSERT INTO principals (email, platform_role, created_at, updated_at) VALUES ($1, NULLIF($2, ''), $3, $3) RETURNING id, email, platform_role`, email, platformRole, at).
				Scan(&principal.ID, &principal.Email, &storedRole)
			createdPrincipal = err == nil
		}
		if err != nil {
			return domain.Principal{}, nil, fmt.Errorf("resolve principal by email: %w", err)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO external_identities (principal_id, issuer, subject, created_at) VALUES ($1, $2, $3, $4)`, principal.ID, claims.Issuer, claims.Subject, at); err != nil {
			if isUnique(err) {
				return domain.Principal{}, nil, domain.ErrAlreadyExists
			}
			return domain.Principal{}, nil, fmt.Errorf("link global external identity: %w", err)
		}
	} else if err != nil {
		return domain.Principal{}, nil, fmt.Errorf("query global external identity: %w", err)
	}

	if claims.EmailVerified && email != "" && email != principal.Email {
		if _, err := tx.Exec(ctx, `UPDATE principals SET email = $2, updated_at = $3 WHERE id = $1`, principal.ID, email, at); err != nil {
			if isUnique(err) {
				return domain.Principal{}, nil, domain.ErrAlreadyExists
			}
			return domain.Principal{}, nil, fmt.Errorf("update principal email: %w", err)
		}
		principal.Email = email
	}
	if _, err := tx.Exec(ctx, `UPDATE principals SET platform_role = NULLIF($2, ''), updated_at = CASE WHEN platform_role IS DISTINCT FROM NULLIF($2, '') THEN $3 ELSE updated_at END WHERE id = $1`, principal.ID, platformRole, at); err != nil {
		return domain.Principal{}, nil, fmt.Errorf("synchronize platform role: %w", err)
	}
	principal.PlatformRole = platformRole
	if claims.EmailVerified && email != "" {
		if _, err := tx.Exec(ctx, `SELECT attach_principal_accounts($1, $2)`, principal.ID, email); err != nil {
			return domain.Principal{}, nil, fmt.Errorf("attach principal accounts: %w", err)
		}
	}

	accesses, err := queryPrincipalTenants(ctx, tx, principal.ID)
	if err != nil {
		return domain.Principal{}, nil, err
	}
	if len(accesses) == 0 && !allowPlatformOnly {
		// Revocation must survive a refused sign-in. An existing principal may
		// have lost its last tenant account and its platform claim at the same
		// time; rolling this transaction back would leave old sessions with the
		// stale platform role. A brand-new, unprovisioned identity is still
		// discarded for data minimization.
		if !createdPrincipal {
			if err := tx.Commit(ctx); err != nil {
				return domain.Principal{}, nil, fmt.Errorf("commit principal role synchronization: %w", err)
			}
		}
		return domain.Principal{}, nil, domain.ErrNotFound
	}
	if err := tx.Commit(ctx); err != nil {
		return domain.Principal{}, nil, fmt.Errorf("commit principal resolution: %w", err)
	}
	return principal, accesses, nil
}

func (s *UserStore) RecordPrincipalSignIn(ctx context.Context, principalID, issuer, subject string, at time.Time) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin principal sign-in stamp: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	tag, err := tx.Exec(ctx, `UPDATE external_identities SET last_login_at = $4 WHERE principal_id = $1 AND issuer = $2 AND subject = $3`, principalID, issuer, subject, at)
	if err != nil {
		return fmt.Errorf("stamp global external identity: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return domain.ErrNotFound
	}
	if _, err := tx.Exec(ctx, `UPDATE principals SET updated_at = $2 WHERE id = $1`, principalID, at); err != nil {
		return fmt.Errorf("stamp principal sign-in: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit principal sign-in stamp: %w", err)
	}
	accesses, err := s.ListPrincipalTenants(ctx, principalID)
	if err != nil {
		return err
	}
	for _, access := range accesses {
		if err := withTenant(ctx, s.pool, access.TenantID, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE users SET first_login_at = COALESCE(first_login_at, $3), last_login_at = $3 WHERE tenant_id = $1 AND id = $2`, access.TenantID, access.UserID, at)
			return err
		}); err != nil {
			return fmt.Errorf("stamp tenant account sign-in: %w", err)
		}
	}
	return nil
}

func (s *UserStore) ListPrincipalTenants(ctx context.Context, principalID string) ([]domain.TenantAccess, error) {
	return queryPrincipalTenants(ctx, s.pool, principalID)
}

type principalTenantQuerier interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}

func queryPrincipalTenants(ctx context.Context, q principalTenantQuerier, principalID string) ([]domain.TenantAccess, error) {
	rows, err := q.Query(ctx, `SELECT tenant_id, tenant_slug, tenant_name, user_id, tenant_role FROM list_active_principal_tenants($1)`, principalID)
	if err != nil {
		return nil, fmt.Errorf("query principal tenants: %w", err)
	}
	defer rows.Close()
	var result []domain.TenantAccess
	for rows.Next() {
		var item domain.TenantAccess
		if err := rows.Scan(&item.TenantID, &item.TenantSlug, &item.TenantName, &item.UserID, &item.TenantRole); err != nil {
			return nil, fmt.Errorf("scan principal tenant: %w", err)
		}
		result = append(result, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate principal tenants: %w", err)
	}
	return result, nil
}

func (s *UserStore) EnsureUser(ctx context.Context, actor domain.ProvisioningActor, account domain.AccountProvisioning, condition *domain.WriteCondition) (domain.User, error) {
	var user domain.User
	disabled := account.Status == domain.AccountSuspended
	err := withTenant(ctx, s.pool, account.TenantID, func(tx pgx.Tx) error {
		if err := RequireLiveResource(ctx, tx, "member", account.TenantID, account.UserID); err != nil {
			return err
		}
		if err := lockTenantOwners(ctx, tx, account.TenantID); err != nil {
			return err
		}
		var principalID, issuer, subject string
		if account.Identity != nil {
			issuer, subject = account.Identity.Issuer, account.Identity.Subject
			if err := tx.QueryRow(ctx, `SELECT provision_identity($1, $2)`, issuer, subject).Scan(&principalID); err != nil {
				return fmt.Errorf("resolve provisioned identity: %w", err)
			}
		}
		if err := checkWriteCondition(ctx, tx, (*tenantdomain.WriteCondition)(condition), `SELECT updated_at FROM users WHERE tenant_id=$1 AND id=$2 FOR UPDATE`, account.TenantID, account.UserID); err != nil {
			return err
		}
		if principalID != "" {
			var existingPrincipal string
			err := tx.QueryRow(ctx, `SELECT COALESCE(principal_id::text, '') FROM users WHERE tenant_id=$1 AND id=$2 FOR UPDATE`, account.TenantID, account.UserID).Scan(&existingPrincipal)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			if existingPrincipal != "" && existingPrincipal != principalID {
				return domain.ErrIdentityConflict
			}
		}
		if disabled || account.TenantRole != string(tenantdomain.TenantRoleOwner) {
			var losingOwner bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM users
				WHERE tenant_id = $1 AND id = $2 AND tenant_role = 'owner' AND disabled_at IS NULL)`,
				account.TenantID, account.UserID).Scan(&losingOwner); err != nil {
				return err
			}
			if losingOwner {
				if err := requireAnotherTenantOwner(ctx, tx, account.TenantID, account.UserID); err != nil {
					return err
				}
			}
		}
		found, err := lockUpsertRow(ctx, tx, `SELECT true FROM users WHERE id=$1 FOR UPDATE`, account.UserID)
		if err != nil {
			return err
		}
		if !disabled {
			var active bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM users WHERE tenant_id = $1 AND id = $2 AND disabled_at IS NULL)`,
				account.TenantID, account.UserID).Scan(&active); err != nil {
				return err
			}
			if !active {
				if err := requireMemberCapacity(ctx, tx, account.TenantID, account.UserID); err != nil {
					return err
				}
			}
		}
		var created, changed bool
		err = tx.QueryRow(ctx, `
			WITH previous AS (
				SELECT id AS old_id, email AS old_email, display_name AS old_display_name, locale AS old_locale, tenant_role AS old_tenant_role,
					disabled_at AS old_disabled_at, identity_issuer AS old_identity_issuer, identity_subject AS old_identity_subject
				FROM users WHERE id = $1
			), upserted AS (
			INSERT INTO users (id, tenant_id, email, display_name, tenant_role, disabled_at, principal_id, identity_issuer, identity_subject, locale)
			VALUES ($1, $2, $3, NULLIF($4, ''), $5, CASE WHEN $6 THEN now() END, NULLIF($7, '')::uuid, NULLIF($8, ''), NULLIF($9, ''), $10)
			`+onConflictUpdate(found, `ON CONFLICT (id) DO UPDATE SET
				principal_id = CASE WHEN $7 <> '' THEN EXCLUDED.principal_id
					WHEN users.email IS DISTINCT FROM EXCLUDED.email OR users.identity_issuer IS NOT NULL THEN NULL
					ELSE users.principal_id END,
				identity_issuer = EXCLUDED.identity_issuer,
				identity_subject = EXCLUDED.identity_subject,
				email = EXCLUDED.email,
				display_name = EXCLUDED.display_name,
				locale = EXCLUDED.locale,
				tenant_role = EXCLUDED.tenant_role,
				disabled_at = CASE WHEN $6 THEN COALESCE(users.disabled_at, now()) ELSE NULL END,
				updated_at = CASE WHEN users.email IS DISTINCT FROM EXCLUDED.email
					OR users.identity_issuer IS DISTINCT FROM EXCLUDED.identity_issuer
					OR users.identity_subject IS DISTINCT FROM EXCLUDED.identity_subject
					OR users.display_name IS DISTINCT FROM EXCLUDED.display_name
					OR users.locale IS DISTINCT FROM EXCLUDED.locale
					OR users.tenant_role IS DISTINCT FROM EXCLUDED.tenant_role
					OR (users.disabled_at IS NOT NULL) IS DISTINCT FROM $6
					THEN now() ELSE users.updated_at END
			WHERE users.tenant_id = EXCLUDED.tenant_id`)+`
			RETURNING id, tenant_id, email, display_name, locale, tenant_role, disabled_at, updated_at, identity_issuer, identity_subject
			)
			SELECT id, tenant_id, email, COALESCE(display_name, ''), locale, tenant_role, disabled_at IS NOT NULL, updated_at, old_id IS NULL, ROW(old_email, old_display_name, old_locale, old_tenant_role, old_disabled_at, old_identity_issuer, old_identity_subject) IS DISTINCT FROM ROW(email, display_name, locale, tenant_role, disabled_at, identity_issuer, identity_subject)
			FROM upserted LEFT JOIN previous ON true`,
			account.UserID, account.TenantID, account.Email, account.DisplayName, account.TenantRole, disabled, principalID, issuer, subject, account.Locale).
			Scan(&user.ID, &user.TenantID, &user.Email, &user.DisplayName, &user.Locale, &user.TenantRole, &user.Disabled, &user.UpdatedAt, &created, &changed)
		if err != nil {
			return err
		}
		return recordProvisioningEvent(ctx, tx, account.TenantID, tenantdomain.ProvisioningActor(actor), tenantdomain.SubjectAccount, user.ID, created, changed)
	})
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "users_tenant_principal_unique" {
		return domain.User{}, domain.ErrPrincipalConflict
	}
	if errors.Is(err, tenantdomain.ErrPreconditionFailed) {
		return domain.User{}, domain.ErrPreconditionFailed
	}
	if errors.Is(err, pgx.ErrNoRows) || isUnique(err) {
		return domain.User{}, domain.ErrAlreadyExists
	}
	if isForeignKey(err) {
		return domain.User{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.User{}, fmt.Errorf("upsert user: %w", err)
	}
	if account.Identity != nil {
		identity := *account.Identity
		user.ProvisionedIdentity = &identity
	}
	return user, nil
}

// SetLocale writes only the locale of the account, whoever owns the member
// family. A change bumps the representation version and records the
// account.updated fact the journal publishes as member.updated.v1, with the
// person as actor and the application's own request ID, in one transaction;
// the stored value is a no-op that records nothing.
func (s *UserStore) SetLocale(ctx context.Context, change domain.LocaleChange) error {
	err := withTenant(ctx, s.pool, change.TenantID, func(tx pgx.Tx) error {
		if err := RequireLiveResource(ctx, tx, "member", change.TenantID, change.UserID); err != nil {
			return err
		}
		var current string
		if err := tx.QueryRow(ctx, `SELECT locale FROM users WHERE tenant_id = $1 AND id = $2 FOR UPDATE`, change.TenantID, change.UserID).Scan(&current); err != nil {
			return err
		}
		if current == change.Locale {
			return nil
		}
		if _, err := tx.Exec(ctx, `UPDATE users SET locale = $3, updated_at = now() WHERE tenant_id = $1 AND id = $2`, change.TenantID, change.UserID, change.Locale); err != nil {
			return err
		}
		return RecordResourceEvent(ctx, tx, ResourceEvent{TenantID: change.TenantID, ActorUserID: change.UserID, RequestID: change.RequestID,
			Action: "account.updated", ResourceType: string(tenantdomain.SubjectAccount), SubjectID: change.UserID})
	})
	if errors.Is(err, pgx.ErrNoRows) || errors.Is(err, tenantdomain.ErrNotFound) || errors.Is(err, tenantdomain.ErrDeleted) {
		return domain.ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("set account locale: %w", err)
	}
	return nil
}

func pgCode(err error, code string) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == code
}

func isUnique(err error) bool     { return pgCode(err, "23505") }
func isForeignKey(err error) bool { return pgCode(err, "23503") }
