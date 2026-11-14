package reindex

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/beewii/rag/internal/core/indexing/domain"
	"github.com/beewii/rag/internal/core/indexing/port/driven"
)

// ErrUnknownProfile: an organization serves a profile this binary does not
// use.
var ErrUnknownProfile = errors.New("organization serves an unknown indexing profile")

// State is the profile an organization serves, and the one being built for
// it, 0 when none: storage numbers.
type State struct {
	Serving, Building int
}

// Organization is the indexing state of one organization.
type Organization struct {
	Scope domain.Scope
	State State
}

// Counts are the tasks of one profile by state; Indexing counts the pending
// tasks under a live lease, which Pending leaves out.
type Counts struct {
	Pending, Indexing, Indexed, Failed int
}

// Progress is the indexing of one organization: its state, and the tasks of
// the served profile and of the profile being built.
type Progress struct {
	State    State
	Serving  Counts
	Building Counts
}

// Store persists the indexing state of organizations. Every write runs under
// the tenant of the organization with the write barrier, its state row
// locked first.
type Store interface {
	// SetTarget records the target profile of the deployment, which a new
	// organization serves from the start.
	SetTarget(ctx context.Context, storage int) error
	// Organizations lists the indexing state of every organization that has
	// one.
	Organizations(ctx context.Context) ([]Organization, error)
	// Start builds the profile for the organization: it records it as
	// building, replacing and cancelling another build, and queues the task
	// of every catalog entry under it, at reindex priority. It refuses the
	// served profile.
	Start(ctx context.Context, scope domain.Scope, storage int) error
	// Cancel ends the build of the organization: its tasks are deleted, and
	// what it wrote stays in the index of its profile.
	Cancel(ctx context.Context, scope domain.Scope) error
	// Requeue makes pending again, with fresh attempts, the build tasks that
	// failed because their source did not answer, older than after, of a
	// source still enabled.
	Requeue(ctx context.Context, scope domain.Scope, after time.Duration) error
	// Switch makes the organization serve the profile it builds, once every
	// build task of an enabled source is final at the current revision of
	// its entry: it records the content state of each entry from the new
	// profile and deletes the tasks of the old one, in one transaction. It
	// reports false, changing nothing, while the build is not complete.
	Switch(ctx context.Context, scope domain.Scope) (bool, error)
	// Serving returns the profile the organization serves.
	Serving(ctx context.Context, scope domain.Scope) (int, error)
	// Progress counts the tasks of the organization.
	Progress(ctx context.Context, scope domain.Scope) (Progress, error)
	// Reindex queues again, at reindex priority and with fresh attempts,
	// the task of every entry of the organization, or of one of its sources
	// when sourceID is set, under the served profile.
	Reindex(ctx context.Context, scope domain.Scope, sourceID string) error
}

// Service follows the target profile: it starts, cancels and completes the
// builds of every organization, and searches the profile each one serves.
type Service struct {
	store      Store
	index      driven.Index
	profiles   map[int]domain.Profile
	target     domain.Profile
	maxBackoff time.Duration
	logger     *slog.Logger
}

// NewService builds the service for the profiles in use, among which the
// target. maxBackoff is how long a build task whose source did not answer
// waits before it is queued again.
func NewService(store Store, index driven.Index, profiles []domain.Profile, target domain.Profile, maxBackoff time.Duration, logger *slog.Logger) (*Service, error) {
	if store == nil || index == nil || maxBackoff <= 0 {
		return nil, errors.New("reindexing needs a store, an index and a positive backoff")
	}
	s := &Service{store: store, index: index, profiles: map[int]domain.Profile{}, target: target, maxBackoff: maxBackoff, logger: logger}
	for _, profile := range profiles {
		s.profiles[profile.Storage] = profile
	}
	if _, ok := s.profiles[target.Storage]; !ok {
		return nil, errors.New("reindexing needs its target among the profiles in use")
	}
	if s.logger == nil {
		s.logger = slog.Default()
	}
	return s, nil
}

// Run reconciles every interval until ctx ends.
func (s *Service) Run(ctx context.Context, interval time.Duration) error {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if err := s.Reconcile(ctx); err != nil && ctx.Err() == nil {
			s.logger.ErrorContext(ctx, "indexing profiles not reconciled", "error", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

// Reconcile brings every organization towards the target: a build starts
// when it serves another profile, is cancelled when it serves the target
// again, and completes with a switch once every build task is final. A
// failure for one organization does not stop the others.
func (s *Service) Reconcile(ctx context.Context) error {
	if err := s.store.SetTarget(ctx, s.target.Storage); err != nil {
		return err
	}
	organizations, err := s.store.Organizations(ctx)
	if err != nil {
		return err
	}
	var failed []error
	for _, organization := range organizations {
		if err := s.reconcile(ctx, organization); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			failed = append(failed, fmt.Errorf("organization %s: %w", organization.Scope.OrganizationID(), err))
		}
	}
	return errors.Join(failed...)
}

func (s *Service) reconcile(ctx context.Context, organization Organization) error {
	scope, state, target := organization.Scope, organization.State, s.target.Storage
	log := s.logger.With("tenant_id", scope.TenantID(), "organization_id", scope.OrganizationID())
	switch {
	case state.Serving == target && state.Building == 0:
		return nil
	case state.Serving == target:
		if err := s.store.Cancel(ctx, scope); err != nil {
			return err
		}
		log.InfoContext(ctx, "index build cancelled", "storage", state.Building)
		return nil
	case state.Building != target:
		if err := s.store.Start(ctx, scope, target); err != nil {
			return err
		}
		log.InfoContext(ctx, "index build started", "profile", s.target.ID(), "replaced", state.Building)
		return nil
	}
	if err := s.store.Requeue(ctx, scope, s.maxBackoff); err != nil {
		return err
	}
	switched, err := s.store.Switch(ctx, scope)
	if err != nil {
		return err
	}
	if switched {
		log.InfoContext(ctx, "index profile switched", "profile", s.target.ID(), "previous", state.Serving)
	}
	return nil
}

// Search searches the profile the organization serves, and that profile
// only.
func (s *Service) Search(ctx context.Context, scope domain.Scope, query string, limit int) ([]domain.SearchResult, error) {
	storage, err := s.store.Serving(ctx, scope)
	if err != nil {
		return nil, err
	}
	profile, ok := s.profiles[storage]
	if !ok {
		return nil, fmt.Errorf("%w: storage %d", ErrUnknownProfile, storage)
	}
	return s.index.Search(ctx, scope, profile, query, limit)
}

// Progress counts the tasks of an organization.
func (s *Service) Progress(ctx context.Context, scope domain.Scope) (Progress, error) {
	return s.store.Progress(ctx, scope)
}

// Reindex queues again every document of an organization, or of one of its
// sources, under the profile it serves: their passages are replaced document
// by document.
func (s *Service) Reindex(ctx context.Context, scope domain.Scope, sourceID string) error {
	return s.store.Reindex(ctx, scope, sourceID)
}
