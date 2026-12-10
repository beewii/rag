package synchronization

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/beewii/rag/internal/core/sources/catalog"
	"github.com/beewii/rag/internal/core/sources/domain"
)

// ErrInvalidRequest reports a page request that breaks a rule of this
// package. Its message never quotes a value.
var ErrInvalidRequest = errors.New("invalid synchronization request")

// RunState is where a run stands: running until it ends succeeded, failed or
// cancelled.
type RunState string

const (
	RunRunning   RunState = "running"
	RunSucceeded RunState = "succeeded"
	RunFailed    RunState = "failed"
	RunCancelled RunState = "cancelled"
)

// RunStates lists every state, in a stable order.
func RunStates() []RunState { return []RunState{RunRunning, RunSucceeded, RunFailed, RunCancelled} }

// RunRecord is a run as the Sync runs screen shows it: identifiers, trigger,
// state, times, counters and a classified reason, never its cursor.
type RunRecord struct {
	ID          string
	SourceID    string
	Trigger     Trigger
	Mode        Mode
	State       RunState
	Reason      Reason
	Counters    Counters
	StartedAt   time.Time
	HeartbeatAt time.Time
	// EndedAt is zero while the run is in progress.
	EndedAt time.Time
}

// Duration is how long the run lasted, or has lasted until its last
// heartbeat while it is in progress.
func (r RunRecord) Duration() time.Duration {
	if r.EndedAt.IsZero() {
		return r.HeartbeatAt.Sub(r.StartedAt)
	}
	return r.EndedAt.Sub(r.StartedAt)
}

// MaxRunPageLength bounds one page of run history.
const MaxRunPageLength = 100

// RunListRequest asks for one page of the runs of a source, the latest first.
type RunListRequest struct {
	// After is the UUID of the last run of the previous page; empty starts
	// with the latest run.
	After string
	Limit int
}

func (r RunListRequest) Validate() error {
	if r.Limit < 1 || r.Limit > MaxRunPageLength {
		return fmt.Errorf("%w: the limit must be between 1 and %d", ErrInvalidRequest, MaxRunPageLength)
	}
	if r.After != "" && domain.ValidateID(r.After) != nil {
		return fmt.Errorf("%w: the cursor is not a canonical UUID", ErrInvalidRequest)
	}
	return nil
}

// RunPage is one page of run history. An empty Next ends it.
type RunPage struct {
	Runs []RunRecord
	Next string
}

// Runs reads the run history of a source. A source that is absent or of
// another scope is domain.ErrNotFound, and so is an unknown run. A cursor
// whose run left the history is catalog.ErrStaleCursor.
type Runs interface {
	ListRuns(ctx context.Context, scope domain.Scope, sourceID string, request RunListRequest) (RunPage, error)
	Run(ctx context.Context, scope domain.Scope, sourceID, runID string) (RunRecord, error)
}

// CatalogReader lists the catalog of a source.
type CatalogReader interface {
	List(ctx context.Context, scope domain.Scope, sourceID string, request catalog.ListRequest) (catalog.Page, error)
}

// Console serves the Source catalog and Sync runs screens. It checks no
// permission: the driving adapter proves manage_sources first.
type Console struct {
	catalog  CatalogReader
	runs     Runs
	triggers Triggers
}

func NewConsole(catalog CatalogReader, runs Runs, triggers Triggers) (*Console, error) {
	if catalog == nil || runs == nil || triggers == nil {
		return nil, errors.New("the synchronization console needs a catalog, runs and triggers")
	}
	return &Console{catalog: catalog, runs: runs, triggers: triggers}, nil
}

func validateSource(scope domain.Scope, sourceID string) error {
	if err := scope.Validate(); err != nil {
		return err
	}
	return domain.ValidateID(sourceID)
}

// Catalog returns one page of the catalog of a source.
func (c *Console) Catalog(ctx context.Context, scope domain.Scope, sourceID string, request catalog.ListRequest) (catalog.Page, error) {
	if err := validateSource(scope, sourceID); err != nil {
		return catalog.Page{}, err
	}
	if err := request.Validate(); err != nil {
		return catalog.Page{}, err
	}
	page, err := c.catalog.List(ctx, scope, sourceID, request)
	if err != nil {
		return catalog.Page{}, fmt.Errorf("list catalog: %w", err)
	}
	return page, nil
}

// History returns one page of the runs of a source, the latest first.
func (c *Console) History(ctx context.Context, scope domain.Scope, sourceID string, request RunListRequest) (RunPage, error) {
	if err := validateSource(scope, sourceID); err != nil {
		return RunPage{}, err
	}
	if err := request.Validate(); err != nil {
		return RunPage{}, err
	}
	page, err := c.runs.ListRuns(ctx, scope, sourceID, request)
	if err != nil {
		return RunPage{}, fmt.Errorf("list synchronization runs: %w", err)
	}
	return page, nil
}

// Run returns one run of a source.
func (c *Console) Run(ctx context.Context, scope domain.Scope, sourceID, runID string) (RunRecord, error) {
	if err := validateSource(scope, sourceID); err != nil {
		return RunRecord{}, err
	}
	if domain.ValidateID(runID) != nil {
		return RunRecord{}, domain.ErrNotFound
	}
	run, err := c.runs.Run(ctx, scope, sourceID, runID)
	if err != nil {
		return RunRecord{}, fmt.Errorf("read synchronization run: %w", err)
	}
	return run, nil
}

// Synchronize makes a source due at once; see RequestRun.
func (c *Console) Synchronize(ctx context.Context, scope domain.Scope, sourceID string) error {
	return RequestRun(ctx, c.triggers, scope, sourceID)
}
