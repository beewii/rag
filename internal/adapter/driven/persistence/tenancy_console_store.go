package persistence

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/beewii/rag/internal/core/tenancy/domain"
)

// This file holds the tenant console's reads and mutations. Every mutation
// takes the lock, checks the invariant, writes the change, and appends the
// audit record inside one transaction, so a change can never exist without its
// record and the last-owner check can never lose a race.

const lifecycleStatusExpression = `CASE WHEN deleted_at IS NOT NULL THEN 'deleted' WHEN disabled_at IS NULL THEN 'active' ELSE 'suspended' END`

const statusExpression = `CASE WHEN disabled_at IS NULL THEN 'active' ELSE 'suspended' END`

func (s *TenancyStore) ResolveTenantOrganization(ctx context.Context, tenantID, slug string) (domain.Organization, error) {
	var item domain.Organization
	err := withTenantReadOnly(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
			SELECT id, tenant_id, slug, name, `+lifecycleStatusExpression+`
			FROM organizations WHERE tenant_id = $1 AND slug = $2`, tenantID, slug).
			Scan(&item.ID, &item.TenantID, &item.Slug, &item.Name, &item.Status)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Organization{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.Organization{}, fmt.Errorf("query tenant organization: %w", err)
	}
	return item, nil
}

func (s *TenancyStore) ListTenantOrganizations(ctx context.Context, tenantID string) ([]domain.Organization, error) {
	var result []domain.Organization
	err := withTenantReadOnly(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT id, tenant_id, slug, name, `+lifecycleStatusExpression+`
			FROM organizations WHERE tenant_id = $1 ORDER BY name, id`, tenantID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var item domain.Organization
			if err := rows.Scan(&item.ID, &item.TenantID, &item.Slug, &item.Name, &item.Status); err != nil {
				return err
			}
			result = append(result, item)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("query tenant organizations: %w", err)
	}
	return result, nil
}

func (s *TenancyStore) ListTenantAccounts(ctx context.Context, tenantID string) ([]domain.Account, error) {
	var result []domain.Account
	err := withTenantReadOnly(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT tenant_id, id, email, COALESCE(display_name, ''), tenant_role, `+lifecycleStatusExpression+`, first_login_at IS NOT NULL
			FROM users WHERE tenant_id = $1 ORDER BY email, id`, tenantID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var item domain.Account
			if err := rows.Scan(&item.TenantID, &item.UserID, &item.Email, &item.DisplayName, &item.TenantRole, &item.Status, &item.FirstLoginCompleted); err != nil {
				return err
			}
			result = append(result, item)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("query tenant accounts: %w", err)
	}
	return result, nil
}

func (s *TenancyStore) CreateAccount(ctx context.Context, actor domain.Actor, input domain.AccountCreation) (domain.Account, error) {
	var item domain.Account
	err := withTenant(ctx, s.pool, actor.TenantID, func(tx pgx.Tx) error {
		if err := lockTenantOwners(ctx, tx, actor.TenantID); err != nil {
			return err
		}
		if err := requireMemberCapacity(ctx, tx, actor.TenantID, ""); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `INSERT INTO users (tenant_id, email, tenant_role) VALUES ($1, $2, $3) RETURNING tenant_id, id, email, COALESCE(display_name, ''), tenant_role`, actor.TenantID, input.Email, input.TenantRole).
			Scan(&item.TenantID, &item.UserID, &item.Email, &item.DisplayName, &item.TenantRole); err != nil {
			return err
		}
		item.Status = domain.StatusActive
		if _, err := tx.Exec(ctx, `INSERT INTO access_email_outbox (message_type, tenant_id, user_id) VALUES ('access_email.send.v1', $1, $2)`, actor.TenantID, item.UserID); err != nil {
			return err
		}
		return recordEvent(ctx, tx, actor, domain.EventAccountCreated, domain.SubjectAccount, item.UserID)
	})
	if isUnique(err) {
		return domain.Account{}, domain.ErrConflict
	}
	if err != nil {
		return domain.Account{}, fmt.Errorf("insert tenant account: %w", err)
	}
	return item, nil
}

func (s *TenancyStore) ListOrganizationMembers(ctx context.Context, tenantID, organizationID string) ([]domain.OrganizationMember, error) {
	var result []domain.OrganizationMember
	err := withTenantReadOnly(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT m.tenant_id, m.organization_id, m.user_id, u.email, COALESCE(u.display_name, ''), m.role,
				CASE WHEN u.deleted_at IS NOT NULL THEN 'deleted' WHEN m.disabled_at IS NULL THEN 'active' ELSE 'suspended' END
			FROM organization_memberships m JOIN users u
			  ON u.tenant_id = m.tenant_id AND u.id = m.user_id
			WHERE m.tenant_id = $1 AND m.organization_id = $2
			ORDER BY u.email, m.user_id`, tenantID, organizationID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var item domain.OrganizationMember
			if err := rows.Scan(&item.TenantID, &item.OrganizationID, &item.UserID, &item.Email, &item.DisplayName, &item.Role, &item.Status); err != nil {
				return err
			}
			result = append(result, item)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("query organization members: %w", err)
	}
	return result, nil
}

func (s *TenancyStore) ListEvents(ctx context.Context, tenantID string, limit int) ([]domain.Event, error) {
	var result []domain.Event
	err := withTenantReadOnly(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT tenant_id, COALESCE(actor_user_id::text, ''), COALESCE(actor_uri, ''), request_id, action, subject_type, subject_id, occurred_at
			FROM tenancy_events WHERE tenant_id = $1
			ORDER BY occurred_at DESC, id DESC LIMIT $2`, tenantID, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var item domain.Event
			if err := rows.Scan(&item.TenantID, &item.ActorUserID, &item.ActorURI, &item.RequestID, &item.Action, &item.SubjectType, &item.SubjectID, &item.OccurredAt); err != nil {
				return err
			}
			result = append(result, item)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("query tenancy events: %w", err)
	}
	return result, nil
}

func (s *TenancyStore) CreateOrganization(ctx context.Context, actor domain.Actor, item domain.Organization) (domain.Organization, error) {
	err := withTenant(ctx, s.pool, actor.TenantID, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `
			INSERT INTO organizations (tenant_id, slug, name)
			VALUES ($1, $2, $3)
			RETURNING id, tenant_id, slug, name, `+statusExpression, actor.TenantID, item.Slug, item.Name).
			Scan(&item.ID, &item.TenantID, &item.Slug, &item.Name, &item.Status); err != nil {
			return err
		}
		return recordEvent(ctx, tx, actor, domain.EventOrganizationCreated, domain.SubjectOrganization, item.ID)
	})
	if isUnique(err) {
		return domain.Organization{}, domain.ErrConflict
	}
	if err != nil {
		return domain.Organization{}, fmt.Errorf("insert organization: %w", err)
	}
	return item, nil
}

func (s *TenancyStore) SetOrganizationStatus(ctx context.Context, actor domain.Actor, slug string, status domain.Status) (domain.Organization, error) {
	var item domain.Organization
	disabled := status == domain.StatusSuspended
	err := withTenant(ctx, s.pool, actor.TenantID, func(tx pgx.Tx) error {
		var currentlyDisabled bool
		if err := tx.QueryRow(ctx, `
			SELECT id, tenant_id, slug, name, disabled_at IS NOT NULL
			FROM organizations WHERE tenant_id = $1 AND slug = $2 FOR UPDATE`, actor.TenantID, slug).
			Scan(&item.ID, &item.TenantID, &item.Slug, &item.Name, &currentlyDisabled); err != nil {
			return err
		}
		if err := RequireLiveResource(ctx, tx, "organization", actor.TenantID, item.ID); err != nil {
			return err
		}
		item.Status = status
		if currentlyDisabled == disabled {
			return nil
		}
		if _, err := tx.Exec(ctx, `
			UPDATE organizations SET disabled_at = CASE WHEN $3 THEN now() END, updated_at = now()
			WHERE tenant_id = $1 AND id = $2`, actor.TenantID, item.ID, disabled); err != nil {
			return err
		}
		return recordEvent(ctx, tx, actor, domain.EventOrganizationStatusChanged, domain.SubjectOrganization, item.ID)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Organization{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.Organization{}, fmt.Errorf("update organization status: %w", err)
	}
	return item, nil
}

func (s *TenancyStore) SetOrganizationMembership(ctx context.Context, actor domain.Actor, change domain.MembershipChange) (domain.OrganizationMembership, error) {
	item := change.Membership
	disabled := item.Status == domain.StatusSuspended
	err := withTenant(ctx, s.pool, actor.TenantID, func(tx pgx.Tx) error {
		if err := RequireLiveResource(ctx, tx, "member", actor.TenantID, item.UserID); err != nil {
			return err
		}
		if err := RequireLiveResource(ctx, tx, "organization", actor.TenantID, item.OrganizationID); err != nil {
			return err
		}
		if err := lockOrganizationOwners(ctx, tx, item.TenantID, item.OrganizationID); err != nil {
			return err
		}

		var previousRole domain.OrganizationRole
		var previouslyDisabled bool
		existing := true
		switch err := tx.QueryRow(ctx, `
			SELECT role, disabled_at IS NOT NULL FROM organization_memberships
			WHERE tenant_id = $1 AND organization_id = $2 AND user_id = $3 FOR UPDATE`,
			item.TenantID, item.OrganizationID, item.UserID).Scan(&previousRole, &previouslyDisabled); {
		case errors.Is(err, pgx.ErrNoRows):
			existing = false
		case err != nil:
			return err
		}
		// The stored role is re-read here rather than trusted from the request,
		// so demoting an owner is refused even when the role changed after the
		// service made its decision.
		if !change.ManageOwners && (item.Role == domain.OrganizationRoleOwner || (existing && previousRole == domain.OrganizationRoleOwner)) {
			return domain.ErrForbidden
		}
		losingOwner := existing && previousRole == domain.OrganizationRoleOwner && !previouslyDisabled &&
			(item.Role != domain.OrganizationRoleOwner || disabled)
		if losingOwner {
			if err := requireAnotherOrganizationOwner(ctx, tx, item.TenantID, item.OrganizationID, item.UserID); err != nil {
				return err
			}
		}
		if err := tx.QueryRow(ctx, `
			INSERT INTO organization_memberships (tenant_id, organization_id, user_id, role, disabled_at)
			VALUES ($1, $2, $3, $4, CASE WHEN $5 THEN now() END)
			ON CONFLICT (tenant_id, organization_id, user_id) DO UPDATE SET
				role = EXCLUDED.role,
				disabled_at = CASE WHEN $5 THEN COALESCE(organization_memberships.disabled_at, now()) ELSE NULL END,
				updated_at = CASE WHEN organization_memberships.role IS DISTINCT FROM EXCLUDED.role
					OR (organization_memberships.disabled_at IS NOT NULL) IS DISTINCT FROM $5
					THEN now() ELSE organization_memberships.updated_at END
			RETURNING tenant_id, organization_id, user_id, role, `+statusExpression,
			item.TenantID, item.OrganizationID, item.UserID, item.Role, disabled).
			Scan(&item.TenantID, &item.OrganizationID, &item.UserID, &item.Role, &item.Status); err != nil {
			return err
		}
		subjectID := item.OrganizationID + ":" + item.UserID
		if !existing {
			return recordEvent(ctx, tx, actor, domain.EventMembershipGranted, domain.SubjectOrganizationMembership, subjectID)
		}
		// A change to both the role and the status is two facts, so it produces
		// two records rather than one that hides half of what happened.
		if previousRole != item.Role {
			if err := recordEvent(ctx, tx, actor, domain.EventMembershipRoleChanged, domain.SubjectOrganizationMembership, subjectID); err != nil {
				return err
			}
		}
		if previouslyDisabled != disabled {
			return recordEvent(ctx, tx, actor, domain.EventMembershipStatusChanged, domain.SubjectOrganizationMembership, subjectID)
		}
		return nil
	})
	if isForeignKey(err) {
		return domain.OrganizationMembership{}, domain.ErrNotFound
	}
	if errors.Is(err, domain.ErrForbidden) || errors.Is(err, domain.ErrLastOwner) {
		return domain.OrganizationMembership{}, err
	}
	if err != nil {
		return domain.OrganizationMembership{}, fmt.Errorf("upsert organization membership: %w", err)
	}
	return item, nil
}

func (s *TenancyStore) SetAccountStatus(ctx context.Context, actor domain.Actor, userID string, status domain.Status) (domain.Account, error) {
	var account domain.Account
	disabled := status == domain.StatusSuspended
	err := withTenant(ctx, s.pool, actor.TenantID, func(tx pgx.Tx) error {
		if err := RequireLiveResource(ctx, tx, "member", actor.TenantID, userID); err != nil {
			return err
		}
		if err := lockTenantOwners(ctx, tx, actor.TenantID); err != nil {
			return err
		}

		var currentlyDisabled bool
		if err := tx.QueryRow(ctx, `
			SELECT tenant_id, id, email, COALESCE(display_name, ''), tenant_role, disabled_at IS NOT NULL
			FROM users WHERE tenant_id = $1 AND id = $2 FOR UPDATE`, actor.TenantID, userID).
			Scan(&account.TenantID, &account.UserID, &account.Email, &account.DisplayName, &account.TenantRole, &currentlyDisabled); err != nil {
			return err
		}
		account.Status = status
		if currentlyDisabled == disabled {
			return nil
		}
		if disabled && account.TenantRole == domain.TenantRoleOwner {
			if err := requireAnotherTenantOwner(ctx, tx, actor.TenantID, userID); err != nil {
				return err
			}
		}
		if !disabled {
			if err := requireMemberCapacity(ctx, tx, actor.TenantID, userID); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `
			UPDATE users SET disabled_at = CASE WHEN $3 THEN now() END, updated_at = now()
			WHERE tenant_id = $1 AND id = $2`, actor.TenantID, userID, disabled); err != nil {
			return err
		}
		return recordEvent(ctx, tx, actor, domain.EventAccountStatusChanged, domain.SubjectAccount, userID)
	})
	return finishAccountMutation(account, err, "update account status")
}

func (s *TenancyStore) SetAccountTenantRole(ctx context.Context, actor domain.Actor, userID string, role domain.TenantRole) (domain.Account, error) {
	var account domain.Account
	err := withTenant(ctx, s.pool, actor.TenantID, func(tx pgx.Tx) error {
		if err := RequireLiveResource(ctx, tx, "member", actor.TenantID, userID); err != nil {
			return err
		}
		if err := lockTenantOwners(ctx, tx, actor.TenantID); err != nil {
			return err
		}

		var previousRole domain.TenantRole
		var currentlyDisabled bool
		if err := tx.QueryRow(ctx, `
			SELECT tenant_id, id, email, COALESCE(display_name, ''), tenant_role, disabled_at IS NOT NULL
			FROM users WHERE tenant_id = $1 AND id = $2 FOR UPDATE`, actor.TenantID, userID).
			Scan(&account.TenantID, &account.UserID, &account.Email, &account.DisplayName, &previousRole, &currentlyDisabled); err != nil {
			return err
		}
		account.TenantRole = role
		account.Status = domain.StatusActive
		if currentlyDisabled {
			account.Status = domain.StatusSuspended
		}
		if previousRole == role {
			return nil
		}
		if previousRole == domain.TenantRoleOwner && !currentlyDisabled {
			if err := requireAnotherTenantOwner(ctx, tx, actor.TenantID, userID); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `
			UPDATE users SET tenant_role = $3, updated_at = now()
			WHERE tenant_id = $1 AND id = $2`, actor.TenantID, userID, role); err != nil {
			return err
		}
		return recordEvent(ctx, tx, actor, domain.EventAccountTenantRoleChanged, domain.SubjectAccount, userID)
	})
	return finishAccountMutation(account, err, "update account tenant role")
}

func finishAccountMutation(account domain.Account, err error, operation string) (domain.Account, error) {
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Account{}, domain.ErrNotFound
	}
	if errors.Is(err, domain.ErrLastOwner) {
		return domain.Account{}, err
	}
	if err != nil {
		return domain.Account{}, fmt.Errorf("%s: %w", operation, err)
	}
	return account, nil
}

func recordEvent(ctx context.Context, tx pgx.Tx, actor domain.Actor, action domain.EventAction, subject domain.EventSubject, subjectID string) error {
	return RecordResourceEvent(ctx, tx, ResourceEvent{TenantID: actor.TenantID, ActorUserID: actor.UserID, RequestID: actor.RequestID,
		Action: string(action), ResourceType: string(subject), SubjectID: subjectID})
}
