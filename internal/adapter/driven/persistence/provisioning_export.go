package persistence

import (
	"context"
	"fmt"
	"io"

	"github.com/jackc/pgx/v5"
)

// Export writes the seven built-in resource families from one read-only snapshot.
// Tenant IDs are paged in bounded batches; scoped rows use transaction-local RLS.
// The caller captures a feed cursor before this snapshot and secures the output.
func (s *ProvisioningReadStore) Export(ctx context.Context, out io.Writer) (int64, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return 0, fmt.Errorf("begin export snapshot: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	count := int64(0)
	writeRows := func(query string, args ...any) error {
		rows, err := tx.Query(ctx, query, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var data []byte
			if err := rows.Scan(&data); err != nil {
				return err
			}
			if _, err := out.Write(append(data, '\n')); err != nil {
				return err
			}
			count++
		}
		return rows.Err()
	}
	after := ""
	for {
		rows, err := tx.Query(ctx, `SELECT id::text FROM tenants WHERE id::text>$1 ORDER BY id LIMIT 100`, after)
		if err != nil {
			return 0, fmt.Errorf("list export tenants: %w", err)
		}
		ids := []string{}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return 0, err
			}
			ids = append(ids, id)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return 0, err
		}
		if len(ids) == 0 {
			break
		}
		for _, id := range ids {
			if _, err := tx.Exec(ctx, `SELECT set_config('app.tenant_id',$1,true)`, id); err != nil {
				return 0, err
			}
			for _, resource := range []struct{ kind, key, representation, from string }{
				{"tenant", `jsonb_build_object('tenant_id',id)`, `jsonb_build_object('slug',slug,'name',name,'status',CASE WHEN deleted_at IS NOT NULL THEN 'deleted' WHEN disabled_at IS NULL THEN 'active' ELSE 'suspended' END)`, `tenants WHERE id=$1 ORDER BY id`},
				{"tenant_domain", `jsonb_build_object('tenant_id',tenant_id,'hostname',hostname)`, `jsonb_build_object('status',CASE WHEN disabled_at IS NULL THEN 'active' ELSE 'suspended' END)`, `tenant_domains WHERE tenant_id=$1 ORDER BY hostname COLLATE "C"`},
				{"organization", `jsonb_build_object('tenant_id',tenant_id,'organization_id',id)`, `jsonb_build_object('slug',slug,'name',name,'status',CASE WHEN deleted_at IS NOT NULL THEN 'deleted' WHEN disabled_at IS NULL THEN 'active' ELSE 'suspended' END)`, `organizations WHERE tenant_id=$1 ORDER BY id`},
				{"member", `jsonb_build_object('tenant_id',tenant_id,'member_id',id)`, `jsonb_build_object('email',email,'tenant_role',tenant_role,'status',CASE WHEN deleted_at IS NOT NULL THEN 'deleted' WHEN disabled_at IS NULL THEN 'active' ELSE 'suspended' END)
 || CASE WHEN display_name='' THEN '{}'::jsonb ELSE jsonb_build_object('display_name',display_name) END
 || CASE WHEN locale='' THEN '{}'::jsonb ELSE jsonb_build_object('locale',locale) END
 || CASE WHEN identity_issuer IS NULL THEN '{}'::jsonb ELSE jsonb_build_object('identity',jsonb_build_object('issuer',identity_issuer,'subject',identity_subject)) END`, `users WHERE tenant_id=$1 ORDER BY id`},
				{"organization_membership", `jsonb_build_object('tenant_id',tenant_id,'organization_id',organization_id,'member_id',user_id)`, `jsonb_build_object('role',role,'status',CASE WHEN disabled_at IS NULL THEN 'active' ELSE 'suspended' END)`, `organization_memberships WHERE tenant_id=$1 ORDER BY organization_id,user_id`},
				{"team", `jsonb_build_object('tenant_id',tenant_id,'organization_id',organization_id,'team_id',id)`, `jsonb_build_object('slug',slug,'name',name,'status',CASE WHEN disabled_at IS NULL THEN 'active' ELSE 'suspended' END)`, `teams WHERE tenant_id=$1 ORDER BY organization_id,id`},
				{"team_membership", `jsonb_build_object('tenant_id',tenant_id,'organization_id',organization_id,'team_id',team_id,'member_id',user_id)`, `jsonb_build_object('status',CASE WHEN disabled_at IS NULL THEN 'active' ELSE 'suspended' END)`, `team_memberships WHERE tenant_id=$1 ORDER BY organization_id,team_id,user_id`},
			} {
				// All SQL fragments are static application literals, never caller input.
				query := `SELECT jsonb_build_object('type','resource','resource_type','` + resource.kind + `','key',` + resource.key + `,'representation',` + resource.representation + `,'etag','W/"u-'||(extract(epoch FROM updated_at)*1000000)::bigint::text||'"') FROM ` + resource.from
				if err := writeRows(query, id); err != nil {
					return 0, fmt.Errorf("export %s: %w", resource.kind, err)
				}
			}
		}
		after = ids[len(ids)-1]
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("commit export snapshot: %w", err)
	}
	return count, nil
}
