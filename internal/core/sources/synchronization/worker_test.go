package synchronization

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/beewii/rag/internal/core/sources/catalog"
	"github.com/beewii/rag/internal/core/sources/credential"
	"github.com/beewii/rag/internal/core/sources/domain"
	"github.com/beewii/rag/internal/core/sources/port/driven"
)

const (
	testTenant = "94000000-0000-4000-8000-0000000000a0"
	testOrg    = "94000000-0000-4000-8000-0000000000a1"
	testSource = "94000000-0000-4000-8000-0000000000a2"
	testRun    = "94000000-0000-4000-8000-0000000000a3"
	// secretPath is the name and path of every item: no log may hold it.
	secretPath = "private/salaries-2026.xlsx"
)

var testVersion = time.Date(2026, 11, 1, 8, 0, 0, 0, time.UTC)

type release struct {
	delay  time.Duration
	failed bool
}

// fakeStore records what the worker writes. Every method can be scripted.
type fakeStore struct {
	mu       sync.Mutex
	begins   int
	begin    func(n int) (Start, error)
	commits  []Page
	calls    int
	commit   func(n int) error
	restarts int
	failed   []Failure
	// removable are the pages Removable returns, in order.
	removable [][]string
	removed   []string
	completed []Sweep
	// missed is what Complete counts.
	missed int
	// events records index deletions and removals in order.
	events []string
	// failErr, when set, is what Fail returns.
	failErr   error
	released  []release
	leftovers [][]string
	forgotten []string
	closed    bool
	claims    chan Claim
	pruned    int
	// changes are the committed pages of changes, and vanishing the entry
	// each provider identifier Vanished knows.
	changes     []Changes
	vanishing   map[string]string
	vanishedErr error
	// changesErr fails the next CommitChanges.
	changesErr error
}

func (s *fakeStore) Claim(ctx context.Context, _ time.Duration, _ int) (Claim, error) {
	select {
	case claim := <-s.claims:
		return claim, nil
	default:
		return Claim{}, ErrNothingDue
	}
}

func (s *fakeStore) Begin(_ context.Context, _ Claim, _, _ time.Duration) (Start, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.begins++
	if s.begin != nil {
		return s.begin(s.begins)
	}
	return Start{Run: Run{ID: testRun, Trigger: TriggerScheduled, Mode: ModeDiscovery}, Source: testSourceItem()}, nil
}

func (s *fakeStore) Vanished(_ context.Context, _ Claim, _ Changes, providerIDs []string) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.vanishedErr != nil {
		return nil, s.vanishedErr
	}
	var ids []string
	for _, id := range providerIDs {
		if entry, ok := s.vanishing[id]; ok {
			ids = append(ids, entry)
			s.events = append(s.events, "vanished "+entry)
		}
	}
	return ids, nil
}

func (s *fakeStore) CommitChanges(_ context.Context, _ Claim, changes Changes) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.changesErr != nil {
		err := s.changesErr
		s.changesErr = nil
		return 0, err
	}
	s.changes = append(s.changes, changes)
	for _, id := range changes.Removed {
		s.events = append(s.events, "remove "+id)
	}
	return len(changes.Removed), nil
}

func (s *fakeStore) Commit(_ context.Context, _ Claim, page Page) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	if s.commit != nil {
		if err := s.commit(s.calls); err != nil {
			return err
		}
	}
	s.commits = append(s.commits, page)
	return nil
}

func (s *fakeStore) Restart(context.Context, Claim, string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.restarts++
	return nil
}

func (s *fakeStore) Fail(_ context.Context, _ Claim, failure Failure) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failed = append(s.failed, failure)
	return s.failErr
}

// succeeded reports a run that completed.
func (s *fakeStore) succeeded() bool {
	return len(s.failed) == 0 && len(s.completed) == 1
}

func (s *fakeStore) Removable(context.Context, Claim, Sweep, int) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.removable) == 0 {
		return nil, nil
	}
	page := s.removable[0]
	s.removable = s.removable[1:]
	return page, nil
}

func (s *fakeStore) Remove(_ context.Context, _ Claim, _ Sweep, ids []string) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.removed = append(s.removed, ids...)
	for _, id := range ids {
		s.events = append(s.events, "remove "+id)
	}
	return len(ids), nil
}

func (s *fakeStore) Complete(_ context.Context, _ Claim, sweep Sweep) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.completed = append(s.completed, sweep)
	s.events = append(s.events, "complete")
	return s.missed, nil
}

func (s *fakeStore) Release(_ context.Context, _ Claim, delay time.Duration, failed bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.released = append(s.released, release{delay, failed})
	return nil
}

func (s *fakeStore) Leftovers(context.Context, Claim, int) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.leftovers) == 0 {
		return nil, nil
	}
	page := s.leftovers[0]
	s.leftovers = s.leftovers[1:]
	return page, nil
}

func (s *fakeStore) Forget(_ context.Context, _ Claim, ids []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.forgotten = append(s.forgotten, ids...)
	return nil
}

func (s *fakeStore) Close(context.Context, Claim) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	return nil
}

func (s *fakeStore) Prune(context.Context, time.Time) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruned++
	return 0, nil
}

// fakeConnector serves pages by cursor.
type fakeConnector struct {
	mu      sync.Mutex
	pages   map[string]domain.Page
	fail    map[string]error
	cursors []string
	// block, when set, holds every Discover until ctx ends.
	block bool
}

func (c *fakeConnector) Capabilities() domain.Capabilities { return domain.Capabilities{} }
func (c *fakeConnector) Test(context.Context, domain.Scope, domain.Source, domain.Credential) domain.TestOutcome {
	return domain.TestSucceeded
}
func (c *fakeConnector) Open(context.Context, domain.Scope, domain.Source, domain.Credential, string) (io.ReadCloser, error) {
	return nil, errors.New("not used")
}

func (c *fakeConnector) Discover(ctx context.Context, _ domain.Scope, _ domain.Source, secret domain.Credential, cursor string, limit int) (domain.Page, error) {
	c.mu.Lock()
	c.cursors = append(c.cursors, cursor)
	block := c.block
	page, err := c.pages[cursor], c.fail[cursor]
	c.mu.Unlock()
	if secret.S3 == nil || secret.S3.SecretAccessKey != "secret" || limit != PageLength {
		return domain.Page{}, errors.New("unexpected call")
	}
	if block {
		<-ctx.Done()
		return domain.Page{}, ctx.Err()
	}
	return page, err
}

type fakeCatalog struct{ known map[string]catalog.Entry }

func (c fakeCatalog) Lookup(_ context.Context, _ domain.Scope, _ string, ids []string) (map[string]catalog.Entry, error) {
	found := map[string]catalog.Entry{}
	for _, id := range ids {
		if entry, ok := c.known[id]; ok {
			found[id] = entry
		}
	}
	return found, nil
}

type fakeCredentials struct {
	sealed credential.Sealed
	err    error
}

func (c fakeCredentials) LoadCredential(context.Context, domain.Scope, string) (credential.Sealed, error) {
	return c.sealed, c.err
}

type fakeIndex struct {
	mu      sync.Mutex
	deleted []string
	err     error
	store   *fakeStore
}

func (i *fakeIndex) Delete(_ context.Context, scope domain.Scope, id string) error {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.err != nil {
		return i.err
	}
	if scope.TenantID() != testTenant || scope.OrganizationID() != testOrg {
		return errors.New("index content deleted in another scope")
	}
	i.deleted = append(i.deleted, id)
	if i.store != nil {
		i.store.mu.Lock()
		i.store.events = append(i.store.events, "index "+id)
		i.store.mu.Unlock()
	}
	return nil
}

func testSourceItem() domain.Source {
	return domain.Source{ID: testSource, Provider: domain.ProviderS3, Name: "Archives", State: domain.StateActive, UpdatedAt: testVersion,
		S3: &domain.S3Location{Endpoint: "https://s3.example", Bucket: "archives"}}
}

func item(id string) domain.Item {
	return domain.Item{ID: id, Name: secretPath, Path: secretPath, Size: 3, ModifiedAt: testVersion, Version: `"etag"`}
}

type harness struct {
	worker    *Worker
	store     *fakeStore
	connector *fakeConnector
	index     *fakeIndex
	logs      *bytes.Buffer
	claim     Claim
}

func newHarness(t *testing.T, known map[string]catalog.Entry) *harness {
	t.Helper()
	scope, err := domain.NewScope(testTenant, testOrg)
	if err != nil {
		t.Fatal(err)
	}
	keyring, err := credential.NewKeyring("test", map[string][]byte{"test": []byte(strings.Repeat("k", 32))})
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := keyring.Seal(scope, testSource, domain.Credential{Provider: domain.ProviderS3, S3: &domain.S3Credential{AccessKeyID: "AKIA", SecretAccessKey: "secret"}})
	if err != nil {
		t.Fatal(err)
	}
	store := &fakeStore{claims: make(chan Claim, 16)}
	h := &harness{store: store, connector: &fakeConnector{pages: map[string]domain.Page{}, fail: map[string]error{}},
		index: &fakeIndex{store: store}, logs: &bytes.Buffer{}}
	logger := slog.New(slog.NewJSONHandler(h.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	h.worker, err = NewWorker(h.store, fakeCatalog{known}, fakeCredentials{sealed: sealed}, keyring,
		map[domain.Provider]driven.Connector{domain.ProviderS3: h.connector}, h.index, logger, Options{
			Interval: time.Hour, FullInterval: 7 * 24 * time.Hour, Concurrency: 2, TenantConcurrency: 1, Lease: time.Minute, MaxBackoff: 6 * time.Hour,
			RunRetention: 30 * 24 * time.Hour, Poll: 10 * time.Millisecond,
		})
	if err != nil {
		t.Fatal(err)
	}
	h.worker.jitter = func() float64 { return 0 }
	h.claim = Claim{Scope: scope, SourceID: testSource, Token: "token", Lease: time.Minute, Failures: 2}
	return h
}

// private reports whether the logs hold a name, a path, a cursor, a provider
// message or a credential.
func (h *harness) private(t *testing.T) {
	t.Helper()
	for _, value := range []string{secretPath, "cursor-", "provider said", "secret", "AKIA"} {
		if strings.Contains(h.logs.String(), value) {
			t.Fatalf("logs hold %q:\n%s", value, h.logs.String())
		}
	}
}

func TestRunCommitsEachPageWithItsCursorThenSucceeds(t *testing.T) {
	h := newHarness(t, map[string]catalog.Entry{"b": {ProviderID: "b", State: catalog.ContentChanged}})
	h.connector.pages[""] = domain.Page{Items: []domain.Item{item("a"), item("b")}, Next: "cursor-1"}
	h.connector.pages["cursor-1"] = domain.Page{Items: []domain.Item{item("c")}}
	h.worker.Process(t.Context(), h.claim)

	if len(h.store.commits) != 2 || h.store.commits[0].Next != "cursor-1" || h.store.commits[1].Next != "" {
		t.Fatalf("commits = %+v", h.store.commits)
	}
	first := h.store.commits[0]
	if first.RunID != testRun || !first.SourceVersion.Equal(testVersion) || len(first.Entries) != 2 ||
		first.Entries[0].State != catalog.ContentNew || first.Entries[1].State != catalog.ContentChanged {
		t.Fatalf("first page = %+v", first)
	}
	if first.Counters != (Counters{Seen: 2, New: 1, Changed: 1}) || h.store.commits[1].Counters != (Counters{Seen: 1, New: 1}) {
		t.Fatalf("counters = %+v, %+v", first.Counters, h.store.commits[1].Counters)
	}
	if !h.store.succeeded() || h.store.completed[0] != (Sweep{RunID: testRun, SourceVersion: testVersion, Interval: time.Hour}) {
		t.Fatalf("failed = %+v, completed = %+v", h.store.failed, h.store.completed)
	}
	if len(h.store.released) != 0 {
		t.Fatalf("released = %+v", h.store.released)
	}
	if !strings.Contains(h.logs.String(), `"seen":3`) || !strings.Contains(h.logs.String(), testRun) {
		t.Fatalf("logs = %s", h.logs.String())
	}
	h.private(t)
}

func TestRunDecidesTheContentStateOfEachItem(t *testing.T) {
	stored := func(id, version string, size int64, state catalog.ContentState) catalog.Entry {
		return catalog.Entry{ProviderID: id, Version: version, Size: size, State: state}
	}
	h := newHarness(t, map[string]catalog.Entry{
		"same":    stored("same", `"etag"`, 3, catalog.ContentUnchanged),
		"pending": stored("pending", `"etag"`, 3, catalog.ContentFailed),
		"edited":  stored("edited", `"etag-old"`, 3, catalog.ContentUnchanged),
		"grown":   stored("grown", `"etag"`, 2, catalog.ContentUnchanged),
	})
	renamed := item("same")
	renamed.Name, renamed.Path = "renamed.pdf", "elsewhere/renamed.pdf"
	h.connector.pages[""] = domain.Page{Items: []domain.Item{renamed, item("pending"), item("edited"), item("grown"), item("fresh")}}
	h.worker.Process(t.Context(), h.claim)
	if len(h.store.commits) != 1 {
		t.Fatalf("commits = %+v", h.store.commits)
	}
	states := map[string]catalog.ContentState{}
	for _, entry := range h.store.commits[0].Entries {
		states[entry.ProviderID] = entry.State
	}
	want := map[string]catalog.ContentState{"same": catalog.ContentUnchanged, "pending": catalog.ContentFailed,
		"edited": catalog.ContentChanged, "grown": catalog.ContentChanged, "fresh": catalog.ContentNew}
	for id, state := range want {
		if states[id] != state {
			t.Errorf("%s = %q, want %q", id, states[id], state)
		}
	}
	if got := h.store.commits[0].Counters; got != (Counters{Seen: 5, New: 1, Changed: 2, Unchanged: 2}) {
		t.Fatalf("counters = %+v", got)
	}
	h.private(t)
}

func TestTheSweepRemovesTheIndexContentBeforeTheEntryThenMarksMissed(t *testing.T) {
	h := newHarness(t, nil)
	h.connector.pages[""] = domain.Page{Items: []domain.Item{item("a")}}
	h.store.removable = [][]string{{"e1", "e2"}, {"e3"}}
	h.store.missed = 4
	h.worker.Process(t.Context(), h.claim)
	want := "index e1,index e2,remove e1,remove e2,index e3,remove e3,complete"
	if got := strings.Join(h.store.events, ","); got != want {
		t.Fatalf("events = %s, want %s", got, want)
	}
	if !strings.Contains(h.logs.String(), `"removed":3`) || !strings.Contains(h.logs.String(), `"newly_missed":4`) {
		t.Fatalf("logs = %s", h.logs.String())
	}
}

func TestAnIndexFailureKeepsTheEntryAndTheRunResumable(t *testing.T) {
	h := newHarness(t, nil)
	h.connector.pages[""] = domain.Page{Items: []domain.Item{item("a")}}
	h.store.removable = [][]string{{"e1"}}
	h.index.err = errors.New("index unavailable")
	h.worker.Process(t.Context(), h.claim)
	if len(h.store.removed) != 0 || len(h.store.completed) != 0 || len(h.store.failed) != 0 ||
		len(h.store.released) != 1 || h.store.released[0] != (release{4 * time.Minute, true}) {
		t.Fatalf("removed = %v, completed = %v, failed = %v, released = %+v", h.store.removed, h.store.completed, h.store.failed, h.store.released)
	}
}

func TestADiscoveredRunResumesWithItsSweep(t *testing.T) {
	h := newHarness(t, nil)
	h.store.begin = func(int) (Start, error) {
		return Start{Run: Run{ID: testRun, Discovered: true, Counters: Counters{Seen: 7}}, Source: testSourceItem()}, nil
	}
	h.worker.Process(t.Context(), h.claim)
	if len(h.connector.cursors) != 0 || !h.store.succeeded() || !strings.Contains(h.logs.String(), `"seen":7`) {
		t.Fatalf("cursors = %v, completed = %v, logs %s", h.connector.cursors, h.store.completed, h.logs.String())
	}
}

func TestAFailedRunNeverSweeps(t *testing.T) {
	h := newHarness(t, nil)
	h.connector.pages[""] = domain.Page{Items: []domain.Item{item("a")}, Next: "cursor-1"}
	h.connector.fail["cursor-1"] = classified{domain.TestUnreachable}
	h.store.removable = [][]string{{"e1"}}
	h.worker.Process(t.Context(), h.claim)
	if len(h.store.removable) != 1 || len(h.store.completed) != 0 || len(h.index.deleted) != 0 {
		t.Fatalf("a failed run swept: removable left %v, completed %v", h.store.removable, h.store.completed)
	}
}

func TestRunResumesFromThePersistedCursor(t *testing.T) {
	h := newHarness(t, nil)
	h.store.begin = func(int) (Start, error) {
		return Start{Run: Run{ID: testRun, Cursor: "cursor-1", Counters: Counters{Seen: 2, New: 2}}, Source: testSourceItem()}, nil
	}
	h.connector.pages["cursor-1"] = domain.Page{Items: []domain.Item{item("c")}}
	h.worker.Process(t.Context(), h.claim)
	if len(h.connector.cursors) != 1 || h.connector.cursors[0] != "cursor-1" {
		t.Fatalf("cursors = %v, want the resumed one only", h.connector.cursors)
	}
	if !h.store.succeeded() || !strings.Contains(h.logs.String(), `"seen":3`) {
		t.Fatalf("failed = %+v, logs %s", h.store.failed, h.logs.String())
	}
}

func TestRunLeavesOutWhatTheCatalogCannotHold(t *testing.T) {
	h := newHarness(t, nil)
	invalid := item("bad")
	invalid.Name = strings.Repeat("n", catalog.MaxNameBytes+1)
	h.connector.pages[""] = domain.Page{Items: []domain.Item{item("a"), invalid, item("a")}, Next: "cursor-1"}
	h.connector.pages["cursor-1"] = domain.Page{Items: []domain.Item{invalid}}
	h.worker.Process(t.Context(), h.claim)
	if len(h.store.commits) != 2 || len(h.store.commits[0].Entries) != 1 || len(h.store.commits[1].Entries) != 0 || h.store.commits[1].Counters != (Counters{}) {
		t.Fatalf("commits = %+v", h.store.commits)
	}
	if !strings.Contains(h.logs.String(), "left out") || !h.store.succeeded() {
		t.Fatalf("failed = %+v, logs %s", h.store.failed, h.logs.String())
	}
	h.private(t)
}

func TestRunRestartsFromTheFirstPageAfterARefusedCursor(t *testing.T) {
	h := newHarness(t, nil)
	h.store.begin = func(int) (Start, error) {
		return Start{Run: Run{ID: testRun, Cursor: "cursor-stale", Counters: Counters{Seen: 5}}, Source: testSourceItem()}, nil
	}
	h.connector.fail["cursor-stale"] = domain.ErrCursorRefused
	h.connector.pages[""] = domain.Page{Items: []domain.Item{item("a")}}
	h.worker.Process(t.Context(), h.claim)
	if h.store.restarts != 1 || len(h.connector.cursors) != 2 || h.connector.cursors[1] != "" {
		t.Fatalf("restarts = %d, cursors = %v", h.store.restarts, h.connector.cursors)
	}
	if !h.store.succeeded() || !strings.Contains(h.logs.String(), `"seen":1`) {
		t.Fatalf("failed = %+v, logs %s", h.store.failed, h.logs.String())
	}
	h.private(t)
}

func TestARefusedFirstPageFails(t *testing.T) {
	h := newHarness(t, nil)
	h.connector.fail[""] = domain.ErrCursorRefused
	h.worker.Process(t.Context(), h.claim)
	if h.store.restarts != 0 || len(h.store.failed) != 1 || h.store.failed[0].Reason != ReasonFailed {
		t.Fatalf("restarts = %d, failed = %+v", h.store.restarts, h.store.failed)
	}
}

func TestAFailingSourceFailsWithItsClassAfterABackoff(t *testing.T) {
	h := newHarness(t, nil)
	h.connector.pages[""] = domain.Page{Items: []domain.Item{item("a")}, Next: "cursor-1"}
	h.connector.fail["cursor-1"] = classified{domain.TestUnreachable}
	h.worker.Process(t.Context(), h.claim)
	if len(h.store.commits) != 1 {
		t.Fatalf("commits = %+v, want the first page kept", h.store.commits)
	}
	// The claim had two failures: this third one waits four minutes.
	want := Failure{RunID: testRun, Reason: ReasonUnreachable, Delay: 4 * time.Minute, Interval: time.Hour}
	if len(h.store.failed) != 1 || h.store.failed[0] != want {
		t.Fatalf("failed = %+v, want %+v", h.store.failed, want)
	}
	if !strings.Contains(h.logs.String(), `"reason":"unreachable"`) {
		t.Fatalf("logs = %s", h.logs.String())
	}
	h.private(t)
}

func TestAFailureOfAnInactiveSourceIsACancellation(t *testing.T) {
	h := newHarness(t, nil)
	h.store.failErr = ErrInactive
	h.connector.fail[""] = classified{domain.TestUnreachable}
	h.worker.Process(t.Context(), h.claim)
	if len(h.store.failed) != 1 || len(h.store.released) != 0 || strings.Contains(h.logs.String(), "synchronization failed") {
		t.Fatalf("failed = %+v, released = %+v, logs %s", h.store.failed, h.store.released, h.logs.String())
	}
}

func TestAnUnusableCredentialFailsBeforeAnyDial(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*harness)
		want Reason
	}{
		{"missing", func(h *harness) { h.worker.credentials = fakeCredentials{err: domain.ErrCredentialMissing} }, ReasonCredentialMissing},
		{"no key", func(h *harness) { h.worker.keyring = nil }, ReasonCredentialUnavailable},
		{"unreadable", func(h *harness) {
			h.worker.credentials = fakeCredentials{sealed: credential.Sealed{Version: 1, KeyID: "test"}}
		}, ReasonCredentialUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, nil)
			tc.edit(h)
			h.worker.Process(t.Context(), h.claim)
			if len(h.connector.cursors) != 0 || len(h.store.failed) != 1 || h.store.failed[0].Reason != tc.want {
				t.Fatalf("dials = %d, failed = %+v", len(h.connector.cursors), h.store.failed)
			}
		})
	}
}

func TestAnInactiveSourceEndsAtItsNextPage(t *testing.T) {
	h := newHarness(t, nil)
	h.store.begin = func(n int) (Start, error) {
		if n == 2 {
			return Start{}, ErrInactive
		}
		return Start{Run: Run{ID: testRun}, Source: testSourceItem()}, nil
	}
	h.store.commit = func(n int) error {
		if n == 1 {
			return ErrInactive
		}
		return nil
	}
	h.connector.pages[""] = domain.Page{Items: []domain.Item{item("a")}, Next: "cursor-1"}
	h.worker.Process(t.Context(), h.claim)
	if h.store.begins != 2 || len(h.store.commits) != 0 || len(h.store.failed) != 0 || len(h.store.released) != 0 {
		t.Fatalf("begins = %d, commits = %d, failed = %+v, released = %+v", h.store.begins, len(h.store.commits), h.store.failed, h.store.released)
	}
}

func TestAChangedSourceRestartsItsDiscovery(t *testing.T) {
	h := newHarness(t, nil)
	h.store.commit = func(n int) error {
		if n == 1 {
			return ErrSourceChanged
		}
		return nil
	}
	h.connector.pages[""] = domain.Page{Items: []domain.Item{item("a")}}
	h.worker.Process(t.Context(), h.claim)
	if h.store.begins != 2 || len(h.connector.cursors) != 2 || len(h.store.commits) != 1 || !h.store.succeeded() {
		t.Fatalf("begins = %d, cursors = %v, commits = %d, failed = %+v", h.store.begins, h.connector.cursors, len(h.store.commits), h.store.failed)
	}
}

func TestALostLeaseStopsWithoutAnyWrite(t *testing.T) {
	h := newHarness(t, nil)
	h.store.commit = func(int) error { return ErrLeaseLost }
	h.connector.pages[""] = domain.Page{Items: []domain.Item{item("a")}, Next: "cursor-1"}
	h.worker.Process(t.Context(), h.claim)
	if len(h.store.failed) != 0 || len(h.store.released) != 0 || len(h.connector.cursors) != 1 {
		t.Fatalf("failed = %+v, released = %+v, cursors = %v", h.store.failed, h.store.released, h.connector.cursors)
	}
}

func TestAFailedWriteGivesTheLeaseBackAfterABackoff(t *testing.T) {
	h := newHarness(t, nil)
	h.store.commit = func(int) error { return errors.New("database unavailable") }
	h.connector.pages[""] = domain.Page{Items: []domain.Item{item("a")}}
	h.worker.Process(t.Context(), h.claim)
	if len(h.store.failed) != 0 || len(h.store.released) != 1 || h.store.released[0] != (release{4 * time.Minute, true}) {
		t.Fatalf("failed = %+v, released = %+v", h.store.failed, h.store.released)
	}
}

func TestShutdownLeavesTheRunResumable(t *testing.T) {
	h := newHarness(t, nil)
	h.connector.block = true
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		h.worker.Process(ctx, h.claim)
		close(done)
	}()
	for {
		h.connector.mu.Lock()
		called := len(h.connector.cursors) > 0
		h.connector.mu.Unlock()
		if called {
			break
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	<-done
	if len(h.store.failed) != 0 || len(h.store.released) != 1 || h.store.released[0] != (release{0, false}) {
		t.Fatalf("failed = %+v, released = %+v", h.store.failed, h.store.released)
	}
}

func TestBeginWithoutARunGivesTheLeaseBack(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want []release
	}{
		{domain.ErrNotFound, []release{{time.Hour, false}}},
		{domain.ErrOwnerDeleted, []release{{time.Hour, false}}},
		{ErrLeaseLost, nil},
		{errors.New("database unavailable"), []release{{4 * time.Minute, true}}},
	} {
		h := newHarness(t, nil)
		h.store.begin = func(int) (Start, error) { return Start{}, tc.err }
		h.worker.Process(t.Context(), h.claim)
		if len(h.connector.cursors) != 0 || len(h.store.released) != len(tc.want) || (len(tc.want) == 1 && h.store.released[0] != tc.want[0]) {
			t.Errorf("%v: dials = %d, released = %+v", tc.err, len(h.connector.cursors), h.store.released)
		}
	}
}

func TestCleanupDeletesTheIndexContentThenTheEntries(t *testing.T) {
	h := newHarness(t, nil)
	h.claim.Removed = true
	h.store.leftovers = [][]string{{"e1", "e2"}, {"e3"}}
	h.worker.Process(t.Context(), h.claim)
	if strings.Join(h.index.deleted, ",") != "e1,e2,e3" || strings.Join(h.store.forgotten, ",") != "e1,e2,e3" || !h.store.closed {
		t.Fatalf("index = %v, forgotten = %v, closed = %t", h.index.deleted, h.store.forgotten, h.store.closed)
	}
	if h.store.begins != 0 || len(h.connector.cursors) != 0 {
		t.Fatal("a cleanup synchronized its source")
	}
}

func TestCleanupKeepsTheEntriesWhoseIndexContentRemains(t *testing.T) {
	h := newHarness(t, nil)
	h.claim.Removed = true
	h.store.leftovers = [][]string{{"e1"}}
	h.index.err = errors.New("index unavailable")
	h.worker.Process(t.Context(), h.claim)
	if len(h.store.forgotten) != 0 || h.store.closed || len(h.store.released) != 1 || h.store.released[0] != (release{4 * time.Minute, true}) {
		t.Fatalf("forgotten = %v, closed = %t, released = %+v", h.store.forgotten, h.store.closed, h.store.released)
	}
}

// countingStore hands out claims and counts the ones in flight.
type countingStore struct {
	*fakeStore
	inFlight, most atomic.Int32
	hold           chan struct{}
}

func (s *countingStore) Begin(ctx context.Context, claim Claim, interval, full time.Duration) (Start, error) {
	now := s.inFlight.Add(1)
	for {
		most := s.most.Load()
		if now <= most || s.most.CompareAndSwap(most, now) {
			break
		}
	}
	<-s.hold
	s.inFlight.Add(-1)
	return Start{}, ErrLeaseLost
}

func TestRunNeverExceedsItsConcurrencyAndDrainsOnShutdown(t *testing.T) {
	h := newHarness(t, nil)
	store := &countingStore{fakeStore: h.store, hold: make(chan struct{})}
	h.worker.store = store
	for range 6 {
		h.store.claims <- h.claim
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error)
	go func() { done <- h.worker.Run(ctx) }()
	for store.inFlight.Load() < 2 {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond)
	if most := store.most.Load(); most != 2 {
		t.Fatalf("in flight = %d, want the concurrency of 2", most)
	}
	cancel()
	close(store.hold)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if store.inFlight.Load() != 0 || h.store.pruned != 1 {
		t.Fatalf("in flight after shutdown = %d, pruned = %d", store.inFlight.Load(), h.store.pruned)
	}
}

type fakeTriggers struct{ calls int }

func (f *fakeTriggers) Trigger(context.Context, domain.Scope, string) error {
	f.calls++
	return nil
}

func TestRequestRunValidatesItsScope(t *testing.T) {
	triggers := &fakeTriggers{}
	scope, _ := domain.NewScope(testTenant, testOrg)
	if err := RequestRun(t.Context(), triggers, domain.Scope{}, testSource); !errors.Is(err, domain.ErrInvalidScope) {
		t.Fatalf("zero scope: %v", err)
	}
	if err := RequestRun(t.Context(), triggers, scope, "not-a-uuid"); !errors.Is(err, domain.ErrInvalidSource) {
		t.Fatalf("bad source: %v", err)
	}
	if err := RequestRun(t.Context(), triggers, scope, testSource); err != nil || triggers.calls != 1 {
		t.Fatalf("trigger = %v, calls = %d", err, triggers.calls)
	}
}

func TestNewWorkerRefusesUnusableOptions(t *testing.T) {
	h := newHarness(t, nil)
	options := h.worker.options
	for _, edit := range []func(*Options){
		func(o *Options) { o.Interval = 0 },
		func(o *Options) { o.Lease = 0 },
		func(o *Options) { o.Concurrency = 0 },
		func(o *Options) { o.TenantConcurrency = 3 },
		func(o *Options) { o.Poll = 0 },
	} {
		changed := options
		edit(&changed)
		if _, err := NewWorker(h.store, fakeCatalog{}, fakeCredentials{}, nil, nil, h.index, nil, changed); err == nil {
			t.Errorf("options %+v accepted", changed)
		}
	}
	if _, err := NewWorker(nil, fakeCatalog{}, fakeCredentials{}, nil, nil, h.index, nil, options); err == nil {
		t.Error("a worker without a store was accepted")
	}
}
