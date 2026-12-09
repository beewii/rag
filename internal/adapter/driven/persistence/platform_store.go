package persistence

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	platformdomain "github.com/beewii/rag/internal/core/platform/domain"
	platformdriven "github.com/beewii/rag/internal/core/platform/port/driven"
	tenantdomain "github.com/beewii/rag/internal/core/tenancy/domain"
)

type PlatformStore struct{ pool *pgxpool.Pool }

var _ platformdriven.Store = (*PlatformStore)(nil)

func NewPlatformStore(pool *pgxpool.Pool) *PlatformStore { return &PlatformStore{pool: pool} }

func (s *PlatformStore) ListTenants(ctx context.Context) ([]platformdomain.Tenant, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT t.id, t.slug, t.name,
			CASE WHEN t.deleted_at IS NOT NULL THEN 'deleted' WHEN t.disabled_at IS NULL THEN 'active' ELSE 'suspended' END,
			COALESCE(d.hostname, ''), COALESCE(o.status, 'not_queued')
		FROM tenants t
		LEFT JOIN LATERAL (
			SELECT hostname FROM tenant_domains WHERE tenant_id = t.id ORDER BY created_at, hostname LIMIT 1
		) d ON true
		LEFT JOIN LATERAL (
			SELECT q.status FROM access_email_outbox q
			WHERE q.tenant_id = t.id
			ORDER BY q.created_at LIMIT 1
		) o ON true
		ORDER BY t.name, t.id`)
	if err != nil {
		return nil, fmt.Errorf("query platform tenants: %w", err)
	}
	defer rows.Close()
	var result []platformdomain.Tenant
	for rows.Next() {
		var item platformdomain.Tenant
		if err := rows.Scan(&item.ID, &item.Slug, &item.Name, &item.Status, &item.Domain, &item.InitialEmailStatus); err != nil {
			return nil, fmt.Errorf("scan platform tenant: %w", err)
		}
		result = append(result, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate platform tenants: %w", err)
	}
	return result, nil
}

func (s *PlatformStore) CreateTenant(ctx context.Context, actor platformdomain.Actor, input platformdomain.CreateTenant) (platformdomain.Tenant, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return platformdomain.Tenant{}, fmt.Errorf("begin platform tenant creation: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// The platform administrator who names their own email owns the tenant
	// at once; a plugin links no principal.
	var ownerPrincipalID *string
	if !actor.IsPlugin() {
		var actorEmail string
		if err := tx.QueryRow(ctx, `SELECT COALESCE(email, '') FROM principals WHERE id = $1`, actor.PrincipalID).Scan(&actorEmail); err != nil {
			return platformdomain.Tenant{}, platformWriteError(err)
		}
		if actorEmail == input.OwnerEmail {
			ownerPrincipalID = &actor.PrincipalID
		}
	}
	item := platformdomain.Tenant{Slug: input.Slug, Name: input.Name, Domain: input.Domain, Status: platformdomain.StatusActive, InitialEmailStatus: "pending"}
	if err := tx.QueryRow(ctx, `INSERT INTO tenants (slug, name) VALUES ($1, $2) RETURNING id`, input.Slug, input.Name).Scan(&item.ID); err != nil {
		return platformdomain.Tenant{}, platformWriteError(err)
	}
	if input.Domain != "" {
		if _, err := tx.Exec(ctx, `INSERT INTO tenant_domains (hostname, tenant_id) VALUES ($1, $2)`, input.Domain, item.ID); err != nil {
			return platformdomain.Tenant{}, platformWriteError(err)
		}
	}
	if _, err := tx.Exec(ctx, `SELECT set_config('app.tenant_id', $1, true)`, item.ID); err != nil {
		return platformdomain.Tenant{}, fmt.Errorf("set new tenant context: %w", err)
	}
	var userID string
	if err := tx.QueryRow(
		ctx,
		`INSERT INTO users (tenant_id, email, tenant_role, principal_id) VALUES ($1, $2, $3, $4) RETURNING id`,
		item.ID,
		input.OwnerEmail,
		tenantdomain.TenantRoleOwner,
		ownerPrincipalID,
	).Scan(&userID); err != nil {
		return platformdomain.Tenant{}, platformWriteError(err)
	}
	var organizationID string
	if err := tx.QueryRow(
		ctx,
		`INSERT INTO organizations (tenant_id, slug, name) VALUES ($1, $2, $3) RETURNING id`,
		item.ID,
		platformdomain.InitialOrganizationSlug,
		platformdomain.InitialOrganizationName,
	).
		Scan(&organizationID); err != nil {
		return platformdomain.Tenant{}, fmt.Errorf("create initial organization: %w", err)
	}
	// The bootstrap facts of a plugin name the plugin; those of the platform
	// administrator name the new owner, the only tenant actor there is.
	record := func(action tenantdomain.EventAction, subject tenantdomain.EventSubject, subjectID string) error {
		if actor.IsPlugin() {
			_, err := tx.Exec(ctx, `SELECT record_plugin_tenancy_event($1, $2, $3, $4, $5, $6)`, item.ID, actor.URI, actor.RequestID, string(action), string(subject), subjectID)
			return err
		}
		return RecordResourceEvent(ctx, tx, ResourceEvent{TenantID: item.ID, ActorUserID: userID, RequestID: actor.RequestID, Action: string(action), ResourceType: string(subject), SubjectID: subjectID})
	}
	if err := record(tenantdomain.EventAccountCreated, tenantdomain.SubjectAccount, userID); err != nil {
		return platformdomain.Tenant{}, fmt.Errorf("record initial owner creation: %w", err)
	}

	if err := record(tenantdomain.EventOrganizationCreated, tenantdomain.SubjectOrganization, organizationID); err != nil {
		return platformdomain.Tenant{}, fmt.Errorf("record initial organization creation: %w", err)
	}
	if _, err := tx.Exec(
		ctx,
		`INSERT INTO organization_memberships (tenant_id, organization_id, user_id, role) VALUES ($1, $2, $3, $4)`,
		item.ID,
		organizationID,
		userID,
		tenantdomain.OrganizationRoleOwner,
	); err != nil {
		return platformdomain.Tenant{}, fmt.Errorf("create initial organization membership: %w", err)
	}
	membershipSubjectID := organizationID + ":" + userID
	if err := record(tenantdomain.EventMembershipGranted, tenantdomain.SubjectOrganizationMembership, membershipSubjectID); err != nil {
		return platformdomain.Tenant{}, fmt.Errorf("record initial organization membership: %w", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO access_email_outbox (message_type, tenant_id, user_id) VALUES ('access_email.send.v1', $1, $2)`, item.ID, userID); err != nil {
		return platformdomain.Tenant{}, fmt.Errorf("enqueue initial access email: %w", err)
	}
	if err := recordPlatformEvent(ctx, tx, actor, "tenant.created", "tenant", item.ID); err != nil {
		return platformdomain.Tenant{}, fmt.Errorf("record platform tenant creation: %w", err)
	}
	if input.Domain != "" {
		if err := recordPlatformEvent(ctx, tx, actor, "tenant_domain.created", "tenant_domain", item.ID+":"+input.Domain); err != nil {
			return platformdomain.Tenant{}, fmt.Errorf("record initial domain creation: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return platformdomain.Tenant{}, fmt.Errorf("commit platform tenant creation: %w", err)
	}
	return item, nil
}

func (s *PlatformStore) SetTenantStatus(ctx context.Context, actor platformdomain.Actor, tenantID string, status platformdomain.Status) error {
	disabled := status == platformdomain.StatusSuspended
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin tenant status change: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := LockLifecycleWrites(ctx, tx); err != nil {
		return err
	}
	if err := RequireLiveResource(ctx, tx, "tenant", tenantID, tenantID); err != nil {
		return platformdomain.ErrConflict
	}
	var previouslyDisabled bool
	if err := tx.QueryRow(ctx, `SELECT disabled_at IS NOT NULL FROM tenants WHERE id = $1 FOR UPDATE`, tenantID).Scan(&previouslyDisabled); err != nil {
		return platformWriteError(err)
	}
	if previouslyDisabled == disabled {
		return tx.Commit(ctx)
	}
	tag, err := tx.Exec(ctx, `UPDATE tenants SET disabled_at = CASE WHEN $2 THEN COALESCE(disabled_at, now()) END, updated_at = now() WHERE id = $1`, tenantID, disabled)
	if err != nil {
		return platformWriteError(err)
	}
	if tag.RowsAffected() != 1 {
		return platformdomain.ErrNotFound
	}
	if err := recordPlatformEvent(ctx, tx, actor, "tenant.status_changed", "tenant", tenantID); err != nil {
		return fmt.Errorf("record tenant status change: %w", err)
	}
	return tx.Commit(ctx)
}

func (s *PlatformStore) SetDomainStatus(ctx context.Context, actor platformdomain.Actor, tenantID, hostname string, status platformdomain.Status) error {
	disabled := status == platformdomain.StatusSuspended
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin domain status change: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := LockLifecycleWrites(ctx, tx); err != nil {
		return err
	}
	if err := RequireLiveResource(ctx, tx, "tenant", tenantID, tenantID); err != nil {
		return platformdomain.ErrConflict
	}
	var previouslyDisabled bool
	if err := tx.QueryRow(ctx, `SELECT disabled_at IS NOT NULL FROM tenant_domains WHERE tenant_id = $1 AND hostname = $2 FOR UPDATE`, tenantID, hostname).Scan(&previouslyDisabled); err != nil {
		return platformWriteError(err)
	}
	if previouslyDisabled == disabled {
		return tx.Commit(ctx)
	}
	tag, err := tx.Exec(ctx, `UPDATE tenant_domains SET disabled_at = CASE WHEN $3 THEN COALESCE(disabled_at, now()) END, updated_at = now() WHERE tenant_id = $1 AND hostname = $2`, tenantID, hostname, disabled)
	if err != nil {
		return platformWriteError(err)
	}
	if tag.RowsAffected() != 1 {
		return platformdomain.ErrNotFound
	}
	if err := recordPlatformEvent(ctx, tx, actor, "tenant_domain.status_changed", "tenant_domain", tenantID+":"+hostname); err != nil {
		return fmt.Errorf("record domain status change: %w", err)
	}
	return tx.Commit(ctx)
}

// ScheduleTenantDeletion runs the tenant-only lifecycle function, which
// takes the exclusive lifecycle lock and records tenant.deleted.
func (s *PlatformStore) ScheduleTenantDeletion(ctx context.Context, actor platformdomain.Actor, tenantID string, retention time.Duration) error {
	_, err := s.pool.Exec(ctx, `SELECT schedule_tenant_deletion($1, $2, $3, $4)`, tenantID, actor.URI, actor.RequestID, int64((retention+time.Second-1)/time.Second))
	return platformLifecycleError(err)
}

// CancelTenantDeletion runs the tenant-only lifecycle function, which records
// tenant.status_changed when a deletion was pending.
func (s *PlatformStore) CancelTenantDeletion(ctx context.Context, actor platformdomain.Actor, tenantID string) error {
	_, err := s.pool.Exec(ctx, `SELECT cancel_tenant_deletion($1, $2, $3)`, tenantID, actor.URI, actor.RequestID)
	return platformLifecycleError(err)
}

// SetTenantLimits takes the tenant owner lock that every member activation
// takes before counting, so a limit and an activation never interleave. The
// limit is no part of the tenant representation: its version stays, and its
// fact stays off the change feed.
func (s *PlatformStore) SetTenantLimits(ctx context.Context, actor platformdomain.Actor, tenantID string, maxActiveMembers int64) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin tenant limits change: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := LockLifecycleWrites(ctx, tx); err != nil {
		return err
	}
	if err := RequireLiveResource(ctx, tx, "tenant", tenantID, tenantID); errors.Is(err, tenantdomain.ErrDeleted) {
		return platformdomain.ErrConflict
	} else if err != nil {
		return err
	}
	if err := lockTenantOwners(ctx, tx, tenantID); err != nil {
		return err
	}
	var previous int64
	if err := tx.QueryRow(ctx, `SELECT max_active_members FROM tenants WHERE id = $1 FOR UPDATE`, tenantID).Scan(&previous); err != nil {
		return platformWriteError(err)
	}
	if previous == maxActiveMembers {
		return tx.Commit(ctx)
	}
	if _, err := tx.Exec(ctx, `UPDATE tenants SET max_active_members = $2 WHERE id = $1`, tenantID, maxActiveMembers); err != nil {
		return platformWriteError(err)
	}
	if err := recordPlatformEvent(ctx, tx, actor, "tenant.limits_changed", "tenant", tenantID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// recordPlatformEvent appends a platform fact attributed to the principal or
// the plugin of the actor; an empty request ID gets a fresh one.
func recordPlatformEvent(ctx context.Context, tx pgx.Tx, actor platformdomain.Actor, action, subjectType, subjectID string) error {
	principalID := actor.PrincipalID
	if actor.IsPlugin() {
		principalID = ""
	}
	if _, err := tx.Exec(ctx, `INSERT INTO platform_events (actor_principal_id, actor_uri, action, subject_type, subject_id, request_id)
		VALUES (NULLIF($1, '')::uuid, NULLIF($2, ''), $3, $4, $5, COALESCE(NULLIF($6, ''), replace(gen_random_uuid()::text, '-', '')))`,
		principalID, actor.URI, action, subjectType, subjectID, actor.RequestID); err != nil {
		return fmt.Errorf("record platform event %s: %w", action, err)
	}
	return nil
}

func platformLifecycleError(err error) error {
	switch {
	case err == nil:
		return nil
	case pgCode(err, "P7504"):
		return platformdomain.ErrNotFound
	case pgCode(err, "P7501"):
		return platformdomain.ErrConflict
	case pgCode(err, "P7510"):
		return platformdomain.ErrPurgeDue
	}
	return fmt.Errorf("change tenant lifecycle: %w", err)
}

func platformWriteError(err error) error {
	if isUnique(err) {
		return platformdomain.ErrConflict
	}
	if isForeignKey(err) || errors.Is(err, pgx.ErrNoRows) {
		return platformdomain.ErrNotFound
	}
	return fmt.Errorf("write platform state: %w", err)
}
