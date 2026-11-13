package extraction

import (
	"context"
	"errors"
	"io"

	"github.com/beewii/rag/internal/core/sources/catalog"
	"github.com/beewii/rag/internal/core/sources/domain"
)

// Errors an extractor returns, each with its reason. Their messages never
// quote content.
var (
	// ErrTooLarge: the document, or what it expands to, passes a bound.
	ErrTooLarge = errors.New("document too large")
	// ErrTooManyPages: OCR would read more pages than the bound.
	ErrTooManyPages = errors.New("document has too many pages")
	// ErrCorrupted: the bytes are not those of the format they claim.
	ErrCorrupted = errors.New("document corrupted")
	// ErrOCRUnavailable: a page needs OCR and the deployment has no model.
	ErrOCRUnavailable = errors.New("OCR unavailable")
	// ErrStale: the content of the entry changed since the extraction was
	// asked for.
	ErrStale = errors.New("extraction is stale")
)

// Paragraph is one block of text. Heading is its level, 1 to 6, when the
// format marks it as a heading, and 0 otherwise.
type Paragraph struct {
	Text    string
	Heading int
}

// Page is one page of a document; a format without pages has one.
type Page struct {
	Paragraphs []Paragraph
}

// Text is what an extractor obtains. It lives in memory only.
type Text struct {
	Pages []Page
	// OCR says that at least one page was read by OCR.
	OCR bool
}

// Limits bound one extraction: the bytes read from the source, and what the
// file expands to once decompressed.
type Limits struct {
	MaxBytes    int64
	MaxExpanded int64
}

// Extractor obtains the text of one format. It checks the first bytes
// before reading further, honours the cancellation of ctx, bounds what the
// file expands to before allocating it, writes no file, and never quotes
// content in an error.
type Extractor interface {
	Extract(ctx context.Context, content io.Reader, limits Limits) (Text, error)
}

// ReasonOf classifies the error that ended an extraction.
func ReasonOf(err error) catalog.ExtractionReason {
	var classified domain.Classified
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return catalog.ReasonTimeout
	case errors.Is(err, ErrTooLarge):
		return catalog.ReasonTooLarge
	case errors.Is(err, ErrTooManyPages):
		return catalog.ReasonTooManyPages
	case errors.Is(err, ErrCorrupted):
		return catalog.ReasonCorrupted
	case errors.Is(err, ErrOCRUnavailable):
		return catalog.ReasonOCRUnavailable
	case errors.Is(err, domain.ErrCredentialMissing):
		return catalog.ReasonCredentialMissing
	case errors.Is(err, domain.ErrCredentialUnavailable), errors.Is(err, domain.ErrCredentialUnreadable):
		return catalog.ReasonCredentialUnavailable
	case errors.As(err, &classified):
		switch classified.Outcome() {
		case domain.TestUnreachable:
			return catalog.ReasonUnreachable
		case domain.TestAddressRefused:
			return catalog.ReasonAddressRefused
		case domain.TestCredentialRefused:
			return catalog.ReasonCredentialRefused
		case domain.TestPermissionMissing:
			return catalog.ReasonPermissionMissing
		case domain.TestLocationMissing:
			return catalog.ReasonLocationMissing
		}
	}
	return catalog.ReasonFailed
}
