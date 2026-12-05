package persistence

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/beewii/rag/internal/core/tenancy/domain"
	"github.com/beewii/rag/internal/core/tenancy/port/driven"
)

type TenancyStore struct{ pool *pgxpool.Pool }

var _ driven.Store = (*TenancyStore)(nil)

func NewTenancyStore(pool *pgxpool.Pool) *TenancyStore { return &TenancyStore{pool: pool} }

func (s *TenancyStore) EnsureTenant(ctx context.Context, actor domain.ProvisioningActor, item domain.Tenant, condition *domain.WriteCondition) (domain.Tenant, error) {
	disabled := item.Status == domain.StatusSuspended
	err := withTenant(ctx, s.pool, item.ID, func(tx pgx.Tx) error {
		if err := RequireLiveResource(ctx, tx, "tenant", item.ID, item.ID); err != nil {
			return err
		}
		if err := lockTenantOwners(ctx, tx, item.ID); err != nil {
			return err
		}
		if err := checkWriteCondition(ctx, tx, condition, `SELECT updated_at FROM tenants WHERE id=$1 FOR UPDATE`, item.ID); err != nil {
			return err
		}
		if _, err := lockUpsertRow(ctx, tx, `SELECT true FROM tenants WHERE id=$1 FOR UPDATE`, item.ID); err != nil {
			return err
		}
		var created, changed bool
		err := tx.QueryRow(ctx, `
		WITH previous AS (
			SELECT id AS old_id, slug AS old_slug, name AS old_name, disabled_at AS old_disabled_at FROM tenants WHERE id = $1
		), upserted AS (
		INSERT INTO tenants (id, slug, name, disabled_at)
		VALUES ($1, $2, $3, CASE WHEN $4 THEN now() END)
		ON CONFLICT (id) DO UPDATE SET
			slug = EXCLUDED.slug,
			name = EXCLUDED.name,
			disabled_at = CASE WHEN $4 THEN COALESCE(tenants.disabled_at, now()) ELSE NULL END,
			updated_at = CASE WHEN tenants.slug IS DISTINCT FROM EXCLUDED.slug
				OR tenants.name IS DISTINCT FROM EXCLUDED.name
				OR (tenants.disabled_at IS NOT NULL) IS DISTINCT FROM $4
				THEN now() ELSE tenants.updated_at END
		RETURNING id, slug, name, disabled_at, updated_at
		)
		SELECT id, slug, name, CASE WHEN disabled_at IS NULL THEN 'active' ELSE 'suspended' END, updated_at, old_id IS NULL, ROW(old_slug, old_name, old_disabled_at) IS DISTINCT FROM ROW(slug, name, disabled_at)
		FROM upserted LEFT JOIN previous ON true`, item.ID, item.Slug, item.Name, disabled).
			Scan(&item.ID, &item.Slug, &item.Name, &item.Status, &item.UpdatedAt, &created, &changed)
		if err != nil {
			return err
		}
		return recordProvisioningEvent(ctx, tx, item.ID, actor, domain.SubjectTenant, item.ID, created, changed)
	})
	if isUnique(err) {
		return domain.Tenant{}, domain.ErrConflict
	}
	if err != nil {
		return domain.Tenant{}, fmt.Errorf("upsert tenant: %w", err)
	}
	return item, nil
}

func (s *TenancyStore) EnsureTenantDomain(ctx context.Context, actor domain.ProvisioningActor, item domain.TenantDomain, condition *domain.WriteCondition) (domain.TenantDomain, error) {
	disabled := item.Status == domain.StatusSuspended
	err := withTenant(ctx, s.pool, item.TenantID, func(tx pgx.Tx) error {
		if err := RequireLiveResource(ctx, tx, "tenant", item.TenantID, item.TenantID); err != nil {
			return err
		}
		if err := lockDomain(ctx, tx, item.Hostname); err != nil {
			return err
		}
		if err := checkWriteCondition(ctx, tx, condition, `SELECT updated_at FROM tenant_domains WHERE tenant_id=$1 AND hostname=$2 FOR UPDATE`, item.TenantID, item.Hostname); err != nil {
			return err
		}
		found, err := lockUpsertRow(ctx, tx, `SELECT true FROM tenant_domains WHERE hostname=$1 FOR UPDATE`, item.Hostname)
		if err != nil {
			return err
		}
		var created, changed bool
		err = tx.QueryRow(ctx, `
		WITH previous AS (
			SELECT hostname AS old_hostname, disabled_at AS old_disabled_at FROM tenant_domains WHERE hostname = $1
		), upserted AS (
		INSERT INTO tenant_domains (hostname, tenant_id, disabled_at)
		VALUES ($1, $2, CASE WHEN $3 THEN now() END)
		`+onConflictUpdate(found, `ON CONFLICT (hostname) DO UPDATE SET
			disabled_at = CASE WHEN $3 THEN COALESCE(tenant_domains.disabled_at, now()) ELSE NULL END,
			updated_at = CASE WHEN (tenant_domains.disabled_at IS NOT NULL) IS DISTINCT FROM $3 THEN now() ELSE tenant_domains.updated_at END
		WHERE tenant_domains.tenant_id = EXCLUDED.tenant_id`)+`
		RETURNING tenant_id, hostname, disabled_at, updated_at
		)
		SELECT tenant_id, hostname, CASE WHEN disabled_at IS NULL THEN 'active' ELSE 'suspended' END, updated_at, old_hostname IS NULL, ROW(old_disabled_at) IS DISTINCT FROM ROW(disabled_at)
		FROM upserted LEFT JOIN previous ON true`, item.Hostname, item.TenantID, disabled).
			Scan(&item.TenantID, &item.Hostname, &item.Status, &item.UpdatedAt, &created, &changed)
		if err != nil {
			return err
		}
		return recordProvisioningEvent(ctx, tx, item.TenantID, actor, domain.SubjectTenantDomain, item.Hostname, created, changed)
	})
	if errors.Is(err, pgx.ErrNoRows) || isUnique(err) {
		return domain.TenantDomain{}, domain.ErrConflict
	}
	if isForeignKey(err) {
		return domain.TenantDomain{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.TenantDomain{}, fmt.Errorf("upsert tenant domain: %w", err)
	}
	return item, nil
}

func (s *TenancyStore) EnsureOrganization(ctx context.Context, actor domain.ProvisioningActor, item domain.Organization, condition *domain.WriteCondition) (domain.Organization, error) {
	disabled := item.Status == domain.StatusSuspended
	err := withTenant(ctx, s.pool, item.TenantID, func(tx pgx.Tx) error {
		if err := RequireLiveResource(ctx, tx, "organization", item.TenantID, item.ID); err != nil {
			return err
		}
		// Serialize identical creations across both the primary and composite
		// unique indexes, not only the ON CONFLICT arbiter.
		if err := lockOrganizationOwners(ctx, tx, item.TenantID, item.ID); err != nil {
			return err
		}
		if err := checkWriteCondition(ctx, tx, condition, `SELECT updated_at FROM organizations WHERE tenant_id=$1 AND id=$2 FOR UPDATE`, item.TenantID, item.ID); err != nil {
			return err
		}
		found, err := lockUpsertRow(ctx, tx, `SELECT true FROM organizations WHERE id=$1 FOR UPDATE`, item.ID)
		if err != nil {
			return err
		}
		var created, changed bool
		err = tx.QueryRow(ctx, `
			WITH previous AS (
				SELECT id AS old_id, slug AS old_slug, name AS old_name, disabled_at AS old_disabled_at FROM organizations WHERE id = $1
			), upserted AS (
			INSERT INTO organizations (id, tenant_id, slug, name, disabled_at)
			VALUES ($1, $2, $3, $4, CASE WHEN $5 THEN now() END)
			`+onConflictUpdate(found, `ON CONFLICT (id) DO UPDATE SET
				slug = EXCLUDED.slug,
				name = EXCLUDED.name,
				disabled_at = CASE WHEN $5 THEN COALESCE(organizations.disabled_at, now()) ELSE NULL END,
				updated_at = CASE WHEN organizations.slug IS DISTINCT FROM EXCLUDED.slug
					OR organizations.name IS DISTINCT FROM EXCLUDED.name
					OR (organizations.disabled_at IS NOT NULL) IS DISTINCT FROM $5
					THEN now() ELSE organizations.updated_at END
			WHERE organizations.tenant_id = EXCLUDED.tenant_id`)+`
			RETURNING id, tenant_id, slug, name, disabled_at, updated_at
			)
			SELECT id, tenant_id, slug, name, CASE WHEN disabled_at IS NULL THEN 'active' ELSE 'suspended' END, updated_at, old_id IS NULL, ROW(old_slug, old_name, old_disabled_at) IS DISTINCT FROM ROW(slug, name, disabled_at)
			FROM upserted LEFT JOIN previous ON true`, item.ID, item.TenantID, item.Slug, item.Name, disabled).
			Scan(&item.ID, &item.TenantID, &item.Slug, &item.Name, &item.Status, &item.UpdatedAt, &created, &changed)
		if err != nil {
			return err
		}
		return recordProvisioningEvent(ctx, tx, item.TenantID, actor, domain.SubjectOrganization, item.ID, created, changed)
	})
	if errors.Is(err, pgx.ErrNoRows) || isUnique(err) {
		return domain.Organization{}, domain.ErrConflict
	}
	if isForeignKey(err) {
		return domain.Organization{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.Organization{}, fmt.Errorf("upsert organization: %w", err)
	}
	return item, nil
}

func (s *TenancyStore) EnsureOrganizationMembership(ctx context.Context, actor domain.ProvisioningActor, item domain.OrganizationMembership, condition *domain.WriteCondition) (domain.OrganizationMembership, error) {
	disabled := item.Status == domain.StatusSuspended
	err := withTenant(ctx, s.pool, item.TenantID, func(tx pgx.Tx) error {
		if err := RequireLiveResource(ctx, tx, "member", item.TenantID, item.UserID); err != nil {
			return err
		}
		if err := RequireLiveResource(ctx, tx, "organization", item.TenantID, item.OrganizationID); err != nil {
			return err
		}
		if err := lockOrganizationOwners(ctx, tx, item.TenantID, item.OrganizationID); err != nil {
			return err
		}
		if err := checkWriteCondition(ctx, tx, condition, `SELECT updated_at FROM organization_memberships WHERE tenant_id=$1 AND organization_id=$2 AND user_id=$3 FOR UPDATE`, item.TenantID, item.OrganizationID, item.UserID); err != nil {
			return err
		}
		if disabled || item.Role != domain.OrganizationRoleOwner {
			var losingOwner bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM organization_memberships
				WHERE tenant_id = $1 AND organization_id = $2 AND user_id = $3
				  AND role = 'owner' AND disabled_at IS NULL)`,
				item.TenantID, item.OrganizationID, item.UserID).Scan(&losingOwner); err != nil {
				return err
			}
			if losingOwner {
				if err := requireAnotherOrganizationOwner(ctx, tx, item.TenantID, item.OrganizationID, item.UserID); err != nil {
					return err
				}
			}
		}
		if _, err := lockUpsertRow(ctx, tx, `SELECT true FROM organization_memberships WHERE tenant_id=$1 AND organization_id=$2 AND user_id=$3 FOR UPDATE`, item.TenantID, item.OrganizationID, item.UserID); err != nil {
			return err
		}
		var created, changed bool
		err := tx.QueryRow(ctx, `
			WITH previous AS (
				SELECT user_id AS old_user_id, role AS old_role, disabled_at AS old_disabled_at FROM organization_memberships
				WHERE tenant_id = $1 AND organization_id = $2 AND user_id = $3
			), upserted AS (
			INSERT INTO organization_memberships (tenant_id, organization_id, user_id, role, disabled_at)
			VALUES ($1, $2, $3, $4, CASE WHEN $5 THEN now() END)
			ON CONFLICT (tenant_id, organization_id, user_id) DO UPDATE SET
				role = EXCLUDED.role,
				disabled_at = CASE WHEN $5 THEN COALESCE(organization_memberships.disabled_at, now()) ELSE NULL END,
				updated_at = CASE WHEN organization_memberships.role IS DISTINCT FROM EXCLUDED.role
					OR (organization_memberships.disabled_at IS NOT NULL) IS DISTINCT FROM $5
					THEN now() ELSE organization_memberships.updated_at END
			RETURNING tenant_id, organization_id, user_id, role, disabled_at, updated_at
			)
			SELECT tenant_id, organization_id, user_id, role, CASE WHEN disabled_at IS NULL THEN 'active' ELSE 'suspended' END, updated_at, old_user_id IS NULL, ROW(old_role, old_disabled_at) IS DISTINCT FROM ROW(role, disabled_at)
			FROM upserted LEFT JOIN previous ON true`,
			item.TenantID, item.OrganizationID, item.UserID, item.Role, disabled).
			Scan(&item.TenantID, &item.OrganizationID, &item.UserID, &item.Role, &item.Status, &item.UpdatedAt, &created, &changed)
		if err != nil {
			return err
		}
		return recordProvisioningEvent(ctx, tx, item.TenantID, actor, domain.SubjectOrganizationMembership, item.OrganizationID+":"+item.UserID, created, changed)
	})
	if isForeignKey(err) {
		return domain.OrganizationMembership{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.OrganizationMembership{}, fmt.Errorf("upsert organization membership: %w", err)
	}
	return item, nil
}

func (s *TenancyStore) ResolveActiveTenantByHostname(ctx context.Context, hostname string) (domain.Tenant, error) {
	var tenant domain.Tenant
	err := s.pool.QueryRow(ctx, `SELECT id, slug, name FROM resolve_active_tenant_by_hostname($1)`, hostname).
		Scan(&tenant.ID, &tenant.Slug, &tenant.Name)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Tenant{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.Tenant{}, fmt.Errorf("resolve tenant by hostname: %w", err)
	}
	tenant.Status = domain.StatusActive
	return tenant, nil
}

func (s *TenancyStore) ListAccessibleOrganizations(ctx context.Context, tenantID, userID string) ([]domain.Organization, error) {
	var result []domain.Organization
	err := withTenantReadOnly(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT o.id, o.tenant_id, o.slug, o.name
			FROM organizations o JOIN organization_memberships m
			  ON m.tenant_id = o.tenant_id AND m.organization_id = o.id
			WHERE o.tenant_id = $1 AND m.user_id = $2 AND o.disabled_at IS NULL AND m.disabled_at IS NULL
			ORDER BY o.name, o.id`, tenantID, userID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var item domain.Organization
			if err := rows.Scan(&item.ID, &item.TenantID, &item.Slug, &item.Name); err != nil {
				return err
			}
			item.Status = domain.StatusActive
			result = append(result, item)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("query organizations: %w", err)
	}
	return result, nil
}

// ResolveAccessibleOrganization requires an active membership. A tenant role is
// deliberately absent from the predicate: supervising a tenant never opens an
// organization, so a tenant owner without a membership gets ErrNotFound here
// exactly like anybody else.
func (s *TenancyStore) ResolveAccessibleOrganization(ctx context.Context, tenantID, userID, slug string) (domain.OrganizationAccess, error) {
	var access domain.OrganizationAccess
	err := withTenantReadOnly(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
			SELECT o.id, o.tenant_id, o.slug, o.name, m.role
			FROM organizations o JOIN organization_memberships m
			  ON m.tenant_id = o.tenant_id AND m.organization_id = o.id
			WHERE o.tenant_id=$1 AND m.user_id=$2 AND o.slug=$3 AND o.disabled_at IS NULL AND m.disabled_at IS NULL`, tenantID, userID, slug).
			Scan(&access.Organization.ID, &access.Organization.TenantID, &access.Organization.Slug, &access.Organization.Name, &access.Role)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.OrganizationAccess{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.OrganizationAccess{}, fmt.Errorf("query accessible organization: %w", err)
	}
	access.Organization.Status = domain.StatusActive
	return access, nil
}
