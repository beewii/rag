package persistence

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// ResourceEvent is the persistence envelope for a context-owned audit fact.
// Key contains identifiers only; product resources supply Key and UpdatedAt.
// Built-in resources omit both and their publisher reads the version itself.
// Exactly one actor is required. The caller skips no-ops and supplies the same
// tenant transaction that mutated the resource; this function never commits.
type ResourceEvent struct {
	TenantID, ActorUserID, ActorURI, RequestID string
	Action, ResourceType, SubjectID            string
	Key                                        map[string]string
	UpdatedAt                                  time.Time
}

func RecordResourceEvent(ctx context.Context, tx pgx.Tx, event ResourceEvent) error {
	if (event.ActorUserID == "") == (event.ActorURI == "") {
		return fmt.Errorf("record resource event: exactly one actor is required")
	}
	if event.ActorURI != "" && event.RequestID == "" {
		return fmt.Errorf("record resource event: missing request ID")
	}
	actorColumn, actor := "actor_user_id", event.ActorUserID
	if event.ActorURI != "" {
		actorColumn, actor = "actor_uri", event.ActorURI
	}
	// Column names come only from the two literals above, never from input.
	query := `INSERT INTO tenancy_events (tenant_id,` + actorColumn + `,request_id,action,subject_type,subject_id`
	args := []any{event.TenantID, actor, event.RequestID, event.Action, event.ResourceType, event.SubjectID}
	if event.Key == nil {
		query += `) VALUES ($1,$2,COALESCE(NULLIF($3,''),replace(gen_random_uuid()::text,'-','')),$4,$5,$6)`
	} else {
		if event.UpdatedAt.IsZero() {
			return fmt.Errorf("record resource event: missing resource version")
		}
		query += `,resource_key,resource_etag) VALUES ($1,$2,COALESCE(NULLIF($3,''),replace(gen_random_uuid()::text,'-','')),$4,$5,$6,$7,$8)`
		args = append(args, event.Key, fmt.Sprintf(`W/"u-%d"`, event.UpdatedAt.UnixMicro()))
	}
	if _, err := tx.Exec(ctx, query, args...); err != nil {
		return fmt.Errorf("record resource event: %w", err)
	}
	return nil
}
