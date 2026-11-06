package persistence

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/kvitrvn/go-saas/internal/core/tenancy/domain"
	"github.com/kvitrvn/go-saas/internal/core/tenancy/service"
)

type ProvisioningReadStore struct{ pool *pgxpool.Pool }

var _ service.ProvisioningReadStore = (*ProvisioningReadStore)(nil)

func NewProvisioningReadStore(pool *pgxpool.Pool) *ProvisioningReadStore {
	return &ProvisioningReadStore{pool: pool}
}

func (s *ProvisioningReadStore) CursorKey(ctx context.Context) ([]byte, error) {
	var key []byte
	if err := s.pool.QueryRow(ctx, `SELECT secret FROM provisioning_cursor_key WHERE singleton`).Scan(&key); err != nil {
		return nil, fmt.Errorf("load provisioning cursor key: %w", err)
	}
	return key, nil
}

// The SQL and scanner are application-owned. Scoped reads always execute with
// transaction-local RLS, including the parent check for an empty collection.
func provisioningRows[T any](ctx context.Context, pool *pgxpool.Pool, tenantID, organizationID string, checkParent bool, query string, args []any, scan func(pgx.Rows) (T, error)) ([]T, error) {
	items := make([]T, 0)
	read := func(q interface {
		Query(context.Context, string, ...any) (pgx.Rows, error)
		QueryRow(context.Context, string, ...any) pgx.Row
	}) error {
		if checkParent {
			var exists bool
			parentSQL := `SELECT EXISTS (SELECT 1 FROM tenants WHERE id=$1)`
			parentArgs := []any{tenantID}
			if organizationID != "" {
				parentSQL = `SELECT EXISTS (SELECT 1 FROM organizations WHERE tenant_id=$1 AND id=$2)`
				parentArgs = append(parentArgs, organizationID)
			}
			if err := q.QueryRow(ctx, parentSQL, parentArgs...).Scan(&exists); err != nil {
				return err
			}
			if !exists {
				return domain.ErrNotFound
			}
		}
		rows, err := q.Query(ctx, query, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			item, err := scan(rows)
			if err != nil {
				return err
			}
			items = append(items, item)
		}
		return rows.Err()
	}
	var err error
	if tenantID == "" {
		err = read(pool)
	} else {
		err = withTenantReadOnly(ctx, pool, tenantID, func(tx pgx.Tx) error { return read(tx) })
	}
	if err != nil {
		return nil, fmt.Errorf("query provisioning resources: %w", err)
	}
	return items, nil
}

func scanProvisioningTenant(rows pgx.Rows) (domain.Tenant, error) {
	var item domain.Tenant
	err := rows.Scan(&item.ID, &item.Slug, &item.Name, &item.Status, &item.UpdatedAt)
	return item, err
}

func (s *ProvisioningReadStore) ReadTenant(ctx context.Context, tenantID string) (domain.Tenant, error) {
	items, err := provisioningRows(ctx, s.pool, "", "", false, `SELECT id, slug, name, CASE WHEN deleted_at IS NOT NULL THEN 'deleted' WHEN disabled_at IS NULL THEN 'active' ELSE 'suspended' END, updated_at FROM tenants WHERE id=$1`, []any{tenantID}, scanProvisioningTenant)
	if err != nil {
		return domain.Tenant{}, err
	}
	if len(items) == 0 {
		return domain.Tenant{}, domain.ErrNotFound
	}
	return items[0], nil
}

func (s *ProvisioningReadStore) ListProvisioningTenants(ctx context.Context, page domain.ReadPage) ([]domain.Tenant, error) {
	return provisioningRows(ctx, s.pool, "", "", false, `SELECT id, slug, name, CASE WHEN deleted_at IS NOT NULL THEN 'deleted' WHEN disabled_at IS NULL THEN 'active' ELSE 'suspended' END, updated_at FROM tenants WHERE ($1::text = '' OR id > NULLIF($1, '')::uuid) ORDER BY id LIMIT $2`, []any{page.After, page.Limit + 1}, scanProvisioningTenant)
}

func scanProvisioningDomain(rows pgx.Rows) (domain.TenantDomain, error) {
	var item domain.TenantDomain
	err := rows.Scan(&item.TenantID, &item.Hostname, &item.Status, &item.UpdatedAt)
	return item, err
}

func (s *ProvisioningReadStore) ReadDomain(ctx context.Context, tenantID, hostname string) (domain.TenantDomain, error) {
	items, err := provisioningRows(ctx, s.pool, tenantID, "", false, `SELECT tenant_id, hostname, CASE WHEN disabled_at IS NULL THEN 'active' ELSE 'suspended' END, updated_at FROM tenant_domains WHERE tenant_id=$1 AND hostname=$2`, []any{tenantID, hostname}, scanProvisioningDomain)
	if err != nil {
		return domain.TenantDomain{}, err
	}
	if len(items) == 0 {
		return domain.TenantDomain{}, domain.ErrNotFound
	}
	return items[0], nil
}

func (s *ProvisioningReadStore) ListProvisioningDomains(ctx context.Context, tenantID string, page domain.ReadPage) ([]domain.TenantDomain, error) {
	return provisioningRows(ctx, s.pool, tenantID, "", true, `SELECT tenant_id, hostname, CASE WHEN disabled_at IS NULL THEN 'active' ELSE 'suspended' END, updated_at FROM tenant_domains WHERE tenant_id=$1 AND ($2::text = '' OR hostname COLLATE "C" > $2 COLLATE "C") ORDER BY hostname COLLATE "C" LIMIT $3`, []any{tenantID, page.After, page.Limit + 1}, scanProvisioningDomain)
}

func scanProvisioningOrganization(rows pgx.Rows) (domain.Organization, error) {
	var item domain.Organization
	err := rows.Scan(&item.ID, &item.TenantID, &item.Slug, &item.Name, &item.Status, &item.UpdatedAt)
	return item, err
}

func (s *ProvisioningReadStore) ReadOrganization(ctx context.Context, tenantID, organizationID string) (domain.Organization, error) {
	items, err := provisioningRows(ctx, s.pool, tenantID, "", false, `SELECT id, tenant_id, slug, name, CASE WHEN deleted_at IS NOT NULL THEN 'deleted' WHEN disabled_at IS NULL THEN 'active' ELSE 'suspended' END, updated_at FROM organizations WHERE tenant_id=$1 AND id=$2`, []any{tenantID, organizationID}, scanProvisioningOrganization)
	if err != nil {
		return domain.Organization{}, err
	}
	if len(items) == 0 {
		return domain.Organization{}, domain.ErrNotFound
	}
	return items[0], nil
}

func (s *ProvisioningReadStore) ListProvisioningOrganizations(ctx context.Context, tenantID string, page domain.ReadPage) ([]domain.Organization, error) {
	return provisioningRows(ctx, s.pool, tenantID, "", true, `SELECT id, tenant_id, slug, name, CASE WHEN deleted_at IS NOT NULL THEN 'deleted' WHEN disabled_at IS NULL THEN 'active' ELSE 'suspended' END, updated_at FROM organizations WHERE tenant_id=$1 AND ($2::text = '' OR id > NULLIF($2, '')::uuid) ORDER BY id LIMIT $3`, []any{tenantID, page.After, page.Limit + 1}, scanProvisioningOrganization)
}

func scanProvisioningMember(rows pgx.Rows) (domain.Account, error) {
	var item domain.Account
	err := rows.Scan(&item.TenantID, &item.UserID, &item.Email, &item.DisplayName, &item.TenantRole, &item.Status, &item.UpdatedAt, &item.IdentityIssuer, &item.IdentitySubject, &item.Locale)
	return item, err
}

func (s *ProvisioningReadStore) ReadMember(ctx context.Context, tenantID, memberID string) (domain.Account, error) {
	items, err := provisioningRows(ctx, s.pool, tenantID, "", false, `SELECT tenant_id, id, email, COALESCE(display_name, ''), tenant_role, CASE WHEN deleted_at IS NOT NULL THEN 'deleted' WHEN disabled_at IS NULL THEN 'active' ELSE 'suspended' END, updated_at, COALESCE(identity_issuer, ''), COALESCE(identity_subject, ''), locale FROM users WHERE tenant_id=$1 AND id=$2`, []any{tenantID, memberID}, scanProvisioningMember)
	if err != nil {
		return domain.Account{}, err
	}
	if len(items) == 0 {
		return domain.Account{}, domain.ErrNotFound
	}
	return items[0], nil
}

func (s *ProvisioningReadStore) ListProvisioningMembers(ctx context.Context, tenantID string, page domain.ReadPage) ([]domain.Account, error) {
	return provisioningRows(ctx, s.pool, tenantID, "", true, `SELECT tenant_id, id, email, COALESCE(display_name, ''), tenant_role, CASE WHEN deleted_at IS NOT NULL THEN 'deleted' WHEN disabled_at IS NULL THEN 'active' ELSE 'suspended' END, updated_at, COALESCE(identity_issuer, ''), COALESCE(identity_subject, ''), locale FROM users WHERE tenant_id=$1 AND ($2::text = '' OR id > NULLIF($2, '')::uuid) ORDER BY id LIMIT $3`, []any{tenantID, page.After, page.Limit + 1}, scanProvisioningMember)
}

func scanProvisioningMembership(rows pgx.Rows) (domain.OrganizationMembership, error) {
	var item domain.OrganizationMembership
	err := rows.Scan(&item.TenantID, &item.OrganizationID, &item.UserID, &item.Role, &item.Status, &item.UpdatedAt)
	return item, err
}

func (s *ProvisioningReadStore) ReadMembership(ctx context.Context, tenantID, organizationID, memberID string) (domain.OrganizationMembership, error) {
	items, err := provisioningRows(ctx, s.pool, tenantID, organizationID, false, `SELECT tenant_id, organization_id, user_id, role, CASE WHEN disabled_at IS NULL THEN 'active' ELSE 'suspended' END, updated_at FROM organization_memberships WHERE tenant_id=$1 AND organization_id=$2 AND user_id=$3`, []any{tenantID, organizationID, memberID}, scanProvisioningMembership)
	if err != nil {
		return domain.OrganizationMembership{}, err
	}
	if len(items) == 0 {
		return domain.OrganizationMembership{}, domain.ErrNotFound
	}
	return items[0], nil
}

func (s *ProvisioningReadStore) ListProvisioningMemberships(ctx context.Context, tenantID, organizationID string, page domain.ReadPage) ([]domain.OrganizationMembership, error) {
	return provisioningRows(ctx, s.pool, tenantID, organizationID, true, `SELECT tenant_id, organization_id, user_id, role, CASE WHEN disabled_at IS NULL THEN 'active' ELSE 'suspended' END, updated_at FROM organization_memberships WHERE tenant_id=$1 AND organization_id=$2 AND ($3::text = '' OR user_id > NULLIF($3, '')::uuid) ORDER BY user_id LIMIT $4`, []any{tenantID, organizationID, page.After, page.Limit + 1}, scanProvisioningMembership)
}
