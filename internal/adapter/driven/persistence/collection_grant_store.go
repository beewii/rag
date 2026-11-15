package persistence

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/beewii/rag/internal/core/collections/domain"
	"github.com/beewii/rag/internal/core/collections/port/driven"
)

var _ driven.AccessStore = (*CollectionStore)(nil)

// grantActor is the exclusive audit actor of a grant change: a member of the
// console, or the provisioning actor that removes a membership or a team.
type grantActor struct{ userID, uri, requestID string }

func memberGrantActor(actor domain.Actor) grantActor {
	return grantActor{userID: actor.UserID, requestID: actor.RequestID}
}

type collectionGrant struct {
	collectionID   string
	userID, teamID *string
	createdAt      time.Time
}

func scanCollectionGrant(row pgx.CollectableRow) (collectionGrant, error) {
	var grant collectionGrant
	err := row.Scan(&grant.collectionID, &grant.userID, &grant.teamID, &grant.createdAt)
	return grant, err
}

// recordCollectionGrant writes the identifier-only fact of one grant. Its key
// names the member or the team, so the purge of a member erases the facts of
// its grants.
func recordCollectionGrant(ctx context.Context, tx pgx.Tx, tenantID, organizationID string, actor grantActor, grant collectionGrant, action string) error {
	key := map[string]string{"tenant_id": tenantID, "organization_id": organizationID, "collection_id": grant.collectionID}
	subject := grant.collectionID
	if grant.userID != nil {
		key["member_id"], subject = *grant.userID, subject+":member:"+*grant.userID
	} else {
		key["team_id"], subject = *grant.teamID, subject+":team:"+*grant.teamID
	}
	return RecordResourceEvent(ctx, tx, ResourceEvent{
		TenantID: tenantID, ActorUserID: actor.userID, ActorURI: actor.uri, RequestID: actor.requestID,
		Action: action, ResourceType: domain.GrantSubject, SubjectID: subject, Key: key, UpdatedAt: grant.createdAt,
	})
}

// removeCollectionGrants deletes the grants of an organization that
// condition selects, with one fact each, in the caller's transaction.
// condition starts its own parameters at $3: $1 and $2 are the tenant and
// the organization. The removal of a collection, a membership or a team
// calls it after locking that row FOR UPDATE, which a new grant waits for
// through its foreign key, so a grant added meanwhile is either seen here or
// refused.
func removeCollectionGrants(ctx context.Context, tx pgx.Tx, tenantID, organizationID string, actor grantActor, condition string, args ...any) (int, error) {
	rows, err := tx.Query(ctx, `DELETE FROM collection_grants WHERE tenant_id = $1 AND organization_id = $2 AND `+condition+`
		RETURNING collection_id, user_id, team_id, created_at`, append([]any{tenantID, organizationID}, args...)...)
	if err != nil {
		return 0, err
	}
	grants, err := pgx.CollectRows(rows, scanCollectionGrant)
	if err != nil {
		return 0, err
	}
	for _, grant := range grants {
		if err := recordCollectionGrant(ctx, tx, tenantID, organizationID, actor, grant, domain.EventGrantRevoked); err != nil {
			return 0, err
		}
	}
	return len(grants), nil
}

// grantSubject names the subject of a grant: the account of a member, or a
// team, the other column staying NULL.
func grantSubject(kind domain.SubjectKind, subjectID string) (userID, teamID *string) {
	if kind == domain.SubjectMember {
		return &subjectID, nil
	}
	return nil, &subjectID
}

func scanGrantee(row pgx.CollectableRow) (domain.Grantee, error) {
	var item domain.Grantee
	err := row.Scan(&item.Kind, &item.ID, &item.Label, &item.Suspended)
	return item, err
}

// Members are listed by email and teams by name; a member is suspended when
// its account or its organization membership is.
const (
	grantedMembers = `SELECT 'member', u.id, u.email, u.disabled_at IS NOT NULL OR m.disabled_at IS NOT NULL
		FROM organization_memberships m JOIN users u ON u.tenant_id = m.tenant_id AND u.id = m.user_id`
	grantedTeams = `SELECT 'team', t.id, t.name, t.disabled_at IS NOT NULL FROM teams t`
)

func (s *CollectionStore) Grants(ctx context.Context, scope domain.Scope, collectionID string) ([]domain.Grant, error) {
	var items []domain.Grant
	err := withTenantReadOnly(ctx, s.pool, scope.TenantID(), func(tx pgx.Tx) error {
		if err := requireCollection(ctx, tx, scope, collectionID); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `
			SELECT * FROM (
				SELECT 'member' AS kind, u.id, u.email AS label, u.disabled_at IS NOT NULL OR m.disabled_at IS NOT NULL, g.created_at
				FROM collection_grants g
				JOIN organization_memberships m ON m.tenant_id = g.tenant_id AND m.organization_id = g.organization_id AND m.user_id = g.user_id
				JOIN users u ON u.tenant_id = m.tenant_id AND u.id = m.user_id
				WHERE g.tenant_id = $1 AND g.organization_id = $2 AND g.collection_id = $3
				UNION ALL
				SELECT 'team', t.id, t.name, t.disabled_at IS NOT NULL, g.created_at
				FROM collection_grants g
				JOIN teams t ON t.tenant_id = g.tenant_id AND t.organization_id = g.organization_id AND t.id = g.team_id
				WHERE g.tenant_id = $1 AND g.organization_id = $2 AND g.collection_id = $3
			) grants ORDER BY kind, lower(label), id`, scope.TenantID(), scope.OrganizationID(), collectionID)
		if err != nil {
			return err
		}
		items, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (domain.Grant, error) {
			var item domain.Grant
			err := row.Scan(&item.Grantee.Kind, &item.Grantee.ID, &item.Grantee.Label, &item.Grantee.Suspended, &item.CreatedAt)
			return item, err
		})
		return err
	})
	return items, collectionError(err, "list collection grants")
}

func (s *CollectionStore) Grantees(ctx context.Context, scope domain.Scope, collectionID string) ([]domain.Grantee, error) {
	var items []domain.Grantee
	err := withTenantReadOnly(ctx, s.pool, scope.TenantID(), func(tx pgx.Tx) error {
		if err := requireCollection(ctx, tx, scope, collectionID); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `
			SELECT * FROM (
				`+grantedMembers+`
				WHERE m.tenant_id = $1 AND m.organization_id = $2 AND u.deleted_at IS NULL
				  AND NOT EXISTS (SELECT 1 FROM collection_grants g WHERE g.tenant_id = m.tenant_id AND g.organization_id = m.organization_id AND g.collection_id = $3 AND g.user_id = m.user_id)
				UNION ALL
				`+grantedTeams+`
				WHERE t.tenant_id = $1 AND t.organization_id = $2
				  AND NOT EXISTS (SELECT 1 FROM collection_grants g WHERE g.tenant_id = t.tenant_id AND g.organization_id = t.organization_id AND g.collection_id = $3 AND g.team_id = t.id)
			) grantees (kind, id, label, suspended) ORDER BY kind, lower(label), id`, scope.TenantID(), scope.OrganizationID(), collectionID)
		if err != nil {
			return err
		}
		items, err = pgx.CollectRows(rows, scanGrantee)
		return err
	})
	return items, collectionError(err, "list collection grantees")
}

// Grant locks the collection; its foreign key on the membership or the team
// waits for a removal in flight, which locks that row first, and then refuses
// a subject that left.
func (s *CollectionStore) Grant(ctx context.Context, scope domain.Scope, actor domain.Actor, collectionID string, kind domain.SubjectKind, subjectID string) (bool, error) {
	var given bool
	err := s.writeCollection(ctx, scope, "grant collection", func(tx pgx.Tx) error {
		if err := lockCollection(ctx, tx, scope, collectionID); err != nil {
			return err
		}
		userID, teamID := grantSubject(kind, subjectID)
		rows, err := tx.Query(ctx, `INSERT INTO collection_grants (tenant_id, organization_id, collection_id, user_id, team_id) VALUES ($1, $2, $3, $4, $5)
			ON CONFLICT DO NOTHING
			RETURNING collection_id, user_id, team_id, created_at`, scope.TenantID(), scope.OrganizationID(), collectionID, userID, teamID)
		if err != nil {
			return err
		}
		grants, err := pgx.CollectRows(rows, scanCollectionGrant)
		if err != nil {
			return err
		}
		for _, grant := range grants {
			if err := recordCollectionGrant(ctx, tx, scope.TenantID(), scope.OrganizationID(), memberGrantActor(actor), grant, domain.EventGrantGiven); err != nil {
				return err
			}
		}
		given = len(grants) == 1
		return nil
	})
	return given, err
}

func (s *CollectionStore) Revoke(ctx context.Context, scope domain.Scope, actor domain.Actor, collectionID string, kind domain.SubjectKind, subjectID string) (bool, error) {
	var revoked bool
	err := s.writeCollection(ctx, scope, "revoke collection grant", func(tx pgx.Tx) error {
		if err := lockCollection(ctx, tx, scope, collectionID); err != nil {
			return err
		}
		column := "team_id"
		if kind == domain.SubjectMember {
			column = "user_id"
		}
		// column comes from the two literals above, never from input.
		removed, err := removeCollectionGrants(ctx, tx, scope.TenantID(), scope.OrganizationID(), memberGrantActor(actor), `collection_id = $3 AND `+column+` = $4`, collectionID, subjectID)
		revoked = removed > 0
		return err
	})
	return revoked, err
}

// readableCollections selects the collections an account reads in an
// organization: $1 the tenant, $2 the organization, $3 the account. A grant
// counts while the tenant, the organization, the account and its
// organization membership are active, and for a team grant the team and the
// team membership too; every join names the tenant and the organization.
const readableCollections = `
	SELECT DISTINCT g.collection_id FROM collection_grants g
	JOIN tenants tn ON tn.id = g.tenant_id AND tn.disabled_at IS NULL AND tn.deleted_at IS NULL
	JOIN organizations o ON o.tenant_id = g.tenant_id AND o.id = g.organization_id AND o.disabled_at IS NULL AND o.deleted_at IS NULL
	JOIN users u ON u.tenant_id = g.tenant_id AND u.id = $3 AND u.disabled_at IS NULL AND u.deleted_at IS NULL
	JOIN organization_memberships m ON m.tenant_id = g.tenant_id AND m.organization_id = g.organization_id AND m.user_id = $3 AND m.disabled_at IS NULL
	WHERE g.tenant_id = $1 AND g.organization_id = $2
	  AND (g.user_id = $3 OR g.team_id IN (
		SELECT t.id FROM teams t
		JOIN team_memberships tm ON tm.tenant_id = t.tenant_id AND tm.organization_id = t.organization_id AND tm.team_id = t.id
		WHERE t.tenant_id = $1 AND t.organization_id = $2 AND t.disabled_at IS NULL AND tm.user_id = $3 AND tm.disabled_at IS NULL))`

func (s *CollectionStore) ReadableCollections(ctx context.Context, scope domain.Scope, accountID string) ([]string, error) {
	var ids []string
	err := withTenantReadOnly(ctx, s.pool, scope.TenantID(), func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT collection_id FROM (`+readableCollections+`) readable ORDER BY collection_id`,
			scope.TenantID(), scope.OrganizationID(), accountID)
		if err != nil {
			return err
		}
		ids, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	})
	return ids, collectionError(err, "read readable collections")
}

func (s *CollectionStore) ReadableEntries(ctx context.Context, scope domain.Scope, accountID, collectionID string, limit int) ([]string, error) {
	var ids []string
	err := withTenantReadOnly(ctx, s.pool, scope.TenantID(), func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT DISTINCT d.entry_id FROM collection_documents d
			JOIN catalog_entries e ON e.tenant_id = d.tenant_id AND e.organization_id = d.organization_id AND e.id = d.entry_id
			JOIN sources s ON s.tenant_id = e.tenant_id AND s.organization_id = e.organization_id AND s.id = e.source_id
			WHERE d.tenant_id = $1 AND d.organization_id = $2 AND d.collection_id IN (`+readableCollections+`)
			  AND ($4 = '' OR d.collection_id = NULLIF($4, '')::uuid)
			ORDER BY d.entry_id LIMIT $5`, scope.TenantID(), scope.OrganizationID(), accountID, collectionID, limit)
		if err != nil {
			return err
		}
		ids, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	})
	return ids, collectionError(err, "read readable entries")
}
