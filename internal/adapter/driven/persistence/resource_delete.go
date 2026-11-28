package persistence

import (
	"context"
	"errors"
	"fmt"

	"github.com/beewii/rag/internal/core/tenancy/domain"
	"github.com/jackc/pgx/v5"
)

func lockDomain(ctx context.Context, tx pgx.Tx, hostname string) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, "domain:"+hostname)
	return err
}

func (s *TenancyStore) DeleteDomain(ctx context.Context, actor domain.ProvisioningActor, tenantID, hostname string, condition *domain.WriteCondition) error {
	err := withTenant(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		if err := lockDomain(ctx, tx, hostname); err != nil {
			return err
		}
		if err := checkWriteCondition(ctx, tx, condition, `SELECT updated_at FROM tenant_domains WHERE tenant_id=$1 AND hostname=$2 FOR UPDATE`, tenantID, hostname); err != nil {
			return err
		}
		var found string
		err := tx.QueryRow(ctx, `SELECT hostname FROM tenant_domains WHERE tenant_id=$1 AND hostname=$2 FOR UPDATE`, tenantID, hostname).Scan(&found)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		// Publish before removing the row so the built-in publisher captures its
		// last representation version. Failure of either operation rolls both back.
		if err := RecordResourceEvent(ctx, tx, ResourceEvent{TenantID: tenantID, ActorURI: actor.URI, RequestID: actor.RequestID, Action: "tenant_domain.deleted", ResourceType: "tenant_domain", SubjectID: hostname}); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `DELETE FROM tenant_domains WHERE tenant_id=$1 AND hostname=$2`, tenantID, hostname)
		return err
	})
	if err != nil {
		return fmt.Errorf("delete tenant domain: %w", err)
	}
	return nil
}

func (s *TenancyStore) DeleteMembership(ctx context.Context, actor domain.ProvisioningActor, tenantID, organizationID, memberID string, condition *domain.WriteCondition) error {
	err := withTenant(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		if err := lockOrganizationOwners(ctx, tx, tenantID, organizationID); err != nil {
			return err
		}
		if err := checkWriteCondition(ctx, tx, condition, `SELECT updated_at FROM organization_memberships WHERE tenant_id=$1 AND organization_id=$2 AND user_id=$3 FOR UPDATE`, tenantID, organizationID, memberID); err != nil {
			return err
		}
		var owner bool
		err := tx.QueryRow(ctx, `SELECT role='owner' AND disabled_at IS NULL FROM organization_memberships WHERE tenant_id=$1 AND organization_id=$2 AND user_id=$3 FOR UPDATE`, tenantID, organizationID, memberID).Scan(&owner)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if owner {
			if err := requireAnotherOrganizationOwner(ctx, tx, tenantID, organizationID, memberID); err != nil {
				return err
			}
		}
		if err := revokeTeamMemberships(ctx, tx, provisioningTeamActor(actor), tenantID, organizationID, memberID); err != nil {
			return err
		}
		// A grant never outlives its subject: recreating the membership
		// restores no access.
		if _, err := removeCollectionGrants(ctx, tx, tenantID, organizationID, grantActor{uri: actor.URI, requestID: actor.RequestID}, `user_id = $3`, memberID); err != nil {
			return err
		}
		if err := RecordResourceEvent(ctx, tx, ResourceEvent{TenantID: tenantID, ActorURI: actor.URI, RequestID: actor.RequestID, Action: "organization_membership.deleted", ResourceType: "organization_membership", SubjectID: organizationID + ":" + memberID}); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `DELETE FROM organization_memberships WHERE tenant_id=$1 AND organization_id=$2 AND user_id=$3`, tenantID, organizationID, memberID)
		return err
	})
	if err != nil {
		return fmt.Errorf("delete organization membership: %w", err)
	}
	return nil
}
