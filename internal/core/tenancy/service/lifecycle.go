package service

import (
	"context"
	"errors"
	"regexp"
	"time"

	"github.com/kvitrvn/go-saas/internal/core/tenancy/domain"
)

// Deletion describes an immutable removal request and its export acknowledgement.
// The timestamp is also the resource version used to confirm the frozen export.
type Deletion struct {
	ResourceType, TenantID, ResourceID string
	DeletedAt, PurgeAfter              time.Time
	ExportSHA256                       string
	ConfirmedAt                        *time.Time
}

type LifecycleStore interface {
	ReadDeletion(context.Context, string, string, string) (Deletion, error)
	ScheduleDeletion(context.Context, domain.ProvisioningActor, string, string, string, *domain.WriteCondition, time.Duration) (Deletion, error)
	ConfirmExport(context.Context, domain.ProvisioningActor, string, string, string, *domain.WriteCondition, string) (Deletion, error)
}

type Lifecycle struct {
	store     LifecycleStore
	retention time.Duration
}

func NewLifecycle(store LifecycleStore, retention time.Duration) *Lifecycle {
	return &Lifecycle{store: store, retention: retention}
}

func validateDeletion(kind, tenant, id string) error {
	if kind != "tenant" && kind != "organization" && kind != "member" {
		return &domain.ValidationError{Field: "resource_type", Message: "unsupported lifecycle resource"}
	}
	if _, err := domain.NormalizeID("tenant_id", tenant); err != nil {
		return err
	}
	if _, err := domain.NormalizeID("resource_id", id); err != nil {
		return err
	}
	if kind == "tenant" && tenant != id {
		return &domain.ValidationError{Field: "resource_id", Message: "must identify the tenant"}
	}
	return nil
}
func (s *Lifecycle) ReadDeletion(ctx context.Context, kind, tenant, id string) (Deletion, error) {
	if err := validateDeletion(kind, tenant, id); err != nil {
		return Deletion{}, err
	}
	return s.store.ReadDeletion(ctx, kind, tenant, id)
}
func (s *Lifecycle) ScheduleDeletion(ctx context.Context, actor domain.ProvisioningActor, kind, tenant, id string, condition *domain.WriteCondition) (Deletion, error) {
	if err := actor.Validate(); err != nil {
		return Deletion{}, err
	}
	if err := validateDeletion(kind, tenant, id); err != nil {
		return Deletion{}, err
	}
	if s.retention < time.Second || s.retention > 3650*24*time.Hour {
		return Deletion{}, errors.New("invalid deletion retention")
	}
	return s.store.ScheduleDeletion(ctx, actor, kind, tenant, id, condition, s.retention)
}

var exportDigest = regexp.MustCompile(`^[0-9a-f]{64}$`)

func (s *Lifecycle) ConfirmExport(ctx context.Context, actor domain.ProvisioningActor, kind, tenant, id string, condition *domain.WriteCondition, digest string) (Deletion, error) {
	if err := actor.Validate(); err != nil {
		return Deletion{}, err
	}
	if err := validateDeletion(kind, tenant, id); err != nil {
		return Deletion{}, err
	}
	if condition == nil || condition.Any || len(condition.UpdatedAtMicros) == 0 {
		return Deletion{}, domain.ErrPreconditionFailed
	}
	if !exportDigest.MatchString(digest) {
		return Deletion{}, &domain.ValidationError{Field: "export_sha256", Message: "must be a lowercase SHA-256 digest"}
	}
	return s.store.ConfirmExport(ctx, actor, kind, tenant, id, condition, digest)
}
