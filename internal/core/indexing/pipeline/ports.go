package pipeline

import (
	"context"
	"time"

	"github.com/beewii/rag/internal/core/indexing/domain"
)

// Store persists the indexing tasks. Every write of a task checks its lease
// and its revision, and fails with ErrLeaseLost, committing nothing, once
// either moved.
type Store interface {
	// Claim leases for lease a due pending task under one of the storage
	// numbers, skipping the tenants that already hold tenantLimit unexpired
	// leases. Nothing due is ErrNothingDue.
	Claim(ctx context.Context, storages []int, lease time.Duration, tenantLimit int) (Task, error)
	// Begin checks, under the tenant, that the task is still leased at the
	// current revision of its entry, and that its source is enabled and its
	// owners live and active: ErrLeaseLost, ErrInactive, ErrGone, or
	// domain.ErrOwnerDeleted otherwise. The worker calls it before each stage
	// that reads, sends or writes content.
	Begin(ctx context.Context, task Task) error
	// Renew extends the lease.
	Renew(ctx context.Context, task Task) error
	// Complete records the task indexed with its passage count and releases
	// the lease. For the serving profile it also records the content state
	// of the entry unchanged.
	Complete(ctx context.Context, task Task, passages int, serving bool) error
	// Fail records a failure with its reason and counts an attempt. A final
	// one fails the task, and for the serving profile the content state of
	// the entry; otherwise the task is due again after delay.
	Fail(ctx context.Context, task Task, reason Reason, final bool, delay time.Duration, serving bool) error
	// Release gives the lease back, the task due after delay, without
	// counting an attempt.
	Release(ctx context.Context, task Task, delay time.Duration) error
}

// Extractor obtains the text of one revision of a catalog entry, and records
// the extraction outcome on the entry. A failure of the document is a
// DocumentError; a revision changed since is ErrStale, an entry or a source
// gone ErrGone; any other error is a failure of the deployment.
type Extractor interface {
	Extract(ctx context.Context, scope domain.Scope, sourceID, entryID string, revision int64) (Text, error)
}
