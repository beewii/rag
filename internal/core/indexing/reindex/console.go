package reindex

import (
	"context"
	"errors"
	"fmt"
	"regexp"

	"github.com/beewii/rag/internal/core/indexing/domain"
)

var (
	// ErrInvalidRequest: a failure listing asked with a malformed cursor or
	// limit.
	ErrInvalidRequest = errors.New("invalid indexing listing request")
	// ErrStaleCursor: the document a failure page started after left the
	// failures.
	ErrStaleCursor = errors.New("indexing listing cursor is stale")
)

// MaxFailurePage bounds the failed documents one page lists.
const MaxFailurePage = 100

var entryID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// Failure is a document whose task failed for good under a current profile
// of its organization, with its classified reason, never a provider
// message.
type Failure struct {
	EntryID, SourceID string
	Name, Path        string
	Storage           int
	Reason            string
}

// FailureRequest asks for the failures after the document After, by path.
type FailureRequest struct {
	After string
	Limit int
}

// FailurePage is one page of failures; Next is the cursor of the next page,
// empty on the last one.
type FailurePage struct {
	Failures []Failure
	Next     string
}

// ConsoleStore is what the Indexing screen reads and writes.
type ConsoleStore interface {
	Progress(ctx context.Context, scope domain.Scope) (Progress, error)
	// Failures lists the failed tasks of the served and the built profile,
	// by path then entry. A cursor whose document is no longer a failure is
	// ErrStaleCursor.
	Failures(ctx context.Context, scope domain.Scope, request FailureRequest) (FailurePage, error)
	// Retry makes pending again, with fresh attempts, every failed task of
	// the served and the built profile, and nothing else.
	Retry(ctx context.Context, scope domain.Scope) error
	Reindex(ctx context.Context, scope domain.Scope, sourceID string) error
}

// Snapshot is the indexing of an organization as the screen shows it: its
// progress and the identifiers of its profiles, empty for a profile the
// binary does not define.
type Snapshot struct {
	Progress
	ServingProfile, BuildingProfile string
}

// Busy reports work pending or in progress under either profile, or a build
// not switched yet: the reconciliation switches it, or queues its source
// outages again, after its last task ends.
func (s Snapshot) Busy() bool {
	return s.State.Building != 0 || s.Serving.Pending+s.Serving.Indexing+s.Building.Pending+s.Building.Indexing > 0
}

// Empty reports an organization with no task at all.
func (s Snapshot) Empty() bool {
	return s.Serving == (Counts{}) && s.Building == (Counts{}) && s.State.Building == 0
}

// Console serves the Indexing screen. It checks no permission: its caller
// proves manage_sources first.
type Console struct {
	store    ConsoleStore
	profiles map[int]string
}

func NewConsole(store ConsoleStore, profiles []domain.Profile) (*Console, error) {
	if store == nil {
		return nil, errors.New("the indexing console needs a store")
	}
	c := &Console{store: store, profiles: map[int]string{}}
	for _, profile := range profiles {
		c.profiles[profile.Storage] = profile.ID()
	}
	return c, nil
}

func (c *Console) Snapshot(ctx context.Context, scope domain.Scope) (Snapshot, error) {
	progress, err := c.store.Progress(ctx, scope)
	if err != nil {
		return Snapshot{}, fmt.Errorf("read indexing progress: %w", err)
	}
	return Snapshot{Progress: progress, ServingProfile: c.profiles[progress.State.Serving], BuildingProfile: c.profiles[progress.State.Building]}, nil
}

// Profile names a storage number with its profile identifier, empty when
// the binary does not define it.
func (c *Console) Profile(storage int) string { return c.profiles[storage] }

func (c *Console) Failures(ctx context.Context, scope domain.Scope, request FailureRequest) (FailurePage, error) {
	if request.Limit < 1 || request.Limit > MaxFailurePage || (request.After != "" && !entryID.MatchString(request.After)) {
		return FailurePage{}, ErrInvalidRequest
	}
	page, err := c.store.Failures(ctx, scope, request)
	if err != nil {
		return FailurePage{}, fmt.Errorf("list indexing failures: %w", err)
	}
	return page, nil
}

func (c *Console) Retry(ctx context.Context, scope domain.Scope) error {
	if err := c.store.Retry(ctx, scope); err != nil {
		return fmt.Errorf("retry indexing failures: %w", err)
	}
	return nil
}

// Reindex queues every document of the organization again under the profile
// it serves.
func (c *Console) Reindex(ctx context.Context, scope domain.Scope) error {
	if err := c.store.Reindex(ctx, scope, ""); err != nil {
		return fmt.Errorf("reindex organization: %w", err)
	}
	return nil
}
