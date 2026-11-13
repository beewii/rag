package catalog

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/beewii/rag/internal/core/sources/domain"
)

var (
	// ErrInvalidEntry reports entry fields or a listing request that break a
	// rule of this package. Its message never quotes a value.
	ErrInvalidEntry = errors.New("invalid catalog entry")
	// ErrStaleCursor reports a listing that continues after an entry that
	// left the catalog: the listing restarts from its first page.
	ErrStaleCursor = errors.New("catalog listing cursor is stale")
	// ErrStaleRevision reports an extraction outcome for a content that
	// changed since it was read: the outcome no longer describes the entry.
	ErrStaleRevision = errors.New("catalog entry revision is stale")
)

// Byte bounds of the stored text. An S3 key holds at most 1024 bytes; the
// identifier and path bounds stay below the size a PostgreSQL index entry
// accepts.
const (
	MaxProviderIDBytes  = 2048
	MaxPathBytes        = 2048
	MaxNameBytes        = 1024
	MaxContentTypeBytes = 255
	MaxVersionBytes     = 1024
	MaxFingerprintBytes = 512
)

// ContentState says what later epics have to do with the content of an
// entry.
type ContentState string

const (
	ContentNew       ContentState = "new"
	ContentChanged   ContentState = "changed"
	ContentUnchanged ContentState = "unchanged"
	// ContentFailed: the last change of the entry could not be processed.
	ContentFailed ContentState = "failed"
)

// ContentStates lists every state, in a stable order.
func ContentStates() []ContentState {
	return []ContentState{ContentNew, ContentChanged, ContentUnchanged, ContentFailed}
}

func ParseContentState(value string) (ContentState, error) {
	for _, state := range ContentStates() {
		if string(state) == value {
			return state, nil
		}
	}
	return "", fmt.Errorf("%w: unknown content state", ErrInvalidEntry)
}

// Entry is one document of one source.
type Entry struct {
	// ID is the UUID of the entry, set by the store.
	ID       string
	SourceID string
	// ProviderID is the identifier the provider reports: the S3 key, the SMB
	// path. It is kept exactly as reported.
	ProviderID string
	Name       string
	Path       string
	Size       int64
	// ContentType is empty when the provider does not report one.
	ContentType string
	ModifiedAt  time.Time
	Version     string
	// Fingerprint is empty unless the connector declares ContentFingerprint.
	Fingerprint string
	State       ContentState
	// LastSeenRunID is the synchronization run that last saw the entry.
	LastSeenRunID string
	// Missed is set when the last complete discovery did not see the entry.
	Missed bool
	// Revision counts the content changes synchronization detected: an
	// extraction records its outcome for the revision it read only.
	Revision int64
	// Extraction is the outcome of the last extraction of this revision.
	Extraction Extraction
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

// ExtractionState is where the extraction of an entry stands.
type ExtractionState string

const (
	// ExtractionPending: not extracted since the content last changed.
	ExtractionPending     ExtractionState = "pending"
	ExtractionExtracted   ExtractionState = "extracted"
	ExtractionUnsupported ExtractionState = "unsupported"
	ExtractionFailed      ExtractionState = "failed"
)

// ExtractionStates lists every state, in a stable order.
func ExtractionStates() []ExtractionState {
	return []ExtractionState{ExtractionPending, ExtractionExtracted, ExtractionUnsupported, ExtractionFailed}
}

// ExtractionReason classifies why an extraction did not yield text. It never
// holds a provider message.
type ExtractionReason string

const (
	ReasonUnsupportedFormat ExtractionReason = "unsupported_format"
	ReasonTooLarge          ExtractionReason = "too_large"
	ReasonTooManyPages      ExtractionReason = "too_many_pages"
	ReasonTimeout           ExtractionReason = "timeout"
	ReasonCorrupted         ExtractionReason = "corrupted"
	ReasonOCRUnavailable    ExtractionReason = "ocr_unavailable"
	// The classes of a connector failure, as for a connection test.
	ReasonUnreachable       ExtractionReason = "unreachable"
	ReasonAddressRefused    ExtractionReason = "address_refused"
	ReasonCredentialRefused ExtractionReason = "credential_refused"
	ReasonPermissionMissing ExtractionReason = "permission_missing"
	ReasonLocationMissing   ExtractionReason = "location_missing"
	// The source has no credential, or no configured key opens it.
	ReasonCredentialMissing     ExtractionReason = "credential_missing"
	ReasonCredentialUnavailable ExtractionReason = "credential_unavailable"
	ReasonFailed                ExtractionReason = "failed"
)

// ExtractionReasons lists every reason, in a stable order.
func ExtractionReasons() []ExtractionReason {
	return []ExtractionReason{ReasonUnsupportedFormat, ReasonTooLarge, ReasonTooManyPages, ReasonTimeout, ReasonCorrupted, ReasonOCRUnavailable,
		ReasonUnreachable, ReasonAddressRefused, ReasonCredentialRefused, ReasonPermissionMissing, ReasonLocationMissing,
		ReasonCredentialMissing, ReasonCredentialUnavailable, ReasonFailed}
}

// Extraction is the outcome of the extraction of an entry. Only an
// unsupported or a failed one has a reason; OCR says that the text came, for
// at least one page, from OCR.
type Extraction struct {
	State  ExtractionState
	Reason ExtractionReason
	OCR    bool
}

// Validate refuses an unknown state or reason, and a reason that does not
// go with its state.
func (e Extraction) Validate() error {
	if !slices.Contains(ExtractionStates(), e.State) {
		return fmt.Errorf("%w: unknown extraction state", ErrInvalidEntry)
	}
	failed := e.State == ExtractionUnsupported || e.State == ExtractionFailed
	if failed != (e.Reason != "") || (e.Reason != "" && !slices.Contains(ExtractionReasons(), e.Reason)) {
		return fmt.Errorf("%w: an unsupported or failed extraction, and only one, has a known reason", ErrInvalidEntry)
	}
	if e.OCR && e.State != ExtractionExtracted {
		return fmt.Errorf("%w: only an extracted entry comes from OCR", ErrInvalidEntry)
	}
	return nil
}

// Validate checks the fields a write supplies. The identifiers, the run and
// the timestamps come from the store and the write, not from the entry.
func (e Entry) Validate() error {
	if _, err := ParseContentState(string(e.State)); err != nil {
		return err
	}
	for _, field := range []struct {
		value    string
		max      int
		required bool
		label    string
	}{
		{e.ProviderID, MaxProviderIDBytes, true, "provider identifier"},
		{e.Name, MaxNameBytes, true, "name"},
		{e.Path, MaxPathBytes, true, "path"},
		{e.ContentType, MaxContentTypeBytes, false, "content type"},
		{e.Version, MaxVersionBytes, false, "version"},
		{e.Fingerprint, MaxFingerprintBytes, false, "fingerprint"},
	} {
		if err := validateText(field.value, field.max, field.required, field.label); err != nil {
			return err
		}
	}
	if e.Size < 0 {
		return fmt.Errorf("%w: the size must not be negative", ErrInvalidEntry)
	}
	if e.ModifiedAt.IsZero() {
		return fmt.Errorf("%w: the modification time is missing", ErrInvalidEntry)
	}
	return nil
}

// validateText accepts valid UTF-8 without NUL, which PostgreSQL text cannot
// hold, and keeps every other character as the provider reported it.
func validateText(value string, max int, required bool, label string) error {
	if value == "" {
		if required {
			return fmt.Errorf("%w: the %s is missing", ErrInvalidEntry, label)
		}
		return nil
	}
	if len(value) > max || !utf8.ValidString(value) || strings.ContainsRune(value, 0) {
		return fmt.Errorf("%w: the %s must be valid UTF-8 of at most %d bytes", ErrInvalidEntry, label, max)
	}
	return nil
}

// ValidatePage checks the entries of one discovery page: 1 to
// domain.MaxPageLength valid entries with distinct provider identifiers.
func ValidatePage(entries []Entry) error {
	if len(entries) == 0 || len(entries) > domain.MaxPageLength {
		return fmt.Errorf("%w: a page holds 1 to %d entries", ErrInvalidEntry, domain.MaxPageLength)
	}
	seen := make(map[string]struct{}, len(entries))
	for _, entry := range entries {
		if err := entry.Validate(); err != nil {
			return err
		}
		if _, ok := seen[entry.ProviderID]; ok {
			return fmt.Errorf("%w: a page names a provider identifier twice", ErrInvalidEntry)
		}
		seen[entry.ProviderID] = struct{}{}
	}
	return nil
}

// ValidateProviderIDs checks the identifiers of one lookup: 1 to
// domain.MaxPageLength identifiers.
func ValidateProviderIDs(ids []string) error {
	if len(ids) == 0 || len(ids) > domain.MaxPageLength {
		return fmt.Errorf("%w: a lookup names 1 to %d provider identifiers", ErrInvalidEntry, domain.MaxPageLength)
	}
	for _, id := range ids {
		if err := validateText(id, MaxProviderIDBytes, true, "provider identifier"); err != nil {
			return err
		}
	}
	return nil
}

// Filter narrows a listing. A nil field does not filter.
type Filter struct {
	State  *ContentState
	Missed *bool
}

// ListRequest asks for one page of the catalog of a source, ordered by path
// then entry UUID. After is the UUID of the last entry of the previous page,
// empty for the first one: a path never travels in a cursor.
type ListRequest struct {
	Filter Filter
	After  string
	Limit  int
}

func (r ListRequest) Validate() error {
	if r.Limit < 1 || r.Limit > domain.MaxPageLength {
		return fmt.Errorf("%w: a listing asks for 1 to %d entries", ErrInvalidEntry, domain.MaxPageLength)
	}
	if r.After != "" {
		if err := domain.ValidateID(r.After); err != nil {
			return fmt.Errorf("%w: the cursor is not an entry identifier", ErrInvalidEntry)
		}
	}
	if r.Filter.State != nil {
		if _, err := ParseContentState(string(*r.Filter.State)); err != nil {
			return err
		}
	}
	return nil
}

// Page is one page of a listing. An empty Next ends it; otherwise it is the
// After of the next request.
type Page struct {
	Entries []Entry
	Next    string
}
