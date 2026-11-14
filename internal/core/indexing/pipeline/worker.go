package pipeline

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"strings"
	"sync"
	"time"

	"github.com/beewii/rag/internal/core/indexing/domain"
	"github.com/beewii/rag/internal/core/indexing/port/driven"
)

const (
	firstBackoff = time.Minute
	// releaseTimeout bounds giving a lease back after the worker stopped.
	releaseTimeout = 5 * time.Second
)

// Options are the limits of a worker.
type Options struct {
	// Concurrency bounds the tasks this worker runs at once, and
	// TenantConcurrency the tasks of one tenant all workers run at once.
	Concurrency, TenantConcurrency int
	// Lease is how long a claim lasts without a renewal; the worker renews it
	// every third of its length.
	Lease time.Duration
	// MaxAttempts bounds the attempts of a task whose failure can change.
	MaxAttempts int
	// MaxBackoff caps the delay after a failure, and the pause of the claims
	// after an outage of the embedding service.
	MaxBackoff time.Duration
	// MaxPassages bounds the passages of one document.
	MaxPassages int
	// Poll is the wait before looking again when nothing is due.
	Poll time.Duration
}

// Worker indexes the due tasks: for one task it extracts the revision of
// its entry, chunks the text, embeds the passages and writes them, fenced by
// the task, to the index of the profile.
type Worker struct {
	store     Store
	extractor Extractor
	embedder  driven.Embedder
	index     driven.Index
	profiles  map[int]domain.Profile
	storages  []int
	logger    *slog.Logger
	options   Options
	now       func() time.Time
	jitter    func() float64

	mu sync.Mutex
	// pausedUntil stops the claims after an outage of the embedding
	// service, for a delay that doubles with each outage in a row.
	pausedUntil time.Time
	outages     int
}

// NewWorker builds a worker for the profiles in use. The store decides which
// profile each organization serves, and so sets the content state of its
// catalog.
func NewWorker(store Store, extractor Extractor, embedder driven.Embedder, index driven.Index, profiles []domain.Profile, logger *slog.Logger, options Options) (*Worker, error) {
	if store == nil || extractor == nil || embedder == nil || index == nil {
		return nil, errors.New("indexing needs a store, an extractor, an embedder and an index")
	}
	if options.Lease <= 0 || options.MaxBackoff <= 0 || options.Poll <= 0 {
		return nil, errors.New("indexing durations must be positive")
	}
	if options.Concurrency < 1 || options.TenantConcurrency < 1 || options.TenantConcurrency > options.Concurrency ||
		options.MaxAttempts < 1 || options.MaxPassages < 1 {
		return nil, errors.New("indexing bounds must be positive, the concurrency bounding the tenant concurrency")
	}
	w := &Worker{
		store: store, extractor: extractor, embedder: embedder, index: index, profiles: map[int]domain.Profile{},
		logger: logger, options: options, now: time.Now, jitter: rand.Float64,
	}
	for _, profile := range profiles {
		if err := profile.Validate(); err != nil {
			return nil, err
		}
		w.profiles[profile.Storage] = profile
		w.storages = append(w.storages, profile.Storage)
	}
	if len(w.profiles) == 0 {
		return nil, errors.New("indexing needs a profile")
	}
	if w.logger == nil {
		w.logger = slog.Default()
	}
	return w, nil
}

// Run claims due tasks until ctx ends, running at most Concurrency of them at
// once. It then waits for the tasks in flight, which give their lease back.
func (w *Worker) Run(ctx context.Context) error {
	slots := make(chan struct{}, w.options.Concurrency)
	var running sync.WaitGroup
	defer running.Wait()
	for {
		if wait := w.pause(); wait > 0 {
			if !sleep(ctx, wait) {
				return nil
			}
			continue
		}
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			return nil
		}
		task, err := w.store.Claim(ctx, w.storages, w.options.Lease, w.options.TenantConcurrency)
		if err != nil {
			<-slots
			if ctx.Err() != nil {
				return nil
			}
			if !errors.Is(err, ErrNothingDue) {
				w.logger.ErrorContext(ctx, "indexing claim failed", "error", err)
			}
			if !sleep(ctx, w.options.Poll) {
				return nil
			}
			continue
		}
		running.Go(func() {
			defer func() { <-slots }()
			w.Process(ctx, task)
		})
	}
}

func sleep(ctx context.Context, wait time.Duration) bool {
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func (w *Worker) pause() time.Duration {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.pausedUntil.Sub(w.now())
}

// outage pauses the claims of this worker after a failure of the embedding
// service, one minute doubled with each outage in a row, capped.
func (w *Worker) outage() time.Duration {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.outages++
	delay := Backoff(w.outages, w.options.MaxBackoff, w.jitter())
	w.pausedUntil = w.now().Add(delay)
	return delay
}

func (w *Worker) recovered() {
	w.mu.Lock()
	w.outages = 0
	w.mu.Unlock()
}

// Backoff is the delay before the next attempt after failures: one minute,
// doubled at each failure, capped at limit. jitter, in [0, 1), takes up to a
// fifth off the delay.
func Backoff(failures int, limit time.Duration, jitter float64) time.Duration {
	delay := firstBackoff
	for i := 1; i < failures && delay < limit; i++ {
		delay *= 2
	}
	delay = min(delay, limit)
	jitter = min(max(jitter, 0), 1)
	return delay - time.Duration(float64(delay)*jitter/5)
}

// Process runs one task to its end. The lease is renewed every third of its
// length; a renewal that fails stops the task.
func (w *Worker) Process(ctx context.Context, task Task) {
	profile, ok := w.profiles[task.Storage]
	if !ok {
		w.release(ctx, task, w.options.MaxBackoff)
		return
	}
	log := w.logger.With("task_id", task.ID, "entry_id", task.EntryID, "profile", profile.ID())
	// The deferred cancel runs first and ends the renewals waited for.
	var renewing sync.WaitGroup
	defer renewing.Wait()
	taskCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	renewing.Go(func() { w.keepLease(taskCtx, cancel, task, log) })

	started := w.now()
	passages, tokens, err := w.run(taskCtx, task, profile)
	w.finish(ctx, taskCtx, task, log, err)
	if err == nil {
		log.InfoContext(ctx, "document indexed", "passages", passages, "tokens", tokens, "duration_ms", w.now().Sub(started).Milliseconds())
	}
}

func (w *Worker) keepLease(ctx context.Context, cancel context.CancelFunc, task Task, log *slog.Logger) {
	ticker := time.NewTicker(max(w.options.Lease/3, time.Millisecond))
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := w.store.Renew(ctx, task); err != nil {
				if ctx.Err() == nil {
					log.WarnContext(ctx, "indexing lease lost", "error", err)
				}
				cancel()
				return
			}
		}
	}
}

// run runs the stages of one task and returns the passages written and
// the tokens embedded.
func (w *Worker) run(ctx context.Context, task Task, profile domain.Profile) (int, int64, error) {
	if err := w.store.Begin(ctx, task); err != nil {
		return 0, 0, err
	}
	text, err := w.extractor.Extract(ctx, task.Scope, task.SourceID, task.EntryID, task.Revision)
	if err != nil {
		return 0, 0, err
	}
	passages, err := Chunk(text, profile.Chunking, w.options.MaxPassages)
	if errors.Is(err, ErrTooManyPassages) {
		return 0, 0, DocumentError{Reason: ReasonTooManyPassages}
	}
	if err != nil {
		return 0, 0, err
	}
	// The source or its owners may have been paused since: the stages that
	// send or write content check again, and the task stops at the first.
	if err := w.store.Begin(ctx, task); err != nil {
		return 0, 0, err
	}
	tokens, err := w.embed(ctx, profile, passages)
	if err != nil {
		return 0, 0, err
	}
	if err := w.store.Begin(ctx, task); err != nil {
		return 0, 0, err
	}
	document := domain.Document{ID: task.EntryID, Passages: passages}
	if err := w.index.Apply(ctx, task.Scope, profile, task.Fence(), document); err != nil {
		return 0, 0, err
	}
	if err := w.store.Complete(ctx, task, len(passages)); err != nil {
		return 0, 0, err
	}
	w.recovered()
	return len(passages), tokens, nil
}

// embed gives every passage its vector, embedding each distinct text once,
// before any index write and outside every transaction.
func (w *Worker) embed(ctx context.Context, profile domain.Profile, passages []domain.Passage) (int64, error) {
	if len(passages) == 0 {
		return 0, nil
	}
	positions := map[string]int{}
	var texts []string
	for _, passage := range passages {
		text := strings.TrimSpace(passage.Text)
		if _, seen := positions[text]; !seen {
			positions[text] = len(texts)
			texts = append(texts, text)
		}
	}
	embedded, err := w.embedder.Embed(ctx, profile.Model, texts)
	if err != nil {
		return 0, err
	}
	if len(embedded.Vectors) != len(texts) {
		return 0, fmt.Errorf("%w: %d vectors for %d texts", domain.ErrEmbeddingMisconfigured, len(embedded.Vectors), len(texts))
	}
	for i := range passages {
		passages[i].Vector = embedded.Vectors[positions[strings.TrimSpace(passages[i].Text)]]
	}
	return embedded.Tokens, nil
}

// finish records how a task ended. Its errors never quote a text: they come
// from the ports, which classify them.
func (w *Worker) finish(ctx, taskCtx context.Context, task Task, log *slog.Logger, err error) {
	var document DocumentError
	switch {
	case err == nil:
	case ctx.Err() != nil:
		// The worker stops: the task is given back at once.
		w.release(ctx, task, 0)
	case taskCtx.Err() != nil, errors.Is(err, ErrLeaseLost), errors.Is(err, ErrStale), errors.Is(err, ErrGone),
		errors.Is(err, domain.ErrFenced), errors.Is(err, domain.ErrOwnerDeleted):
		// Another revision, another worker, a removal or a purge owns what
		// follows.
		log.InfoContext(ctx, "indexing task ended", "outcome", outcomeOf(err))
	case errors.Is(err, ErrInactive):
		w.release(ctx, task, w.options.MaxBackoff)
	case errors.As(err, &document):
		w.fail(ctx, task, document.Reason, log)
	case errors.Is(err, domain.ErrEmbeddingRefused):
		w.fail(ctx, task, ReasonEmbeddingRefused, log)
	case errors.Is(err, domain.ErrEmbeddingMisconfigured):
		delay := w.outage()
		log.ErrorContext(ctx, "embedding service misconfigured; indexing paused", "error", err, "pause_ms", delay.Milliseconds())
		w.release(ctx, task, 0)
	case errors.Is(err, domain.ErrEmbeddingUnavailable):
		delay := w.outage()
		log.WarnContext(ctx, "embedding service unavailable; indexing paused", "error", err, "pause_ms", delay.Milliseconds())
		w.release(ctx, task, 0)
	default:
		// A failure of the deployment, such as a store error or a credential
		// key the deployment lacks, is never recorded on the document: the
		// task is retried after its lease, with no attempt counted.
		log.ErrorContext(ctx, "indexing task failed", "error", err)
	}
}

func outcomeOf(err error) string {
	switch {
	case errors.Is(err, ErrStale):
		return "stale"
	case errors.Is(err, ErrGone):
		return "gone"
	case errors.Is(err, domain.ErrOwnerDeleted):
		return "owner_deleted"
	default:
		return "lease_lost"
	}
}

func (w *Worker) fail(ctx context.Context, task Task, reason Reason, log *slog.Logger) {
	final := reason.Final() || task.Attempts+1 >= w.options.MaxAttempts
	delay := Backoff(task.Attempts+1, w.options.MaxBackoff, w.jitter())
	if final && !task.Serving {
		// A document that fails a build leaves the index of that profile,
		// which may hold passages of an earlier build, so that it leaves
		// search at the switch. The served index keeps what it holds.
		if profile, ok := w.profiles[task.Storage]; ok {
			if err := w.index.Apply(ctx, task.Scope, profile, task.Fence(), domain.Document{ID: task.EntryID}); err != nil {
				if !errors.Is(err, domain.ErrFenced) {
					log.ErrorContext(ctx, "failed document not cleared from the profile it builds", "error", err)
				}
				return
			}
		}
	}
	if err := w.store.Fail(ctx, task, reason, final, delay); err != nil {
		if !errors.Is(err, ErrLeaseLost) {
			log.ErrorContext(ctx, "indexing failure not recorded", "error", err)
		}
		return
	}
	log.WarnContext(ctx, "document not indexed", "reason", reason, "final", final, "attempts", task.Attempts+1)
}

func (w *Worker) release(ctx context.Context, task Task, delay time.Duration) {
	releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), releaseTimeout)
	defer cancel()
	if err := w.store.Release(releaseCtx, task, delay); err != nil && !errors.Is(err, ErrLeaseLost) {
		w.logger.ErrorContext(ctx, "indexing lease not released", "task_id", task.ID, "error", err)
	}
}
