package synchronization

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/beewii/rag/internal/core/sources/catalog"
	"github.com/beewii/rag/internal/core/sources/domain"
	"github.com/beewii/rag/internal/core/sources/port/driven"
)

// changingConnector also reports changes, by token.
type changingConnector struct {
	*fakeConnector
	changes map[string]domain.ChangePage
	refuse  map[string]error
	tokens  []string
	// silent declares no capability, as a provider without changes does.
	silent bool
}

func (c *changingConnector) Capabilities() domain.Capabilities {
	return domain.Capabilities{IncrementalChanges: !c.silent}
}

func (c *changingConnector) Changes(_ context.Context, _ domain.Scope, _ domain.Source, secret domain.Credential, token string, limit int) (domain.ChangePage, error) {
	c.tokens = append(c.tokens, token)
	if secret.S3 == nil || limit != PageLength {
		return domain.ChangePage{}, errors.New("unexpected call")
	}
	return c.changes[token], c.refuse[token]
}

// newChangesHarness starts every run as a run of changes from "token-1".
func newChangesHarness(t *testing.T, known map[string]catalog.Entry) (*harness, *changingConnector) {
	t.Helper()
	h := newHarness(t, known)
	connector := &changingConnector{fakeConnector: h.connector, changes: map[string]domain.ChangePage{}, refuse: map[string]error{}}
	h.worker.connectors = map[domain.Provider]driven.Connector{domain.ProviderS3: connector}
	h.store.begin = func(int) (Start, error) {
		return Start{Run: Run{ID: testRun, Trigger: TriggerScheduled, Mode: ModeChanges, ChangeToken: "token-1"}, Source: testSourceItem()}, nil
	}
	return h, connector
}

func removal(id string) domain.Change {
	return domain.Change{Item: domain.Item{ID: id}, Removed: true}
}

func TestARunOfChangesCommitsEachPageWithItsTokenThenEnds(t *testing.T) {
	h, connector := newChangesHarness(t, map[string]catalog.Entry{"b": {ProviderID: "b", Version: "old", Size: 3, State: catalog.ContentUnchanged}})
	h.store.vanishing = map[string]string{"gone": "entry-gone"}
	connector.changes["token-1"] = domain.ChangePage{Changes: []domain.Change{{Item: item("a")}, {Item: item("b")}, removal("gone"), removal("unknown")}, Next: "token-2", More: true}
	connector.changes["token-2"] = domain.ChangePage{Changes: []domain.Change{{Item: item("c")}}, Next: "token-3"}
	h.worker.Process(t.Context(), h.claim)

	if !slices.Equal(connector.tokens, []string{"token-1", "token-2"}) || len(h.connector.cursors) != 0 {
		t.Fatalf("tokens = %v, discovery cursors = %v", connector.tokens, h.connector.cursors)
	}
	if len(h.store.changes) != 2 || len(h.store.commits) != 0 || len(h.store.completed) != 0 || len(h.store.failed) != 0 {
		t.Fatalf("changes = %+v, commits = %+v, completed = %+v, failed = %+v", h.store.changes, h.store.commits, h.store.completed, h.store.failed)
	}
	first, second := h.store.changes[0], h.store.changes[1]
	if first.RunID != testRun || !first.SourceVersion.Equal(testVersion) || first.Token != "token-2" || first.Last {
		t.Fatalf("first page = %+v", first)
	}
	if len(first.Entries) != 2 || first.Entries[0].State != catalog.ContentNew || first.Entries[1].State != catalog.ContentChanged ||
		!slices.Equal(first.Changed, []string{"b"}) || first.Counters != (Counters{Seen: 2, New: 1, Changed: 1}) {
		t.Fatalf("first page = %+v", first)
	}
	if !slices.Equal(first.Removed, []string{"entry-gone"}) {
		t.Fatalf("removed = %v", first.Removed)
	}
	// The index content goes after the entry is marked and before it is
	// deleted.
	if !slices.Equal(h.store.events, []string{"vanished entry-gone", "index entry-gone", "remove entry-gone"}) {
		t.Fatalf("events = %v", h.store.events)
	}
	if second.Token != "token-3" || !second.Last || second.Interval != time.Hour || second.Counters != (Counters{Seen: 1, New: 1}) || len(second.Removed) != 0 {
		t.Fatalf("second page = %+v", second)
	}
	if len(h.store.released) != 0 {
		t.Fatalf("released = %+v", h.store.released)
	}
	h.private(t)
}

func TestTheLastChangeAboutAnItemTellsItsState(t *testing.T) {
	h, connector := newChangesHarness(t, nil)
	h.store.vanishing = map[string]string{"a": "entry-a", "b": "entry-b"}
	connector.changes["token-1"] = domain.ChangePage{Changes: []domain.Change{{Item: item("a")}, removal("a"), removal("b"), {Item: item("b")}}, Next: "token-2"}
	h.worker.Process(t.Context(), h.claim)
	if len(h.store.changes) != 1 {
		t.Fatalf("changes = %+v", h.store.changes)
	}
	got := h.store.changes[0]
	if len(got.Entries) != 1 || got.Entries[0].ProviderID != "b" || !slices.Equal(got.Removed, []string{"entry-a"}) {
		t.Fatalf("page = %+v", got)
	}
}

func TestARunOfChangesWithNothingToReportEnds(t *testing.T) {
	h, connector := newChangesHarness(t, nil)
	connector.changes["token-1"] = domain.ChangePage{Next: "token-1"}
	h.worker.Process(t.Context(), h.claim)
	if len(h.store.changes) != 1 || !h.store.changes[0].Last || h.store.changes[0].Token != "token-1" || len(h.store.failed) != 0 {
		t.Fatalf("changes = %+v, failed = %+v", h.store.changes, h.store.failed)
	}
}

func TestRefusedChangesRestartTheRunAsACompleteDiscovery(t *testing.T) {
	for name, silent := range map[string]bool{"a refused token": false, "a connector that reports no change": true} {
		h, connector := newChangesHarness(t, nil)
		connector.silent = silent
		connector.refuse["token-1"] = domain.ErrChangesRefused
		h.connector.pages[""] = domain.Page{Items: []domain.Item{item("a")}, ChangeToken: "token-9"}
		h.worker.Process(t.Context(), h.claim)
		if h.store.restarts != 1 || len(h.store.changes) != 0 || len(h.store.commits) != 1 || !h.store.succeeded() {
			t.Fatalf("%s: restarts = %d, changes = %+v, commits = %+v, failed = %+v", name, h.store.restarts, h.store.changes, h.store.commits, h.store.failed)
		}
		want := "token-9"
		if silent {
			// Its token would never be read.
			want = ""
		}
		if h.store.commits[0].ChangeToken != want {
			t.Fatalf("%s: change token = %q", name, h.store.commits[0].ChangeToken)
		}
	}
}

func TestADiscoveryKeepsTheChangeTokenOfItsLastPage(t *testing.T) {
	h, _ := newChangesHarness(t, nil)
	h.store.begin = nil
	h.connector.pages[""] = domain.Page{Items: []domain.Item{item("a")}, Next: "cursor-1"}
	h.connector.pages["cursor-1"] = domain.Page{Items: []domain.Item{item("b")}, ChangeToken: "token-1"}
	h.worker.Process(t.Context(), h.claim)
	if len(h.store.commits) != 2 || h.store.commits[0].ChangeToken != "" || h.store.commits[1].ChangeToken != "token-1" || !h.store.succeeded() {
		t.Fatalf("commits = %+v", h.store.commits)
	}
	// A token before the last page is dropped, not refused with its page.
	h, _ = newChangesHarness(t, nil)
	h.store.begin = nil
	h.connector.pages[""] = domain.Page{Items: []domain.Item{item("a")}, Next: "cursor-1", ChangeToken: "token-0"}
	h.connector.pages["cursor-1"] = domain.Page{Items: []domain.Item{item("b")}}
	h.worker.Process(t.Context(), h.claim)
	if len(h.store.commits) != 2 || h.store.commits[0].ChangeToken != "" || h.store.commits[1].ChangeToken != "" || !h.store.succeeded() {
		t.Fatalf("commits = %+v", h.store.commits)
	}
	// A token longer than a run keeps is dropped: the next run discovers.
	h, _ = newChangesHarness(t, nil)
	h.store.begin = nil
	h.connector.pages[""] = domain.Page{Items: []domain.Item{item("a")}, ChangeToken: string(make([]byte, MaxChangeTokenBytes+1))}
	h.worker.Process(t.Context(), h.claim)
	if len(h.store.commits) != 1 || h.store.commits[0].ChangeToken != "" {
		t.Fatalf("commits = %+v", h.store.commits)
	}
}

func TestAFailedPageOfChangesFailsTheRun(t *testing.T) {
	cases := map[string]domain.ChangePage{
		"no next token":                 {Changes: []domain.Change{{Item: item("a")}}},
		"a token too long":              {Next: string(make([]byte, MaxChangeTokenBytes+1))},
		"a page that stalls":            {Next: "token-1", More: true},
		"a page of changes that stalls": {Next: "token-1", More: true, Changes: []domain.Change{{Item: item("a")}}},
	}
	for name, page := range cases {
		h, connector := newChangesHarness(t, nil)
		connector.changes["token-1"] = page
		h.worker.Process(t.Context(), h.claim)
		if len(h.store.failed) != 1 || h.store.failed[0].Reason != ReasonFailed || len(h.store.changes) != 0 || h.store.restarts != 0 {
			t.Fatalf("%s: failed = %+v, changes = %+v", name, h.store.failed, h.store.changes)
		}
	}
	h, connector := newChangesHarness(t, nil)
	connector.refuse["token-1"] = classified{domain.TestUnreachable}
	h.worker.Process(t.Context(), h.claim)
	if len(h.store.failed) != 1 || h.store.failed[0].Reason != ReasonUnreachable || h.store.failed[0].Delay != 4*time.Minute {
		t.Fatalf("failed = %+v", h.store.failed)
	}
}

func TestARemovalStopsWhenItsIndexContentCannotBeDeleted(t *testing.T) {
	h, connector := newChangesHarness(t, nil)
	h.store.vanishing = map[string]string{"gone": "entry-gone"}
	h.index.err = errors.New("index down")
	connector.changes["token-1"] = domain.ChangePage{Changes: []domain.Change{removal("gone")}, Next: "token-2"}
	h.worker.Process(t.Context(), h.claim)
	// Nothing is committed: the same page is read again by the next claim.
	if len(h.store.changes) != 0 || len(h.store.released) != 1 || !h.store.released[0].failed {
		t.Fatalf("changes = %+v, released = %+v", h.store.changes, h.store.released)
	}
}

func TestAChangedSourceRestartsARunOfChanges(t *testing.T) {
	h, connector := newChangesHarness(t, nil)
	connector.changes["token-1"] = domain.ChangePage{Changes: []domain.Change{{Item: item("a")}}, Next: "token-2"}
	h.connector.pages[""] = domain.Page{Items: []domain.Item{item("a")}}
	h.store.changesErr = ErrSourceChanged
	h.store.begin = func(n int) (Start, error) {
		if n == 1 {
			return Start{Run: Run{ID: testRun, Mode: ModeChanges, ChangeToken: "token-1"}, Source: testSourceItem()}, nil
		}
		// Begin made the run a discovery of the new configuration.
		return Start{Run: Run{ID: testRun, Mode: ModeDiscovery}, Source: testSourceItem()}, nil
	}
	h.worker.Process(t.Context(), h.claim)
	if h.store.begins != 2 || len(h.store.changes) != 0 || len(h.store.commits) != 1 || !h.store.succeeded() {
		t.Fatalf("begins = %d, changes = %+v, commits = %+v", h.store.begins, h.store.changes, h.store.commits)
	}
}
