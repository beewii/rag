package pipeline

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/beewii/rag/internal/core/indexing/domain"
)

const canary = "confidential canary passage"

var testProfile, _ = domain.LookupProfile("bekko-a25m-384-v1")

type fakeStore struct {
	mu        sync.Mutex
	calls     []string
	beginErr  error
	renewErr  error
	completed []int
	failed    []string
	released  []time.Duration
	tasks     []Task
}

func (s *fakeStore) record(call string) {
	s.mu.Lock()
	s.calls = append(s.calls, call)
	s.mu.Unlock()
}

func (s *fakeStore) Claim(context.Context, []int, time.Duration, int) (Task, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.tasks) == 0 {
		return Task{}, ErrNothingDue
	}
	task := s.tasks[0]
	s.tasks = s.tasks[1:]
	return task, nil
}

func (s *fakeStore) Begin(context.Context, Task) error { s.record("begin"); return s.beginErr }

func (s *fakeStore) Renew(context.Context, Task) error {
	s.record("renew")
	return s.renewErr
}

func (s *fakeStore) Complete(_ context.Context, _ Task, passages int) error {
	s.record("complete")
	s.mu.Lock()
	s.completed = append(s.completed, passages)
	s.mu.Unlock()
	return nil
}

func (s *fakeStore) Fail(_ context.Context, _ Task, reason Reason, final bool, delay time.Duration) error {
	s.record("fail")
	s.mu.Lock()
	s.failed = append(s.failed, fmt.Sprintf("%s final=%t delayed=%t", reason, final, delay > 0))
	s.mu.Unlock()
	return nil
}

func (s *fakeStore) Release(_ context.Context, _ Task, delay time.Duration) error {
	s.record("release")
	s.mu.Lock()
	s.released = append(s.released, delay)
	s.mu.Unlock()
	return nil
}

type fakeExtractor struct {
	text Text
	err  error
	// block waits for the end of the task before returning.
	block bool
}

func (e *fakeExtractor) Extract(ctx context.Context, _ domain.Scope, _, _ string, _ int64) (Text, error) {
	if e.block {
		<-ctx.Done()
		return Text{}, ctx.Err()
	}
	return e.text, e.err
}

type fakeEmbedder struct {
	mu    sync.Mutex
	texts [][]string
	err   error
}

func (e *fakeEmbedder) Embed(_ context.Context, model domain.EmbeddingModel, texts []string) (domain.Embeddings, error) {
	e.mu.Lock()
	e.texts = append(e.texts, texts)
	e.mu.Unlock()
	if e.err != nil {
		return domain.Embeddings{}, e.err
	}
	vectors := make([][]float32, len(texts))
	for i := range vectors {
		vectors[i] = make([]float32, model.Dimension)
		vectors[i][0] = float32(i + 1)
	}
	return domain.Embeddings{Vectors: vectors, Tokens: int64(10 * len(texts))}, nil
}

type fakeIndex struct {
	mu      sync.Mutex
	applied []domain.Document
	fence   domain.Fence
	err     error
}

func (i *fakeIndex) Replace(context.Context, domain.Scope, domain.Profile, domain.Document) error {
	return errors.New("the pipeline writes through Apply only")
}

func (i *fakeIndex) Delete(context.Context, domain.Scope, domain.Profile, string) error {
	return errors.New("the pipeline writes through Apply only")
}

func (i *fakeIndex) Passages(context.Context, domain.Scope, domain.Profile, []domain.PassageRef) ([]domain.PassageText, error) {
	return nil, nil
}

func (i *fakeIndex) Search(context.Context, domain.Scope, domain.Profile, string, int, []string) ([]domain.SearchResult, error) {
	return nil, nil
}

func (i *fakeIndex) HybridSearch(context.Context, domain.Scope, domain.Profile, string, []float32, int, []string) ([]domain.ScoredPassage, error) {
	return nil, errors.New("the pipeline never searches")
}

func (i *fakeIndex) Apply(_ context.Context, _ domain.Scope, profile domain.Profile, fence domain.Fence, document domain.Document) error {
	if len(document.Passages) > 0 {
		if err := document.ValidateFor(profile); err != nil {
			return err
		}
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	i.applied, i.fence = append(i.applied, document), fence
	return i.err
}

type harness struct {
	store     *fakeStore
	extractor *fakeExtractor
	embedder  *fakeEmbedder
	index     *fakeIndex
	worker    *Worker
	logs      *bytes.Buffer
}

func newHarness(t *testing.T, options Options) *harness {
	t.Helper()
	h := &harness{store: &fakeStore{}, extractor: &fakeExtractor{}, embedder: &fakeEmbedder{}, index: &fakeIndex{}, logs: &bytes.Buffer{}}
	if options.Lease == 0 {
		options.Lease = time.Hour
	}
	defaults := Options{Concurrency: 2, TenantConcurrency: 1, MaxAttempts: 3, MaxBackoff: time.Hour, MaxPassages: 100, Poll: time.Millisecond}
	if options.Concurrency == 0 {
		options.Concurrency, options.TenantConcurrency = defaults.Concurrency, defaults.TenantConcurrency
	}
	if options.MaxAttempts == 0 {
		options.MaxAttempts = defaults.MaxAttempts
	}
	options.MaxBackoff, options.MaxPassages, options.Poll = defaults.MaxBackoff, defaults.MaxPassages, defaults.Poll
	worker, err := NewWorker(h.store, h.extractor, h.embedder, h.index, []domain.Profile{testProfile},
		slog.New(slog.NewTextHandler(h.logs, &slog.HandlerOptions{Level: slog.LevelDebug})), options)
	if err != nil {
		t.Fatal(err)
	}
	h.worker = worker
	return h
}

func testTask(t *testing.T, attempts int) Task {
	t.Helper()
	scope, err := domain.NewScope("0b9f6d1e-5a52-4d0a-9d3e-6f1f0a3c2b10", "7c1d2e3f-4a5b-4c6d-8e7f-901a2b3c4d5e")
	if err != nil {
		t.Fatal(err)
	}
	return Task{ID: "11111111-2222-4333-8444-555555555555", Scope: scope, SourceID: "22222222-3333-4444-8555-666666666666",
		EntryID: "33333333-4444-4555-8666-777777777777", Storage: 1, Revision: 4, Attempts: attempts, Serving: true,
		Token: "44444444-5555-4666-8777-888888888888", Lease: time.Hour}
}

func (h *harness) assertNoCanary(t *testing.T) {
	t.Helper()
	if strings.Contains(h.logs.String(), canary) {
		t.Fatalf("logs quote document text: %s", h.logs.String())
	}
}

func TestProcessIndexesADocument(t *testing.T) {
	h := newHarness(t, Options{})
	h.extractor.text = text([]Paragraph{{Text: "Title", Heading: 1}, {Text: canary}},
		// The same text twice is embedded once.
		[]Paragraph{{Text: "Title", Heading: 1}, {Text: words(250, "body")}}, []Paragraph{{Text: "Title", Heading: 1}, {Text: canary}})
	task := testTask(t, 0)
	h.worker.Process(context.Background(), task)
	if got := strings.Join(h.store.calls, ","); got != "begin,begin,begin,complete" {
		t.Fatalf("store calls = %s", got)
	}
	if len(h.index.applied) != 1 || len(h.index.applied[0].Passages) != 3 || h.index.fence != task.Fence() {
		t.Fatalf("applied %+v under fence %+v", h.index.applied, h.index.fence)
	}
	if len(h.embedder.texts) != 1 || len(h.embedder.texts[0]) != 2 {
		t.Fatalf("embedded %v, want two distinct texts in one call", h.embedder.texts)
	}
	passages := h.index.applied[0].Passages
	if passages[0].Vector[0] != passages[2].Vector[0] {
		t.Fatal("two passages of one text got other vectors")
	}
	if h.store.completed[0] != 3 {
		t.Fatalf("completed with %v passages", h.store.completed)
	}
	h.assertNoCanary(t)
}

func TestProcessDeletesADocumentWithoutText(t *testing.T) {
	h := newHarness(t, Options{})
	h.worker.Process(context.Background(), testTask(t, 0))
	if len(h.index.applied) != 1 || len(h.index.applied[0].Passages) != 0 || len(h.embedder.texts) != 0 {
		t.Fatalf("applied %+v after %d embed calls, want an empty document and none", h.index.applied, len(h.embedder.texts))
	}
	if len(h.store.completed) != 1 || h.store.completed[0] != 0 {
		t.Fatalf("completed %v", h.store.completed)
	}
}

func TestProcessRecordsTheFailuresOfTheDocument(t *testing.T) {
	for _, tc := range []struct {
		name      string
		attempts  int
		extractor *fakeExtractor
		embedErr  error
		want      string
	}{
		{"unsupported format", 0, &fakeExtractor{err: DocumentError{ReasonUnsupportedFormat}}, nil, "unsupported_format final=true delayed=true"},
		{"timeout, retried", 0, &fakeExtractor{err: DocumentError{ReasonTimeout}}, nil, "timeout final=false delayed=true"},
		{"timeout, attempts spent", 2, &fakeExtractor{err: DocumentError{ReasonTimeout}}, nil, "timeout final=true delayed=true"},
		{"connector class", 1, &fakeExtractor{err: DocumentError{ReasonPermissionMissing}}, nil, "permission_missing final=false delayed=true"},
		{"too many passages", 0, &fakeExtractor{text: tooMany()}, nil, "too_many_passages final=true delayed=true"},
		{"embedding refused", 0, &fakeExtractor{text: text([]Paragraph{{Text: canary}})}, domain.ErrEmbeddingRefused, "embedding_refused final=false delayed=true"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, Options{})
			h.extractor = tc.extractor
			h.worker.extractor = tc.extractor
			h.embedder.err = tc.embedErr
			h.worker.Process(context.Background(), testTask(t, tc.attempts))
			if len(h.store.failed) != 1 || h.store.failed[0] != tc.want || len(h.index.applied) != 0 {
				t.Fatalf("failed %v, applied %d, want %q and no write", h.store.failed, len(h.index.applied), tc.want)
			}
			h.assertNoCanary(t)
		})
	}
}

func tooMany() Text {
	var paragraphs []Paragraph
	for range 101 {
		paragraphs = append(paragraphs, Paragraph{Text: "Section", Heading: 1}, Paragraph{Text: "Body."})
	}
	return text(paragraphs)
}

func TestProcessGivesTheTaskBackOnAnEmbeddingOutage(t *testing.T) {
	for _, err := range []error{domain.ErrEmbeddingUnavailable, domain.ErrEmbeddingMisconfigured} {
		t.Run(err.Error(), func(t *testing.T) {
			h := newHarness(t, Options{})
			h.extractor.text = text([]Paragraph{{Text: canary}})
			h.embedder.err = fmt.Errorf("%w: status 503", err)
			h.worker.Process(context.Background(), testTask(t, 0))
			if len(h.store.failed) != 0 || len(h.store.released) != 1 || h.store.released[0] != 0 || len(h.index.applied) != 0 {
				t.Fatalf("failed %v, released %v, applied %d: an outage never fails a document", h.store.failed, h.store.released, len(h.index.applied))
			}
			first := h.worker.pause()
			if first <= 0 {
				t.Fatal("an outage must pause the claims")
			}
			// Outages in a row pause longer; an indexed document resets it.
			h.worker.Process(context.Background(), testTask(t, 0))
			if second := h.worker.pause(); second <= first {
				t.Fatalf("pause %v after %v, want it to grow", second, first)
			}
			h.embedder.err = nil
			h.worker.Process(context.Background(), testTask(t, 0))
			if h.worker.outages != 0 {
				t.Fatal("an indexed document must reset the outages")
			}
			h.assertNoCanary(t)
		})
	}
}

func TestProcessRecordsNothingForATaskItNoLongerOwns(t *testing.T) {
	for name, setup := range map[string]func(h *harness){
		"lease lost at begin": func(h *harness) { h.store.beginErr = ErrLeaseLost },
		"stale revision":      func(h *harness) { h.worker.extractor = &fakeExtractor{err: ErrStale} },
		"entry gone":          func(h *harness) { h.worker.extractor = &fakeExtractor{err: ErrGone} },
		"owner deleted":       func(h *harness) { h.store.beginErr = domain.ErrOwnerDeleted },
		"fenced write": func(h *harness) {
			h.worker.extractor = &fakeExtractor{text: text([]Paragraph{{Text: "Body."}})}
			h.index.err = domain.ErrFenced
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, Options{})
			setup(h)
			h.worker.Process(context.Background(), testTask(t, 0))
			if len(h.store.completed)+len(h.store.failed)+len(h.store.released) != 0 {
				t.Fatalf("calls %v: nothing may be recorded", h.store.calls)
			}
		})
	}
}

func TestProcessWaitsForAnInactiveSource(t *testing.T) {
	h := newHarness(t, Options{})
	h.store.beginErr = ErrInactive
	h.worker.Process(context.Background(), testTask(t, 0))
	if len(h.store.released) != 1 || h.store.released[0] != time.Hour {
		t.Fatalf("released %v, want the task back after the max backoff", h.store.released)
	}
}

func TestProcessStopsWhenItsLeaseIsLost(t *testing.T) {
	h := newHarness(t, Options{Lease: 30 * time.Millisecond})
	h.worker.extractor = &fakeExtractor{block: true}
	h.store.renewErr = ErrLeaseLost
	done := make(chan struct{})
	go func() {
		h.worker.Process(context.Background(), testTask(t, 0))
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("a task whose lease was lost kept running")
	}
	if !strings.Contains(strings.Join(h.store.calls, ","), "renew") || len(h.store.completed)+len(h.store.failed)+len(h.store.released) != 0 {
		t.Fatalf("calls %v: a lost lease records nothing", h.store.calls)
	}
}

func TestProcessGivesTheTaskBackWhenTheWorkerStops(t *testing.T) {
	h := newHarness(t, Options{})
	h.worker.extractor = &fakeExtractor{block: true}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(20 * time.Millisecond)
		cancel()
	}()
	h.worker.Process(ctx, testTask(t, 0))
	if len(h.store.released) != 1 || h.store.released[0] != 0 {
		t.Fatalf("released %v, want the task back at once", h.store.released)
	}
}

func TestRunProcessesTheDueTasks(t *testing.T) {
	h := newHarness(t, Options{})
	h.extractor.text = text([]Paragraph{{Text: "Body."}})
	h.store.tasks = []Task{testTask(t, 0), testTask(t, 0)}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { done <- h.worker.Run(ctx) }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		h.store.mu.Lock()
		completed := len(h.store.completed)
		h.store.mu.Unlock()
		if completed == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("completed %d of 2 tasks", completed)
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestBackoff(t *testing.T) {
	for failures, want := range map[int]time.Duration{1: time.Minute, 2: 2 * time.Minute, 3: 4 * time.Minute, 20: time.Hour} {
		if got := Backoff(failures, time.Hour, 0); got != want {
			t.Fatalf("Backoff(%d) = %v, want %v", failures, got, want)
		}
	}
	if got := Backoff(1, time.Hour, 0.999); got <= 48*time.Second || got > time.Minute {
		t.Fatalf("jitter takes %v, want at most a fifth", time.Minute-got)
	}
}

// inactiveAfter is a store whose source is paused after n checks.
type inactiveAfter struct {
	*fakeStore
	n int
}

func (s *inactiveAfter) Begin(ctx context.Context, task Task) error {
	s.n--
	if s.n < 0 {
		return ErrInactive
	}
	return s.fakeStore.Begin(ctx, task)
}

func TestProcessStopsWhenTheSourceIsPausedDuringTheTask(t *testing.T) {
	for stage, checks := range map[string]int{"before the embedding": 1, "before the write": 2} {
		t.Run(stage, func(t *testing.T) {
			h := newHarness(t, Options{})
			h.extractor.text = text([]Paragraph{{Text: canary}})
			store := &inactiveAfter{fakeStore: h.store, n: checks}
			h.worker.store = store
			h.worker.Process(context.Background(), testTask(t, 0))
			embedded := len(h.embedder.texts)
			if len(h.index.applied) != 0 || len(h.store.completed) != 0 || len(h.store.released) != 1 {
				t.Fatalf("applied %d, completed %d, released %v: a paused source stops its task", len(h.index.applied), len(h.store.completed), h.store.released)
			}
			if stage == "before the embedding" && embedded != 0 {
				t.Fatal("a paused source had its text embedded")
			}
		})
	}
}

func TestProcessClearsADocumentThatFailsABuild(t *testing.T) {
	for _, tc := range []struct {
		name    string
		serving bool
		cleared bool
	}{{"build task", false, true}, {"served task", true, false}} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, Options{})
			h.worker.extractor = &fakeExtractor{err: DocumentError{ReasonUnsupportedFormat}}
			task := testTask(t, 0)
			task.Serving = tc.serving
			h.worker.Process(context.Background(), task)
			cleared := len(h.index.applied) == 1 && len(h.index.applied[0].Passages) == 0
			if cleared != tc.cleared || len(h.store.failed) != 1 {
				t.Fatalf("applied %+v, failed %v: cleared=%t, want %t", h.index.applied, h.store.failed, cleared, tc.cleared)
			}
		})
	}
}
