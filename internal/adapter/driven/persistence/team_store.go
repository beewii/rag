package persistence

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/beewii/rag/internal/core/tenancy/domain"
	"github.com/beewii/rag/internal/core/tenancy/service"
)

// TeamStore persists teams for both writers. Team facts carry their key and
// version explicitly, so publication uses the keyed path of RecordResourceEvent.
type TeamStore struct{ pool *pgxpool.Pool }

var _ service.TeamStore = (*TeamStore)(nil)

func NewTeamStore(pool *pgxpool.Pool) *TeamStore { return &TeamStore{pool: pool} }

// teamActor is the exclusive audit actor of one team write.
type teamActor struct{ userID, uri, requestID string }

func provisioningTeamActor(actor domain.ProvisioningActor) teamActor {
	return teamActor{uri: actor.URI, requestID: actor.RequestID}
}
func consoleTeamActor(actor domain.Actor) teamActor {
	return teamActor{userID: actor.UserID, requestID: actor.RequestID}
}

func (a teamActor) recordTeam(ctx context.Context, tx pgx.Tx, item domain.Team, action domain.EventAction) error {
	return RecordResourceEvent(ctx, tx, ResourceEvent{TenantID: item.TenantID, ActorUserID: a.userID, ActorURI: a.uri, RequestID: a.requestID,
		Action: string(action), ResourceType: string(domain.SubjectTeam), SubjectID: item.ID,
		Key: teamKey(item.TenantID, item.OrganizationID, item.ID), UpdatedAt: item.UpdatedAt})
}

func (a teamActor) recordTeamMembership(ctx context.Context, tx pgx.Tx, item domain.TeamMembership, action domain.EventAction) error {
	key := teamKey(item.TenantID, item.OrganizationID, item.TeamID)
	key["member_id"] = item.UserID
	return RecordResourceEvent(ctx, tx, ResourceEvent{TenantID: item.TenantID, ActorUserID: a.userID, ActorURI: a.uri, RequestID: a.requestID,
		Action: string(action), ResourceType: string(domain.SubjectTeamMembership), SubjectID: item.TeamID + ":" + item.UserID,
		Key: key, UpdatedAt: item.UpdatedAt})
}

func teamKey(tenantID, organizationID, teamID string) map[string]string {
	return map[string]string{"tenant_id": tenantID, "organization_id": organizationID, "team_id": teamID}
}

// lockTeam serializes concurrent creations of one key across the primary and
// composite unique indexes, so a duplicate never surfaces as a false conflict.
func lockTeam(ctx context.Context, tx pgx.Tx, teamID string) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "team:"+teamID)
	return err
}

const teamColumns = `tenant_id, organization_id, id, slug, name, ` + statusExpression + `, updated_at`
const teamMembershipColumns = `tenant_id, organization_id, team_id, user_id, ` + statusExpression + `, updated_at`

func scanTeam(row pgx.Row) (domain.Team, error) {
	var item domain.Team
	err := row.Scan(&item.TenantID, &item.OrganizationID, &item.ID, &item.Slug, &item.Name, &item.Status, &item.UpdatedAt)
	return item, err
}

func scanTeamMembership(row pgx.Row) (domain.TeamMembership, error) {
	var item domain.TeamMembership
	err := row.Scan(&item.TenantID, &item.OrganizationID, &item.TeamID, &item.UserID, &item.Status, &item.UpdatedAt)
	return item, err
}

func teamWriteError(err error, operation string) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, pgx.ErrNoRows), isUnique(err):
		return domain.ErrConflict
	case isForeignKey(err):
		return domain.ErrNotFound
	case errors.Is(err, domain.ErrConflict), errors.Is(err, domain.ErrNotFound), errors.Is(err, domain.ErrDeleted), errors.Is(err, domain.ErrPreconditionFailed):
		return err
	default:
		return fmt.Errorf("%s: %w", operation, err)
	}
}

// upsertTeam writes the full team state. A key owned by another organization or
// tenant matches no row in the conditional update and becomes a conflict.
func upsertTeam(ctx context.Context, tx pgx.Tx, item domain.Team) (domain.Team, bool, bool, error) {
	disabled := item.Status == domain.StatusSuspended
	found, err := lockUpsertRow(ctx, tx, `SELECT true FROM teams WHERE id=$1 FOR UPDATE`, item.ID)
	if err != nil {
		return item, false, false, err
	}
	var created, changed bool
	err = tx.QueryRow(ctx, `
		WITH previous AS (
			SELECT id AS old_id, slug AS old_slug, name AS old_name, disabled_at AS old_disabled_at FROM teams WHERE id = $1
		), upserted AS (
		INSERT INTO teams (id, tenant_id, organization_id, slug, name, disabled_at)
		VALUES ($1, $2, $3, $4, $5, CASE WHEN $6 THEN now() END)
		`+onConflictUpdate(found, `ON CONFLICT (id) DO UPDATE SET
			slug = EXCLUDED.slug,
			name = EXCLUDED.name,
			disabled_at = CASE WHEN $6 THEN COALESCE(teams.disabled_at, now()) ELSE NULL END,
			updated_at = CASE WHEN teams.slug IS DISTINCT FROM EXCLUDED.slug
				OR teams.name IS DISTINCT FROM EXCLUDED.name
				OR (teams.disabled_at IS NOT NULL) IS DISTINCT FROM $6
				THEN now() ELSE teams.updated_at END
		WHERE teams.tenant_id = EXCLUDED.tenant_id AND teams.organization_id = EXCLUDED.organization_id`)+`
		RETURNING tenant_id, organization_id, id, slug, name, disabled_at, updated_at
		)
		SELECT `+teamColumns+`, old_id IS NULL, ROW(old_slug, old_name, old_disabled_at IS NOT NULL) IS DISTINCT FROM ROW(slug, name, disabled_at IS NOT NULL)
		FROM upserted LEFT JOIN previous ON true`,
		item.ID, item.TenantID, item.OrganizationID, item.Slug, item.Name, disabled).
		Scan(&item.TenantID, &item.OrganizationID, &item.ID, &item.Slug, &item.Name, &item.Status, &item.UpdatedAt, &created, &changed)
	return item, created, changed, err
}

// lockTeamMembership serializes writers of one team membership, whose callers
// take no scope lock that would. It precedes any row lock of the membership.
func lockTeamMembership(ctx context.Context, tx pgx.Tx, teamID, userID string) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "team-membership:"+teamID+":"+userID)
	return err
}

// upsertTeamMembership requires lockTeamMembership.
func upsertTeamMembership(ctx context.Context, tx pgx.Tx, item domain.TeamMembership) (domain.TeamMembership, bool, bool, error) {
	disabled := item.Status == domain.StatusSuspended
	if _, err := lockUpsertRow(ctx, tx, `SELECT true FROM team_memberships WHERE tenant_id=$1 AND organization_id=$2 AND team_id=$3 AND user_id=$4 FOR UPDATE`, item.TenantID, item.OrganizationID, item.TeamID, item.UserID); err != nil {
		return item, false, false, err
	}
	var created, changed bool
	err := tx.QueryRow(ctx, `
		WITH previous AS (
			SELECT user_id AS old_user_id, disabled_at AS old_disabled_at FROM team_memberships
			WHERE tenant_id = $1 AND organization_id = $2 AND team_id = $3 AND user_id = $4
		), upserted AS (
		INSERT INTO team_memberships (tenant_id, organization_id, team_id, user_id, disabled_at)
		VALUES ($1, $2, $3, $4, CASE WHEN $5 THEN now() END)
		ON CONFLICT (tenant_id, organization_id, team_id, user_id) DO UPDATE SET
			disabled_at = CASE WHEN $5 THEN COALESCE(team_memberships.disabled_at, now()) ELSE NULL END,
			updated_at = CASE WHEN (team_memberships.disabled_at IS NOT NULL) IS DISTINCT FROM $5
				THEN now() ELSE team_memberships.updated_at END
		RETURNING tenant_id, organization_id, team_id, user_id, disabled_at, updated_at
		)
		SELECT `+teamMembershipColumns+`, old_user_id IS NULL, (old_disabled_at IS NOT NULL) IS DISTINCT FROM (disabled_at IS NOT NULL)
		FROM upserted LEFT JOIN previous ON true`,
		item.TenantID, item.OrganizationID, item.TeamID, item.UserID, disabled).
		Scan(&item.TenantID, &item.OrganizationID, &item.TeamID, &item.UserID, &item.Status, &item.UpdatedAt, &created, &changed)
	return item, created, changed, err
}

func (s *TeamStore) EnsureTeam(ctx context.Context, actor domain.ProvisioningActor, item domain.Team, condition *domain.WriteCondition) (domain.Team, error) {
	err := withTenant(ctx, s.pool, item.TenantID, func(tx pgx.Tx) error {
		if err := RequireLiveResource(ctx, tx, "organization", item.TenantID, item.OrganizationID); err != nil {
			return err
		}
		if err := lockTeam(ctx, tx, item.ID); err != nil {
			return err
		}
		if err := checkWriteCondition(ctx, tx, condition, `SELECT updated_at FROM teams WHERE tenant_id=$1 AND organization_id=$2 AND id=$3 FOR UPDATE`, item.TenantID, item.OrganizationID, item.ID); err != nil {
			return err
		}
		result, created, changed, err := upsertTeam(ctx, tx, item)
		if err != nil {
			return err
		}
		item = result
		switch {
		case created:
			return provisioningTeamActor(actor).recordTeam(ctx, tx, item, domain.EventTeamCreated)
		case changed:
			return provisioningTeamActor(actor).recordTeam(ctx, tx, item, domain.EventTeamUpdated)
		}
		return nil
	})
	if err := teamWriteError(err, "upsert team"); err != nil {
		return domain.Team{}, err
	}
	return item, nil
}

func (s *TeamStore) EnsureTeamMembership(ctx context.Context, actor domain.ProvisioningActor, item domain.TeamMembership, condition *domain.WriteCondition) (domain.TeamMembership, error) {
	err := withTenant(ctx, s.pool, item.TenantID, func(tx pgx.Tx) error {
		if err := RequireLiveResource(ctx, tx, "organization", item.TenantID, item.OrganizationID); err != nil {
			return err
		}
		if err := RequireLiveResource(ctx, tx, "member", item.TenantID, item.UserID); err != nil {
			return err
		}
		if err := lockTeamMembership(ctx, tx, item.TeamID, item.UserID); err != nil {
			return err
		}
		if err := checkWriteCondition(ctx, tx, condition, `SELECT updated_at FROM team_memberships WHERE tenant_id=$1 AND organization_id=$2 AND team_id=$3 AND user_id=$4 FOR UPDATE`, item.TenantID, item.OrganizationID, item.TeamID, item.UserID); err != nil {
			return err
		}
		result, created, changed, err := upsertTeamMembership(ctx, tx, item)
		if err != nil {
			return err
		}
		item = result
		switch {
		case created:
			return provisioningTeamActor(actor).recordTeamMembership(ctx, tx, item, domain.EventTeamMembershipCreated)
		case changed:
			return provisioningTeamActor(actor).recordTeamMembership(ctx, tx, item, domain.EventTeamMembershipUpdated)
		}
		return nil
	})
	if err := teamWriteError(err, "upsert team membership"); err != nil {
		return domain.TeamMembership{}, err
	}
	return item, nil
}

// deleteTeam removes a team that has no memberships. A missing team succeeds
// unless the caller supplied a write condition.
func deleteTeam(ctx context.Context, tx pgx.Tx, actor teamActor, tenantID, organizationID, teamID string, condition *domain.WriteCondition) error {
	if err := lockTeam(ctx, tx, teamID); err != nil {
		return err
	}
	if err := checkWriteCondition(ctx, tx, condition, `SELECT updated_at FROM teams WHERE tenant_id=$1 AND organization_id=$2 AND id=$3 FOR UPDATE`, tenantID, organizationID, teamID); err != nil {
		return err
	}
	item, err := scanTeam(tx.QueryRow(ctx, `SELECT `+teamColumns+` FROM teams WHERE tenant_id=$1 AND organization_id=$2 AND id=$3 FOR UPDATE`, tenantID, organizationID, teamID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var members bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM team_memberships WHERE tenant_id=$1 AND organization_id=$2 AND team_id=$3)`, tenantID, organizationID, teamID).Scan(&members); err != nil {
		return err
	}
	if members {
		return domain.ErrConflict
	}
	// A grant never outlives its team: recreating it restores no access.
	if _, err := removeCollectionGrants(ctx, tx, tenantID, organizationID, grantActor(actor), `team_id = $3`, teamID); err != nil {
		return err
	}
	if err := actor.recordTeam(ctx, tx, item, domain.EventTeamDeleted); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `DELETE FROM teams WHERE tenant_id=$1 AND organization_id=$2 AND id=$3`, tenantID, organizationID, teamID)
	return err
}

func deleteTeamMembership(ctx context.Context, tx pgx.Tx, actor teamActor, tenantID, organizationID, teamID, userID string, condition *domain.WriteCondition) error {
	if err := checkWriteCondition(ctx, tx, condition, `SELECT updated_at FROM team_memberships WHERE tenant_id=$1 AND organization_id=$2 AND team_id=$3 AND user_id=$4 FOR UPDATE`, tenantID, organizationID, teamID, userID); err != nil {
		return err
	}
	item, err := scanTeamMembership(tx.QueryRow(ctx, `DELETE FROM team_memberships WHERE tenant_id=$1 AND organization_id=$2 AND team_id=$3 AND user_id=$4 RETURNING `+teamMembershipColumns, tenantID, organizationID, teamID, userID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return actor.recordTeamMembership(ctx, tx, item, domain.EventTeamMembershipDeleted)
}

// revokeTeamMemberships removes a member from every team of an organization
// before its organization membership disappears, publishing one deletion fact
// per team so the change feed never relies on a silent cascade.
func revokeTeamMemberships(ctx context.Context, tx pgx.Tx, actor teamActor, tenantID, organizationID, userID string) error {
	rows, err := tx.Query(ctx, `DELETE FROM team_memberships WHERE tenant_id=$1 AND organization_id=$2 AND user_id=$3 RETURNING `+teamMembershipColumns, tenantID, organizationID, userID)
	if err != nil {
		return err
	}
	var removed []domain.TeamMembership
	for rows.Next() {
		item, err := scanTeamMembership(rows)
		if err != nil {
			rows.Close()
			return err
		}
		removed = append(removed, item)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, item := range removed {
		if err := actor.recordTeamMembership(ctx, tx, item, domain.EventTeamMembershipDeleted); err != nil {
			return err
		}
	}
	return nil
}

func (s *TeamStore) DeleteTeam(ctx context.Context, actor domain.ProvisioningActor, tenantID, organizationID, teamID string, condition *domain.WriteCondition) error {
	err := withTenant(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		return deleteTeam(ctx, tx, provisioningTeamActor(actor), tenantID, organizationID, teamID, condition)
	})
	return teamWriteError(err, "delete team")
}

func (s *TeamStore) DeleteTeamMembership(ctx context.Context, actor domain.ProvisioningActor, tenantID, organizationID, teamID, memberID string, condition *domain.WriteCondition) error {
	err := withTenant(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		return deleteTeamMembership(ctx, tx, provisioningTeamActor(actor), tenantID, organizationID, teamID, memberID, condition)
	})
	return teamWriteError(err, "delete team membership")
}

func readTeams[T any](ctx context.Context, pool *pgxpool.Pool, tenantID, parentSQL string, parentArgs []any, query string, args []any, scan func(pgx.Row) (T, error)) ([]T, error) {
	items := make([]T, 0)
	err := withTenantReadOnly(ctx, pool, tenantID, func(tx pgx.Tx) error {
		if parentSQL != "" {
			var exists bool
			if err := tx.QueryRow(ctx, parentSQL, parentArgs...).Scan(&exists); err != nil {
				return err
			}
			if !exists {
				return domain.ErrNotFound
			}
		}
		rows, err := tx.Query(ctx, query, args...)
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
	})
	if errors.Is(err, domain.ErrNotFound) {
		return nil, err
	}
	if err != nil {
		return nil, fmt.Errorf("query teams: %w", err)
	}
	return items, nil
}

func first[T any](items []T, err error) (T, error) {
	var zero T
	if err != nil {
		return zero, err
	}
	if len(items) == 0 {
		return zero, domain.ErrNotFound
	}
	return items[0], nil
}

const organizationExists = `SELECT EXISTS (SELECT 1 FROM organizations WHERE tenant_id=$1 AND id=$2)`
const teamExists = `SELECT EXISTS (SELECT 1 FROM teams WHERE tenant_id=$1 AND organization_id=$2 AND id=$3)`

func (s *TeamStore) ReadTeam(ctx context.Context, tenantID, organizationID, teamID string) (domain.Team, error) {
	return first(readTeams(ctx, s.pool, tenantID, "", nil, `SELECT `+teamColumns+` FROM teams WHERE tenant_id=$1 AND organization_id=$2 AND id=$3`, []any{tenantID, organizationID, teamID}, scanTeam))
}

func (s *TeamStore) ListProvisioningTeams(ctx context.Context, tenantID, organizationID string, page domain.ReadPage) ([]domain.Team, error) {
	return readTeams(ctx, s.pool, tenantID, organizationExists, []any{tenantID, organizationID},
		`SELECT `+teamColumns+` FROM teams WHERE tenant_id=$1 AND organization_id=$2 AND ($3::text = '' OR id > NULLIF($3, '')::uuid) ORDER BY id LIMIT $4`,
		[]any{tenantID, organizationID, page.After, page.Limit + 1}, scanTeam)
}

func (s *TeamStore) ReadTeamMembership(ctx context.Context, tenantID, organizationID, teamID, memberID string) (domain.TeamMembership, error) {
	return first(readTeams(ctx, s.pool, tenantID, "", nil, `SELECT `+teamMembershipColumns+` FROM team_memberships WHERE tenant_id=$1 AND organization_id=$2 AND team_id=$3 AND user_id=$4`, []any{tenantID, organizationID, teamID, memberID}, scanTeamMembership))
}

func (s *TeamStore) ListProvisioningTeamMemberships(ctx context.Context, tenantID, organizationID, teamID string, page domain.ReadPage) ([]domain.TeamMembership, error) {
	return readTeams(ctx, s.pool, tenantID, teamExists, []any{tenantID, organizationID, teamID},
		`SELECT `+teamMembershipColumns+` FROM team_memberships WHERE tenant_id=$1 AND organization_id=$2 AND team_id=$3 AND ($4::text = '' OR user_id > NULLIF($4, '')::uuid) ORDER BY user_id LIMIT $5`,
		[]any{tenantID, organizationID, teamID, page.After, page.Limit + 1}, scanTeamMembership)
}

func (s *TeamStore) ListOrganizationTeams(ctx context.Context, tenantID, organizationID string) ([]domain.Team, error) {
	return readTeams(ctx, s.pool, tenantID, "", nil, `SELECT `+teamColumns+` FROM teams WHERE tenant_id=$1 AND organization_id=$2 ORDER BY name, id`, []any{tenantID, organizationID}, scanTeam)
}

func (s *TeamStore) ResolveTeam(ctx context.Context, tenantID, organizationID, slug string) (domain.Team, error) {
	return first(readTeams(ctx, s.pool, tenantID, "", nil, `SELECT `+teamColumns+` FROM teams WHERE tenant_id=$1 AND organization_id=$2 AND slug=$3`, []any{tenantID, organizationID, slug}, scanTeam))
}

func (s *TeamStore) ListTeamMembers(ctx context.Context, tenantID, organizationID, teamID string) ([]domain.TeamMember, error) {
	return readTeams(ctx, s.pool, tenantID, "", nil, `
		SELECT t.tenant_id, t.organization_id, t.team_id, t.user_id,
			CASE WHEN u.deleted_at IS NOT NULL THEN 'deleted' WHEN t.disabled_at IS NULL THEN 'active' ELSE 'suspended' END,
			t.updated_at, u.email, COALESCE(u.display_name, '')
		FROM team_memberships t JOIN users u ON u.tenant_id = t.tenant_id AND u.id = t.user_id
		WHERE t.tenant_id=$1 AND t.organization_id=$2 AND t.team_id=$3
		ORDER BY u.email, t.user_id`, []any{tenantID, organizationID, teamID},
		func(row pgx.Row) (domain.TeamMember, error) {
			var item domain.TeamMember
			err := row.Scan(&item.TenantID, &item.OrganizationID, &item.TeamID, &item.UserID, &item.Status, &item.UpdatedAt, &item.Email, &item.DisplayName)
			return item, err
		})
}

func (s *TeamStore) ListTeamCandidates(ctx context.Context, tenantID, organizationID, teamID string) ([]domain.OrganizationMember, error) {
	return readTeams(ctx, s.pool, tenantID, "", nil, `
		SELECT m.tenant_id, m.organization_id, m.user_id, u.email, COALESCE(u.display_name, ''), m.role, `+"CASE WHEN m.disabled_at IS NULL THEN 'active' ELSE 'suspended' END"+`
		FROM organization_memberships m JOIN users u ON u.tenant_id = m.tenant_id AND u.id = m.user_id
		WHERE m.tenant_id=$1 AND m.organization_id=$2 AND u.deleted_at IS NULL
		  AND NOT EXISTS (SELECT 1 FROM team_memberships t
			WHERE t.tenant_id = m.tenant_id AND t.organization_id = m.organization_id AND t.team_id = $3 AND t.user_id = m.user_id)
		ORDER BY u.email, m.user_id`, []any{tenantID, organizationID, teamID},
		func(row pgx.Row) (domain.OrganizationMember, error) {
			var item domain.OrganizationMember
			err := row.Scan(&item.TenantID, &item.OrganizationID, &item.UserID, &item.Email, &item.DisplayName, &item.Role, &item.Status)
			return item, err
		})
}

func (s *TeamStore) CreateTeam(ctx context.Context, actor domain.Actor, item domain.Team) (domain.Team, error) {
	err := withTenant(ctx, s.pool, actor.TenantID, func(tx pgx.Tx) error {
		if err := RequireLiveResource(ctx, tx, "organization", actor.TenantID, item.OrganizationID); err != nil {
			return err
		}
		created, err := scanTeam(tx.QueryRow(ctx, `INSERT INTO teams (tenant_id, organization_id, slug, name) VALUES ($1, $2, $3, $4) RETURNING `+teamColumns,
			actor.TenantID, item.OrganizationID, item.Slug, item.Name))
		if err != nil {
			return err
		}
		item = created
		return consoleTeamActor(actor).recordTeam(ctx, tx, item, domain.EventTeamCreated)
	})
	if err := teamWriteError(err, "insert team"); err != nil {
		return domain.Team{}, err
	}
	return item, nil
}

// SaveTeam records a rename and a status change as distinct facts, both
// referring to the resulting version.
func (s *TeamStore) SaveTeam(ctx context.Context, actor domain.Actor, item domain.Team) (domain.Team, error) {
	err := withTenant(ctx, s.pool, actor.TenantID, func(tx pgx.Tx) error {
		if err := RequireLiveResource(ctx, tx, "organization", actor.TenantID, item.OrganizationID); err != nil {
			return err
		}
		previous, err := scanTeam(tx.QueryRow(ctx, `SELECT `+teamColumns+` FROM teams WHERE tenant_id=$1 AND organization_id=$2 AND id=$3 FOR UPDATE`, actor.TenantID, item.OrganizationID, item.ID))
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.ErrNotFound
		}
		if err != nil {
			return err
		}
		renamed := previous.Slug != item.Slug || previous.Name != item.Name
		if !renamed && previous.Status == item.Status {
			item = previous
			return nil
		}
		result, _, _, err := upsertTeam(ctx, tx, item)
		if err != nil {
			return err
		}
		item = result
		if renamed {
			if err := consoleTeamActor(actor).recordTeam(ctx, tx, item, domain.EventTeamUpdated); err != nil {
				return err
			}
		}
		if previous.Status != item.Status {
			return consoleTeamActor(actor).recordTeam(ctx, tx, item, domain.EventTeamStatusChanged)
		}
		return nil
	})
	if err := teamWriteError(err, "update team"); err != nil {
		return domain.Team{}, err
	}
	return item, nil
}

func (s *TeamStore) RemoveTeam(ctx context.Context, actor domain.Actor, tenantID, organizationID, teamID string) error {
	err := withTenant(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		return deleteTeam(ctx, tx, consoleTeamActor(actor), tenantID, organizationID, teamID, nil)
	})
	return teamWriteError(err, "remove team")
}

func (s *TeamStore) SetTeamMembership(ctx context.Context, actor domain.Actor, item domain.TeamMembership) (domain.TeamMembership, error) {
	err := withTenant(ctx, s.pool, actor.TenantID, func(tx pgx.Tx) error {
		if err := RequireLiveResource(ctx, tx, "organization", actor.TenantID, item.OrganizationID); err != nil {
			return err
		}
		if err := RequireLiveResource(ctx, tx, "member", actor.TenantID, item.UserID); err != nil {
			return err
		}
		if err := lockTeamMembership(ctx, tx, item.TeamID, item.UserID); err != nil {
			return err
		}
		result, created, changed, err := upsertTeamMembership(ctx, tx, item)
		if err != nil {
			return err
		}
		item = result
		switch {
		case created:
			return consoleTeamActor(actor).recordTeamMembership(ctx, tx, item, domain.EventTeamMembershipGranted)
		case changed:
			return consoleTeamActor(actor).recordTeamMembership(ctx, tx, item, domain.EventTeamMembershipStatusChanged)
		}
		return nil
	})
	if err := teamWriteError(err, "upsert team membership"); err != nil {
		return domain.TeamMembership{}, err
	}
	return item, nil
}

func (s *TeamStore) RemoveTeamMembership(ctx context.Context, actor domain.Actor, tenantID, organizationID, teamID, userID string) error {
	err := withTenant(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		return deleteTeamMembership(ctx, tx, consoleTeamActor(actor), tenantID, organizationID, teamID, userID, nil)
	})
	return teamWriteError(err, "remove team membership")
}
