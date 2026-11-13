package synchronization

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/beewii/rag/internal/core/sources/catalog"
	"github.com/beewii/rag/internal/core/sources/domain"
)

type fakeReads struct {
	calls int
	err   error
}

func (f *fakeReads) List(context.Context, domain.Scope, string, catalog.ListRequest) (catalog.Page, error) {
	f.calls++
	return catalog.Page{}, f.err
}

func (f *fakeReads) ListRuns(context.Context, domain.Scope, string, RunListRequest) (RunPage, error) {
	f.calls++
	return RunPage{}, f.err
}

func (f *fakeReads) Run(context.Context, domain.Scope, string, string) (RunRecord, error) {
	f.calls++
	return RunRecord{}, f.err
}

func TestConsoleValidatesBeforeReading(t *testing.T) {
	reads, triggers := &fakeReads{}, &fakeTriggers{}
	console, err := NewConsole(reads, reads, triggers)
	if err != nil {
		t.Fatal(err)
	}
	scope, _ := domain.NewScope(testTenant, testOrg)
	ctx := t.Context()
	refused := []error{
		func() error {
			_, err := console.Catalog(ctx, domain.Scope{}, testSource, catalog.ListRequest{Limit: 10})
			return err
		}(),
		func() error { _, err := console.Catalog(ctx, scope, "bad", catalog.ListRequest{Limit: 10}); return err }(),
		func() error {
			_, err := console.Catalog(ctx, scope, testSource, catalog.ListRequest{Limit: 0})
			return err
		}(),
		func() error {
			_, err := console.History(ctx, scope, testSource, RunListRequest{Limit: MaxRunPageLength + 1})
			return err
		}(),
		func() error {
			_, err := console.History(ctx, scope, testSource, RunListRequest{Limit: 10, After: "not-a-uuid"})
			return err
		}(),
		func() error { _, err := console.Run(ctx, scope, testSource, "not-a-uuid"); return err }(),
		console.Synchronize(ctx, scope, "bad"),
	}
	for i, err := range refused {
		if err == nil {
			t.Errorf("request %d accepted", i)
		}
	}
	if _, err := console.Run(ctx, scope, testSource, "not-a-uuid"); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("unknown run = %v, want not found", err)
	}
	if reads.calls != 0 || triggers.calls != 0 {
		t.Fatalf("invalid requests reached the store: %d reads, %d triggers", reads.calls, triggers.calls)
	}
	if _, err := console.History(ctx, scope, testSource, RunListRequest{Limit: 25, After: testRun}); err != nil {
		t.Fatal(err)
	}
	reads.err = catalog.ErrStaleCursor
	if _, err := console.Catalog(ctx, scope, testSource, catalog.ListRequest{Limit: 50}); !errors.Is(err, catalog.ErrStaleCursor) {
		t.Fatalf("stale cursor = %v", err)
	}
	if err := console.Synchronize(ctx, scope, testSource); err != nil || triggers.calls != 1 {
		t.Fatalf("synchronize = %v, %d triggers", err, triggers.calls)
	}
}

func TestRunDurationCountsToTheLastHeartbeatWhileRunning(t *testing.T) {
	start := time.Date(2026, 11, 13, 8, 0, 0, 0, time.UTC)
	running := RunRecord{State: RunRunning, StartedAt: start, HeartbeatAt: start.Add(90 * time.Second)}
	if running.Duration() != 90*time.Second {
		t.Fatalf("running duration = %v", running.Duration())
	}
	ended := RunRecord{State: RunSucceeded, StartedAt: start, HeartbeatAt: start.Add(time.Minute), EndedAt: start.Add(2 * time.Minute)}
	if ended.Duration() != 2*time.Minute {
		t.Fatalf("ended duration = %v", ended.Duration())
	}
	if len(RunStates()) != 4 {
		t.Fatalf("RunStates() = %v", RunStates())
	}
}
