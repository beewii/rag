package reindex

import (
	"context"
	"errors"
	"testing"

	"github.com/beewii/rag/internal/core/indexing/domain"
)

type consoleStore struct {
	progress Progress
	err      error
	calls    []string
	request  FailureRequest
}

func (s *consoleStore) Progress(context.Context, domain.Scope) (Progress, error) {
	return s.progress, s.err
}
func (s *consoleStore) Failures(_ context.Context, _ domain.Scope, request FailureRequest) (FailurePage, error) {
	s.calls, s.request = append(s.calls, "failures"), request
	return FailurePage{}, s.err
}
func (s *consoleStore) Retry(context.Context, domain.Scope) error {
	s.calls = append(s.calls, "retry")
	return s.err
}
func (s *consoleStore) Reindex(_ context.Context, _ domain.Scope, sourceID string) error {
	s.calls = append(s.calls, "reindex"+sourceID)
	return s.err
}

func TestConsoleSnapshotNamesItsProfiles(t *testing.T) {
	store := &consoleStore{progress: Progress{State: State{Serving: 1, Building: 9}, Building: Counts{Pending: 2}}}
	console, err := NewConsole(store, []domain.Profile{profile(1)})
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := console.Snapshot(context.Background(), scope(t, "a1111111-2222-4333-8444-555555555555"))
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.ServingProfile != "p1-v1" || snapshot.BuildingProfile != "" || !snapshot.Busy() || snapshot.Empty() {
		t.Fatalf("snapshot = %+v", snapshot)
	}
	finished := Snapshot{Progress: Progress{State: State{Serving: 1, Building: 2}, Building: Counts{Indexed: 3}}}
	if !finished.Busy() {
		t.Fatal("a build whose tasks all ended is busy until its switch")
	}
	if (Snapshot{}).Busy() || !(Snapshot{}).Empty() {
		t.Fatal("an organization with no task is idle and empty")
	}
	store.err = errors.New("store unavailable")
	if _, err := console.Snapshot(context.Background(), scope(t, "a1111111-2222-4333-8444-555555555555")); !errors.Is(err, store.err) {
		t.Fatalf("error = %v, want the store error wrapped", err)
	}
}

func TestConsoleChecksItsRequestsAndKeepsRetryApartFromReindex(t *testing.T) {
	store := &consoleStore{}
	console, _ := NewConsole(store, nil)
	target := scope(t, "a1111111-2222-4333-8444-555555555555")
	for _, request := range []FailureRequest{{Limit: 0}, {Limit: MaxFailurePage + 1}, {Limit: 10, After: "not-an-id"}} {
		if _, err := console.Failures(context.Background(), target, request); !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("request %+v = %v, want ErrInvalidRequest", request, err)
		}
	}
	if _, err := console.Failures(context.Background(), target, FailureRequest{Limit: 10, After: "a1111111-2222-4333-8444-555555555555"}); err != nil {
		t.Fatal(err)
	}
	if err := console.Retry(context.Background(), target); err != nil {
		t.Fatal(err)
	}
	if err := console.Reindex(context.Background(), target); err != nil {
		t.Fatal(err)
	}
	if got := len(store.calls); got != 3 || store.calls[0] != "failures" || store.calls[1] != "retry" || store.calls[2] != "reindex" {
		t.Fatalf("calls = %v", store.calls)
	}
}
