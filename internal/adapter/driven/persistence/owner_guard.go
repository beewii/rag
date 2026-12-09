package persistence

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/beewii/rag/internal/core/tenancy/domain"
)

// Serialize owner changes before reading or locking individual records. The
// transaction-scoped advisory lock works with both database roles and across
// replicas, without requiring UPDATE privileges on the parent. A hash collision
// only serializes unrelated scopes; it cannot weaken the invariant.
func lockTenantOwners(ctx context.Context, tx pgx.Tx, tenantID string) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "tenant-owners:"+tenantID)
	return err
}

func lockOrganizationOwners(ctx context.Context, tx pgx.Tx, tenantID, organizationID string) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "organization-owners:"+tenantID+":"+organizationID)
	return err
}

func requireAnotherOrganizationOwner(ctx context.Context, tx pgx.Tx, tenantID, organizationID, userID string) error {
	var exists bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM organization_memberships
		WHERE tenant_id = $1 AND organization_id = $2 AND user_id <> $3
		  AND role = 'owner' AND disabled_at IS NULL)`, tenantID, organizationID, userID).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return domain.ErrLastOwner
	}
	return nil
}

// requireAnotherTenantOwner refuses a change that would leave a tenant with no
// active owner, which would make the tenant console permanently unreachable
// without the control plane.
func requireAnotherTenantOwner(ctx context.Context, tx pgx.Tx, tenantID, userID string) error {
	var remaining int
	if err := tx.QueryRow(ctx, `
		SELECT count(*) FROM users
		WHERE tenant_id = $1 AND id <> $2 AND tenant_role = 'owner' AND disabled_at IS NULL`, tenantID, userID).
		Scan(&remaining); err != nil {
		return err
	}
	if remaining == 0 {
		return domain.ErrLastOwner
	}
	return nil
}

// requireMemberCapacity refuses to activate userID, a new account or a
// suspended one, when the tenant already has as many active members as its
// limit, 0 meaning none. Call it after lockTenantOwners, which a limit change
// takes too, so two activations never share the last place. A write that
// activates nobody never calls it, so lowering a limit suspends no one and
// still lets active accounts change.
func requireMemberCapacity(ctx context.Context, tx pgx.Tx, tenantID, userID string) error {
	var full bool
	// An unknown tenant is not full: the write then fails on its foreign key.
	if err := tx.QueryRow(ctx, `
		SELECT COALESCE((SELECT t.max_active_members > 0 AND t.max_active_members <= (
			SELECT count(*) FROM users u WHERE u.tenant_id = t.id AND u.id::text <> $2 AND u.disabled_at IS NULL)
		FROM tenants t WHERE t.id = $1), false)`, tenantID, userID).Scan(&full); err != nil {
		return err
	}
	if full {
		return domain.ErrMemberLimit
	}
	return nil
}
