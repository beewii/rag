package extraction

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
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
	testTenant = "95000000-0000-4000-8000-0000000000a0"
	testOrg    = "95000000-0000-4000-8000-0000000000a1"
	testSource = "95000000-0000-4000-8000-0000000000a2"
	testEntry  = "95000000-0000-4000-8000-0000000000a3"
	// The content, path and secret of the test document: none may reach a
	// log or an error.
	secretContent = "salary of Ada Lovelace: 4242"
	secretPath    = "hr/salaries-ada.txt"
	secretKey     = "s3cr3t-key"
)

type fakeEntries struct {
	mu       sync.Mutex
	entry    catalog.Entry
	err      error
	recorded []catalog.Extraction
	stale    bool
}

func (f *fakeEntries) Get(context.Context, domain.Scope, string, string) (catalog.Entry, error) {
	return f.entry, f.err
}

func (f *fakeEntries) RecordExtraction(_ context.Context, _ domain.Scope, _, _ string, revision int64, outcome catalog.Extraction) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.stale || revision != f.entry.Revision {
		return catalog.ErrStaleRevision
	}
	if err := outcome.Validate(); err != nil {
		return err
	}
	f.recorded = append(f.recorded, outcome)
	return nil
}

type fakeSources struct {
	sealed credential.Sealed
	err    error
	getErr error
}

func (f fakeSources) Get(context.Context, domain.Scope, string) (domain.Source, error) {
	return domain.Source{ID: testSource, Provider: domain.ProviderS3, Name: "Archives", State: domain.StateActive,
		S3: &domain.S3Location{Endpoint: "https://s3.example", Bucket: "archives"}}, f.getErr
}

func (f fakeSources) LoadCredential(context.Context, domain.Scope, string) (credential.Sealed, error) {
	return f.sealed, f.err
}

// trackedReader records that it was closed, and can block until its
// context ends.
type trackedReader struct {
	io.Reader
	ctx    context.Context
	block  bool
	closed atomic.Bool
}

func (r *trackedReader) Read(buffer []byte) (int, error) {
	if r.block {
		<-r.ctx.Done()
		return 0, r.ctx.Err()
	}
	return r.Reader.Read(buffer)
}

func (r *trackedReader) Close() error {
	r.closed.Store(true)
	return nil
}

type fakeConnector struct {
	mu      sync.Mutex
	content string
	openErr error
	block   bool
	opened  []*trackedReader
	items   []string
}

func (c *fakeConnector) Capabilities() domain.Capabilities { return domain.Capabilities{} }
func (c *fakeConnector) Test(context.Context, domain.Scope, domain.Source, domain.Credential) domain.TestOutcome {
	return domain.TestSucceeded
}
func (c *fakeConnector) Discover(context.Context, domain.Scope, domain.Source, domain.Credential, string, int) (domain.Page, error) {
	return domain.Page{}, errors.New("not used")
}

func (c *fakeConnector) Open(ctx context.Context, _ domain.Scope, _ domain.Source, secret domain.Credential, itemID string) (io.ReadCloser, error) {
	if secret.S3 == nil || secret.S3.SecretAccessKey != secretKey {
		return nil, errors.New("credential not opened")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.items = append(c.items, itemID)
	if c.openErr != nil {
		return nil, c.openErr
	}
	reader := &trackedReader{Reader: strings.NewReader(c.content), ctx: ctx, block: c.block}
	c.opened = append(c.opened, reader)
	return reader, nil
}

func (c *fakeConnector) allClosed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, reader := range c.opened {
		if !reader.closed.Load() {
			return false
		}
	}
	return true
}

// textExtractor reads its whole input, as the extractors of whole files do.
type textExtractor struct {
	err   error
	ocr   bool
	calls atomic.Int32
	// running counts the extractions in flight, most the highest count.
	running, most atomic.Int32
	hold          chan struct{}
}

func (e *textExtractor) Extract(ctx context.Context, content io.Reader, limits Limits) (Text, error) {
	e.calls.Add(1)
	now := e.running.Add(1)
	defer e.running.Add(-1)
	for {
		most := e.most.Load()
		if now <= most || e.most.CompareAndSwap(most, now) {
			break
		}
	}
	if e.hold != nil {
		select {
		case <-e.hold:
		case <-ctx.Done():
			return Text{}, ctx.Err()
		}
	}
	data, err := io.ReadAll(content)
	if err != nil {
		return Text{}, err
	}
	if e.err != nil {
		return Text{}, e.err
	}
	if limits.MaxExpanded < limits.MaxBytes {
		return Text{}, errors.New("limits not passed")
	}
	return Text{Pages: []Page{{Paragraphs: []Paragraph{{Text: string(data)}}}}, OCR: e.ocr}, nil
}

type harness struct {
	pipeline  *Pipeline
	entries   *fakeEntries
	connector *fakeConnector
	extractor *textExtractor
	logs      *bytes.Buffer
	attempt   Attempt
}

func newHarness(t *testing.T, options Options) *harness {
	t.Helper()
	scope, err := domain.NewScope(testTenant, testOrg)
	if err != nil {
		t.Fatal(err)
	}
	keyring, err := credential.NewKeyring("test", map[string][]byte{"test": []byte(strings.Repeat("k", 32))})
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := keyring.Seal(scope, testSource, domain.Credential{Provider: domain.ProviderS3, S3: &domain.S3Credential{AccessKeyID: "AKIA", SecretAccessKey: secretKey}})
	if err != nil {
		t.Fatal(err)
	}
	if options.Limits == (Limits{}) {
		options.Limits = Limits{MaxBytes: 1024, MaxExpanded: 4096}
	}
	if options.Timeout == 0 {
		options.Timeout = time.Minute
	}
	if options.Concurrency == 0 {
		options.Concurrency = 2
	}
	h := &harness{
		entries: &fakeEntries{entry: catalog.Entry{ID: testEntry, SourceID: testSource, ProviderID: secretPath, Name: "salaries-ada.txt", Path: secretPath,
			ContentType: "text/plain; charset=utf-8", Size: 3, Revision: 7, Extraction: catalog.Extraction{State: catalog.ExtractionPending}}},
		connector: &fakeConnector{content: secretContent},
		extractor: &textExtractor{},
		logs:      &bytes.Buffer{},
		attempt:   Attempt{Scope: scope, SourceID: testSource, EntryID: testEntry, Revision: 7},
	}
	router := NewRouter(Route{Format: "text", Extractor: h.extractor, MediaTypes: []string{"text/plain"}, Extensions: []string{".txt"}})
	h.pipeline, err = NewPipeline(h.entries, fakeSources{sealed: sealed}, keyring, map[domain.Provider]driven.Connector{domain.ProviderS3: h.connector}, router,
		slog.New(slog.NewJSONHandler(h.logs, &slog.HandlerOptions{Level: slog.LevelDebug})), options)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// private checks that the logs hold no content, path or secret.
func (h *harness) private(t *testing.T, errs ...error) {
	t.Helper()
	exposed := h.logs.String()
	for _, err := range errs {
		if err != nil {
			exposed += err.Error()
		}
	}
	for _, value := range []string{secretContent, "Ada", secretPath, secretKey} {
		if strings.Contains(exposed, value) {
			t.Fatalf("logs or errors hold %q:\n%s", value, exposed)
		}
	}
}

func (h *harness) only(t *testing.T, want catalog.Extraction) {
	t.Helper()
	if len(h.entries.recorded) != 1 || h.entries.recorded[0] != want {
		t.Fatalf("recorded = %+v, want %+v", h.entries.recorded, want)
	}
}

func TestProcessExtractsTheTextAndRecordsTheOutcome(t *testing.T) {
	h := newHarness(t, Options{})
	h.extractor.ocr = true
	text, outcome, err := h.pipeline.Process(t.Context(), h.attempt)
	if err != nil {
		t.Fatal(err)
	}
	if len(text.Pages) != 1 || text.Pages[0].Paragraphs[0].Text != secretContent || !text.OCR {
		t.Fatalf("text = %+v", text)
	}
	want := catalog.Extraction{State: catalog.ExtractionExtracted, OCR: true}
	if outcome != want {
		t.Fatalf("outcome = %+v", outcome)
	}
	h.only(t, want)
	if len(h.connector.items) != 1 || h.connector.items[0] != secretPath || !h.connector.allClosed() {
		t.Fatalf("opened %v, all closed %t", h.connector.items, h.connector.allClosed())
	}
	if !strings.Contains(h.logs.String(), `"format":"text"`) || !strings.Contains(h.logs.String(), testEntry) {
		t.Fatalf("logs = %s", h.logs.String())
	}
	h.private(t)
}

func TestAnUnsupportedFormatIsRecordedWithoutAnyRead(t *testing.T) {
	h := newHarness(t, Options{})
	h.entries.entry.ContentType, h.entries.entry.Path = "application/vnd.ms-excel", "hr/salaries.xls"
	text, outcome, err := h.pipeline.Process(t.Context(), h.attempt)
	want := catalog.Extraction{State: catalog.ExtractionUnsupported, Reason: catalog.ReasonUnsupportedFormat}
	if err != nil || outcome != want || len(text.Pages) != 0 {
		t.Fatalf("outcome = %+v, %v", outcome, err)
	}
	h.only(t, want)
	if len(h.connector.items) != 0 {
		t.Fatal("an unsupported document was read")
	}
}

func TestTheSizeBoundIsTheBytesRead(t *testing.T) {
	for _, tc := range []struct {
		name    string
		content string
		want    catalog.Extraction
	}{
		{"at the bound", strings.Repeat("a", 1024), catalog.Extraction{State: catalog.ExtractionExtracted}},
		{"one byte over", strings.Repeat("a", 1025), catalog.Extraction{State: catalog.ExtractionFailed, Reason: catalog.ReasonTooLarge}},
		{"far over", strings.Repeat("a", 1<<20), catalog.Extraction{State: catalog.ExtractionFailed, Reason: catalog.ReasonTooLarge}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, Options{})
			// The catalog says three bytes: the bound applies to what is read.
			h.connector.content = tc.content
			text, outcome, err := h.pipeline.Process(t.Context(), h.attempt)
			if err != nil || outcome != tc.want {
				t.Fatalf("outcome = %+v, %v", outcome, err)
			}
			if tc.want.State != catalog.ExtractionExtracted && len(text.Pages) != 0 {
				t.Fatal("a refused document returned text")
			}
			h.only(t, tc.want)
			if !h.connector.allClosed() {
				t.Fatal("the stream was left open")
			}
		})
	}
}

type classified struct{ outcome domain.TestOutcome }

func (c classified) Error() string               { return "provider said: " + secretPath + " is private" }
func (c classified) Outcome() domain.TestOutcome { return c.outcome }

func TestAFailureIsRecordedWithItsClassOnly(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*harness)
		want catalog.ExtractionReason
	}{
		{"connector refused", func(h *harness) { h.connector.openErr = classified{domain.TestPermissionMissing} }, catalog.ReasonPermissionMissing},
		{"document gone", func(h *harness) { h.connector.openErr = classified{domain.TestLocationMissing} }, catalog.ReasonLocationMissing},
		{"unreachable", func(h *harness) { h.connector.openErr = classified{domain.TestUnreachable} }, catalog.ReasonUnreachable},
		{"corrupted", func(h *harness) { h.extractor.err = ErrCorrupted }, catalog.ReasonCorrupted},
		{"expands too much", func(h *harness) { h.extractor.err = ErrTooLarge }, catalog.ReasonTooLarge},
		{"too many pages", func(h *harness) { h.extractor.err = ErrTooManyPages }, catalog.ReasonTooManyPages},
		{"no OCR model", func(h *harness) { h.extractor.err = ErrOCRUnavailable }, catalog.ReasonOCRUnavailable},
		{"anything else", func(h *harness) { h.extractor.err = errors.New("unexpected") }, catalog.ReasonFailed},
		{"no credential", func(h *harness) { h.pipeline.sources = fakeSources{err: domain.ErrCredentialMissing} }, catalog.ReasonCredentialMissing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, Options{})
			tc.edit(h)
			text, outcome, err := h.pipeline.Process(t.Context(), h.attempt)
			want := catalog.Extraction{State: catalog.ExtractionFailed, Reason: tc.want}
			if err != nil || outcome != want || len(text.Pages) != 0 {
				t.Fatalf("outcome = %+v, %v", outcome, err)
			}
			h.only(t, want)
			if !h.connector.allClosed() {
				t.Fatal("the stream was left open")
			}
			h.private(t, err)
		})
	}
}

func TestAFailureOfTheDeploymentIsReturnedNotRecorded(t *testing.T) {
	database := errors.New("connection refused")
	for _, tc := range []struct {
		name string
		edit func(*harness)
		want error
	}{
		{"source unreadable", func(h *harness) { h.pipeline.sources = fakeSources{getErr: database} }, database},
		{"source removed", func(h *harness) { h.pipeline.sources = fakeSources{getErr: domain.ErrNotFound} }, domain.ErrNotFound},
		{"credential unreadable from the store", func(h *harness) { h.pipeline.sources = fakeSources{err: database} }, database},
		{"provider not served", func(h *harness) { h.pipeline.connectors = nil }, domain.ErrProviderUnavailable},
		{"no credential key", func(h *harness) { h.pipeline.keyring = nil }, domain.ErrCredentialUnavailable},
		{"a key the deployment lacks", func(h *harness) {
			h.pipeline.sources = fakeSources{sealed: credential.Sealed{Version: 1, KeyID: "retired"}}
		}, domain.ErrCredentialUnreadable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, Options{})
			tc.edit(h)
			_, outcome, err := h.pipeline.Process(t.Context(), h.attempt)
			if !errors.Is(err, tc.want) || outcome != (catalog.Extraction{}) || len(h.entries.recorded) != 0 {
				t.Fatalf("err = %v, outcome = %+v, recorded = %+v", err, outcome, h.entries.recorded)
			}
		})
	}
}

// A connector that could not ask what serves its provider, as a plugin
// disabled for the tenant, says nothing of the document: the entry keeps
// its outcome, and the same unchanged document is extracted once the
// provider is served again.
func TestAProviderThatWasNotAskedIsNotBlamedOnTheDocument(t *testing.T) {
	h := newHarness(t, Options{})
	h.connector.openErr = fmt.Errorf("plugin open: %w", domain.ErrProviderUnavailable)
	_, outcome, err := h.pipeline.Process(t.Context(), h.attempt)
	if !errors.Is(err, domain.ErrProviderUnavailable) || outcome != (catalog.Extraction{}) || len(h.entries.recorded) != 0 {
		t.Fatalf("err = %v, outcome = %+v, recorded = %+v", err, outcome, h.entries.recorded)
	}
	h.connector.openErr = nil
	_, outcome, err = h.pipeline.Process(t.Context(), h.attempt)
	want := catalog.Extraction{State: catalog.ExtractionExtracted}
	if err != nil || outcome != want {
		t.Fatalf("after the provider is back: outcome = %+v, %v", outcome, err)
	}
	h.only(t, want)
}

func TestADocumentPastItsTimeoutFails(t *testing.T) {
	h := newHarness(t, Options{Timeout: 20 * time.Millisecond})
	h.connector.block = true
	_, outcome, err := h.pipeline.Process(t.Context(), h.attempt)
	want := catalog.Extraction{State: catalog.ExtractionFailed, Reason: catalog.ReasonTimeout}
	if err != nil || outcome != want {
		t.Fatalf("outcome = %+v, %v", outcome, err)
	}
	h.only(t, want)
	if !h.connector.allClosed() {
		t.Fatal("the stream was left open")
	}
}

func TestAnInterruptedExtractionRecordsNothingAndIsReadAgain(t *testing.T) {
	h := newHarness(t, Options{})
	h.connector.block = true
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error)
	go func() {
		_, _, err := h.pipeline.Process(ctx, h.attempt)
		done <- err
	}()
	for {
		h.connector.mu.Lock()
		opened := len(h.connector.opened)
		h.connector.mu.Unlock()
		if opened == 1 {
			break
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("interrupted extraction = %v", err)
	}
	if len(h.entries.recorded) != 0 || !h.connector.allClosed() {
		t.Fatalf("recorded = %+v, closed %t", h.entries.recorded, h.connector.allClosed())
	}
	// Nothing was kept: the next attempt reads the source again.
	h.connector.block = false
	text, _, err := h.pipeline.Process(t.Context(), h.attempt)
	if err != nil || text.Pages[0].Paragraphs[0].Text != secretContent || len(h.connector.items) != 2 {
		t.Fatalf("retry = %+v, %v, reads %d", text, err, len(h.connector.items))
	}
}

func TestAChangedEntryRecordsNothing(t *testing.T) {
	h := newHarness(t, Options{})
	h.attempt.Revision = 6
	if _, _, err := h.pipeline.Process(t.Context(), h.attempt); !errors.Is(err, ErrStale) || len(h.connector.items) != 0 {
		t.Fatalf("stale attempt = %v, reads %d", err, len(h.connector.items))
	}
	// The content changes while it is extracted.
	h.attempt.Revision = 7
	h.entries.stale = true
	text, _, err := h.pipeline.Process(t.Context(), h.attempt)
	if !errors.Is(err, ErrStale) || len(text.Pages) != 0 || len(h.entries.recorded) != 0 {
		t.Fatalf("changed during extraction = %+v, %v", text, err)
	}
	h.entries.err = domain.ErrNotFound
	if _, _, err := h.pipeline.Process(t.Context(), h.attempt); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("removed entry = %v", err)
	}
}

func TestProcessNeverExceedsItsConcurrency(t *testing.T) {
	h := newHarness(t, Options{Concurrency: 2})
	h.extractor.hold = make(chan struct{})
	var group sync.WaitGroup
	for range 5 {
		group.Go(func() {
			if _, _, err := h.pipeline.Process(t.Context(), h.attempt); err != nil {
				t.Error(err)
			}
		})
	}
	for h.extractor.running.Load() < 2 {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond)
	if most := h.extractor.most.Load(); most != 2 {
		t.Fatalf("extractions at once = %d, want 2", most)
	}
	close(h.extractor.hold)
	group.Wait()
	if h.extractor.calls.Load() != 5 {
		t.Fatalf("extractions = %d", h.extractor.calls.Load())
	}

	// A caller that gives up waiting for a slot records nothing.
	full := newHarness(t, Options{Concurrency: 1})
	full.extractor.hold = make(chan struct{})
	go func() { _, _, _ = full.pipeline.Process(t.Context(), full.attempt) }()
	for full.extractor.running.Load() < 1 {
		time.Sleep(time.Millisecond)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
	defer cancel()
	if _, _, err := full.pipeline.Process(ctx, full.attempt); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("waiting caller = %v", err)
	}
	close(full.extractor.hold)
}

// No extraction writes a file: not on success, not on a failure, not when
// interrupted.
func TestNoFileRemainsAfterAnyExtraction(t *testing.T) {
	temporary, working := t.TempDir(), t.TempDir()
	t.Setenv("TMPDIR", temporary)
	t.Chdir(working)
	h := newHarness(t, Options{})
	if _, _, err := h.pipeline.Process(t.Context(), h.attempt); err != nil {
		t.Fatal(err)
	}
	h.extractor.err = ErrCorrupted
	if _, _, err := h.pipeline.Process(t.Context(), h.attempt); err != nil {
		t.Fatal(err)
	}
	h.extractor.err, h.connector.block = nil, true
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
	defer cancel()
	if _, _, err := h.pipeline.Process(ctx, h.attempt); err == nil {
		t.Fatal("the interrupted extraction succeeded")
	}
	for _, dir := range []string{temporary, working} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 0 {
			t.Fatalf("%s holds %d entries after extraction", dir, len(entries))
		}
	}
	h.private(t)
}

func TestNewPipelineRefusesUnusableBounds(t *testing.T) {
	h := newHarness(t, Options{})
	for _, options := range []Options{
		{Limits: Limits{MaxBytes: 0, MaxExpanded: 10}, Timeout: time.Second, Concurrency: 1},
		{Limits: Limits{MaxBytes: 10, MaxExpanded: 5}, Timeout: time.Second, Concurrency: 1},
		{Limits: Limits{MaxBytes: 10, MaxExpanded: 10}, Timeout: 0, Concurrency: 1},
		{Limits: Limits{MaxBytes: 10, MaxExpanded: 10}, Timeout: time.Second, Concurrency: 0},
	} {
		if _, err := NewPipeline(h.entries, fakeSources{}, nil, nil, NewRouter(), nil, options); err == nil {
			t.Errorf("options %+v accepted", options)
		}
	}
}
