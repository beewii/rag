package persistence

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/kvitrvn/go-saas/internal/core/tenancy/domain"
)

func recordProvisioningEvent(ctx context.Context, tx pgx.Tx, tenantID string, actor domain.ProvisioningActor, subject domain.EventSubject, subjectID string, created, changed bool) error {
	if !created && !changed {
		return nil
	}
	action := string(subject) + ".updated"
	if created {
		action = string(subject) + ".created"
	}
	return RecordResourceEvent(ctx, tx, ResourceEvent{TenantID: tenantID, ActorURI: actor.URI, RequestID: actor.RequestID,
		Action: action, ResourceType: string(subject), SubjectID: subjectID})
}
