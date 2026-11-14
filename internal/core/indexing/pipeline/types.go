package pipeline

import (
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/beewii/rag/internal/core/indexing/domain"
)

var (
	// ErrNothingDue: no task is due.
	ErrNothingDue = errors.New("no indexing task is due")
	// ErrLeaseLost: the lease of the task expired or went to another worker,
	// or the task moved to another revision or was removed.
	ErrLeaseLost = errors.New("indexing lease lost")
	// ErrInactive: the source of the task is disabled or its tenant or
	// organization is suspended; the task waits.
	ErrInactive = errors.New("indexing paused for an inactive source or owner")
	// ErrStale: the content of the entry changed since the task was queued;
	// the newer revision has its own task.
	ErrStale = errors.New("indexing task is stale")
	// ErrGone: the entry or its source left the catalog.
	ErrGone = errors.New("catalog entry is gone")
	// ErrTooManyPassages: the text yields more passages than the bound.
	ErrTooManyPassages = errors.New("document yields too many passages")
)

// Paragraph, Page and Text are the text of one revision of a document, as
// extraction obtains it. Text lives in memory only.
type Paragraph struct {
	Text string
	// Heading is the level, 1 to 6, of a heading, and 0 otherwise.
	Heading int
}

type Page struct {
	Paragraphs []Paragraph
}

type Text struct {
	Pages []Page
}

// Reason classifies why a document was not indexed. It never holds a
// provider message.
type Reason string

const (
	ReasonUnsupportedFormat Reason = "unsupported_format"
	ReasonTooLarge          Reason = "too_large"
	ReasonTooManyPages      Reason = "too_many_pages"
	ReasonTimeout           Reason = "timeout"
	ReasonCorrupted         Reason = "corrupted"
	ReasonOCRUnavailable    Reason = "ocr_unavailable"
	ReasonUnreachable       Reason = "unreachable"
	ReasonAddressRefused    Reason = "address_refused"
	ReasonCredentialRefused Reason = "credential_refused"
	ReasonPermissionMissing Reason = "permission_missing"
	ReasonLocationMissing   Reason = "location_missing"
	ReasonCredentialMissing Reason = "credential_missing"
	ReasonFailed            Reason = "failed"
	ReasonTooManyPassages   Reason = "too_many_passages"
	ReasonEmbeddingRefused  Reason = "embedding_refused"
)

// Reasons lists every reason, in a stable order.
func Reasons() []Reason {
	return []Reason{ReasonUnsupportedFormat, ReasonTooLarge, ReasonTooManyPages, ReasonTimeout, ReasonCorrupted, ReasonOCRUnavailable,
		ReasonUnreachable, ReasonAddressRefused, ReasonCredentialRefused, ReasonPermissionMissing, ReasonLocationMissing,
		ReasonCredentialMissing, ReasonFailed, ReasonTooManyPassages, ReasonEmbeddingRefused}
}

// final reasons do not change on their own: the task fails at once.
var final = []Reason{ReasonUnsupportedFormat, ReasonTooLarge, ReasonTooManyPages, ReasonCorrupted, ReasonOCRUnavailable, ReasonTooManyPassages}

// Final reports a reason that fails its task at once; the others are retried
// within the attempts.
func (r Reason) Final() bool { return slices.Contains(final, r) }

// DocumentError is a failure of the document, recorded on its task with its
// reason.
type DocumentError struct{ Reason Reason }

func (e DocumentError) Error() string { return fmt.Sprintf("document not indexed: %s", e.Reason) }

// Task is the lease of one worker on the task of one catalog entry under one
// profile.
type Task struct {
	ID       string
	Scope    domain.Scope
	SourceID string
	EntryID  string
	// Storage is the storage number of the profile of the task.
	Storage  int
	Revision int64
	// Attempts counts the failed attempts before this claim.
	Attempts int
	// Serving says that the organization serves the profile of the task;
	// otherwise the task builds a profile.
	Serving bool
	// Token identifies the lease: every write of the task requires it.
	Token string
	Lease time.Duration
}

// Fence names the task to the index, which writes only while it is current.
func (t Task) Fence() domain.Fence {
	return domain.Fence{TaskID: t.ID, Revision: t.Revision, Token: t.Token}
}
