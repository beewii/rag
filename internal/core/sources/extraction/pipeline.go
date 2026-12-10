package extraction

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"time"

	"github.com/beewii/rag/internal/core/sources/catalog"
	"github.com/beewii/rag/internal/core/sources/credential"
	"github.com/beewii/rag/internal/core/sources/domain"
	"github.com/beewii/rag/internal/core/sources/port/driven"
)

// Entries reads the entry an attempt extracts and keeps its outcome.
type Entries interface {
	Get(ctx context.Context, scope domain.Scope, sourceID, entryID string) (catalog.Entry, error)
	// RecordExtraction keeps the outcome of revision; a content changed
	// since is catalog.ErrStaleRevision.
	RecordExtraction(ctx context.Context, scope domain.Scope, sourceID, entryID string, revision int64, outcome catalog.Extraction) error
}

// Sources reads the source of an entry and loads its sealed credential.
type Sources interface {
	Get(ctx context.Context, scope domain.Scope, id string) (domain.Source, error)
	credential.Loader
}

// Options bound the extractions of one process.
type Options struct {
	Limits Limits
	// Timeout bounds one document, from the opening of its stream.
	Timeout time.Duration
	// Concurrency bounds the documents extracted at once.
	Concurrency int
}

// Attempt names the revision of an entry to extract.
type Attempt struct {
	Scope    domain.Scope
	SourceID string
	EntryID  string
	Revision int64
}

// Pipeline extracts the text of catalog entries.
type Pipeline struct {
	entries    Entries
	sources    Sources
	keyring    *credential.Keyring
	connectors map[domain.Provider]driven.Connector
	router     *Router
	logger     *slog.Logger
	options    Options
	slots      chan struct{}
}

// NewPipeline builds the extraction step. A nil keyring is a deployment
// without a credential key: every extraction then returns
// domain.ErrCredentialUnavailable and records nothing.
func NewPipeline(entries Entries, sources Sources, keyring *credential.Keyring, connectors map[domain.Provider]driven.Connector, router *Router, logger *slog.Logger, options Options) (*Pipeline, error) {
	if entries == nil || sources == nil || router == nil {
		return nil, errors.New("extraction needs entries, sources and a router")
	}
	if options.Limits.MaxBytes < 1 || options.Limits.MaxExpanded < options.Limits.MaxBytes || options.Timeout <= 0 || options.Concurrency < 1 {
		return nil, errors.New("extraction needs positive bounds, the expansion bound at least the size bound")
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &Pipeline{entries: entries, sources: sources, keyring: keyring, connectors: connectors, router: router, logger: logger,
		options: options, slots: make(chan struct{}, options.Concurrency)}, nil
}

// Process extracts one revision of an entry and records its outcome. It
// returns the text of an extracted entry, to be handed on in memory, and the
// outcome recorded, with a nil error also when that outcome is unsupported
// or failed: the outcome is the result. An attempt whose entry changed is
// ErrStale, an entry or a source that left the catalog domain.ErrNotFound,
// an attempt its caller canceled the error of ctx, and a failure of the
// deployment rather than of the document, such as a store error or a
// provider no connector serves, that error: none records anything.
func (p *Pipeline) Process(ctx context.Context, attempt Attempt) (Text, catalog.Extraction, error) {
	select {
	case p.slots <- struct{}{}:
	case <-ctx.Done():
		return Text{}, catalog.Extraction{}, ctx.Err()
	}
	defer func() { <-p.slots }()

	entry, err := p.entries.Get(ctx, attempt.Scope, attempt.SourceID, attempt.EntryID)
	if err != nil {
		return Text{}, catalog.Extraction{}, fmt.Errorf("read catalog entry: %w", err)
	}
	if entry.Revision != attempt.Revision {
		return Text{}, catalog.Extraction{}, ErrStale
	}
	log := p.logger.With("source_id", attempt.SourceID, "entry_id", attempt.EntryID)
	started := time.Now()
	text, format, err := p.extract(ctx, attempt, entry)
	if ctx.Err() != nil {
		return Text{}, catalog.Extraction{}, ctx.Err()
	}
	var environment environmentError
	if errors.As(err, &environment) {
		return Text{}, catalog.Extraction{}, environment.err
	}
	outcome := catalog.Extraction{State: catalog.ExtractionExtracted, OCR: text.OCR}
	switch {
	case errors.Is(err, errUnsupported):
		outcome = catalog.Extraction{State: catalog.ExtractionUnsupported, Reason: catalog.ReasonUnsupportedFormat}
	case err != nil:
		outcome = catalog.Extraction{State: catalog.ExtractionFailed, Reason: ReasonOf(err)}
	}
	if err := p.entries.RecordExtraction(ctx, attempt.Scope, attempt.SourceID, attempt.EntryID, attempt.Revision, outcome); err != nil {
		if errors.Is(err, catalog.ErrStaleRevision) {
			return Text{}, catalog.Extraction{}, ErrStale
		}
		return Text{}, catalog.Extraction{}, fmt.Errorf("record extraction outcome: %w", err)
	}
	attributes := []any{"format", format, "state", outcome.State, "pages", len(text.Pages), "ocr", outcome.OCR, "duration_ms", time.Since(started).Milliseconds()}
	if outcome.State != catalog.ExtractionExtracted {
		log.WarnContext(ctx, "document not extracted", append(attributes, "reason", outcome.Reason)...)
		return Text{}, outcome, nil
	}
	log.InfoContext(ctx, "document extracted", attributes...)
	return text, outcome, nil
}

var errUnsupported = errors.New("unsupported format")

// environmentError is a failure of the deployment, not of the document: it
// is returned to the caller and never recorded on the entry.
type environmentError struct{ err error }

func (e environmentError) Error() string { return e.err.Error() }
func (e environmentError) Unwrap() error { return e.err }

// extract streams the document to its extractor within the bounds. The
// stream is closed on every path, and its credential lives for this read
// only.
func (p *Pipeline) extract(ctx context.Context, attempt Attempt, entry catalog.Entry) (Text, Format, error) {
	route, ok := p.router.Find(entry.ContentType, entry.Path)
	if !ok {
		return Text{}, "", errUnsupported
	}
	source, err := p.sources.Get(ctx, attempt.Scope, attempt.SourceID)
	if err != nil {
		return Text{}, route.Format, environmentError{fmt.Errorf("read source: %w", err)}
	}
	connector, ok := p.connectors[source.Provider]
	if !ok {
		return Text{}, route.Format, environmentError{domain.ErrProviderUnavailable}
	}
	secret, err := p.keyring.OpenFor(ctx, p.sources, attempt.Scope, source)
	switch {
	case errors.Is(err, domain.ErrCredentialMissing):
		// The source has no credential: recorded with its class, as a run
		// records it.
		return Text{}, route.Format, err
	case err != nil:
		// No credential key, a key the deployment lacks, or a store error:
		// the deployment fails, not the document.
		return Text{}, route.Format, environmentError{err}
	}
	readCtx, cancel := context.WithTimeout(ctx, p.options.Timeout)
	defer cancel()
	content, err := connector.Open(readCtx, attempt.Scope, source, secret, entry.ProviderID)
	if errors.Is(err, domain.ErrProviderUnavailable) {
		// What serves the provider was never asked, as when no connector
		// serves it: nothing is known of the document.
		return Text{}, route.Format, environmentError{err}
	}
	if err != nil {
		return Text{}, route.Format, err
	}
	defer content.Close()
	text, err := route.Extractor.Extract(readCtx, &boundedReader{reader: content, left: p.options.Limits.MaxBytes}, p.options.Limits)
	if err == nil && readCtx.Err() != nil {
		err = readCtx.Err()
	}
	return text, route.Format, err
}

// boundedReader fails with ErrTooLarge once more than its bound was read,
// whatever size the catalog recorded: a document that grew since its
// discovery is refused, not cut.
type boundedReader struct {
	reader io.Reader
	left   int64
}

func (r *boundedReader) Read(buffer []byte) (int, error) {
	if r.left < 0 {
		return 0, ErrTooLarge
	}
	if int64(len(buffer)) > r.left+1 {
		buffer = buffer[:r.left+1]
	}
	n, err := r.reader.Read(buffer)
	r.left -= int64(n)
	if r.left < 0 {
		return n, ErrTooLarge
	}
	return n, err
}
