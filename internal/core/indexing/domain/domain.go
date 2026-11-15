// Package domain holds the scope, document, and search result types of the
// index, and their validation.
package domain

import (
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// MaxSearchLimit bounds the number of passages one search may ask for.
const MaxSearchLimit = 100

var (
	ErrInvalidScope    = errors.New("invalid index scope")
	ErrInvalidDocument = errors.New("invalid index document")
	ErrInvalidSearch   = errors.New("invalid index search")
	// ErrUnknownCollection reports a search naming a collection the member
	// may not read, which answers as one that does not exist.
	ErrUnknownCollection = errors.New("unknown collection")
	// ErrTooManyDocuments reports a readable set above MaxSearchDocuments,
	// which is never truncated.
	ErrTooManyDocuments = errors.New("too many readable documents")
	// ErrStorageUnavailable reports a tenant whose index storage does not
	// exist, or was removed.
	ErrStorageUnavailable = errors.New("index storage unavailable")
	// ErrOwnerDeleted reports a write refused because the tenant or the
	// organization of its scope is deleted, or no longer exists.
	ErrOwnerDeleted = errors.New("index owner is deleted")
)

var (
	canonicalUUID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	// Identifiers travel in the document source, so they are limited to the
	// characters a URL path segment carries unescaped.
	identifier = regexp.MustCompile(`^[A-Za-z0-9._~-]{1,200}$`)
)

// Scope names the tenant and the organization an index operation runs for.
// The zero value is invalid: build a Scope with NewScope.
type Scope struct {
	tenantID       string
	organizationID string
}

// NewScope accepts canonical lower-case UUIDs only, so that a scope maps to
// exactly one index schema and one organization prefix.
func NewScope(tenantID, organizationID string) (Scope, error) {
	if err := ValidateTenantID(tenantID); err != nil {
		return Scope{}, err
	}
	if !canonicalUUID.MatchString(organizationID) {
		return Scope{}, fmt.Errorf("%w: organization is not a canonical UUID", ErrInvalidScope)
	}
	return Scope{tenantID: tenantID, organizationID: organizationID}, nil
}

// ValidateTenantID accepts a canonical lower-case UUID only.
func ValidateTenantID(tenantID string) error {
	if !canonicalUUID.MatchString(tenantID) {
		return fmt.Errorf("%w: tenant is not a canonical UUID", ErrInvalidScope)
	}
	return nil
}

func (s Scope) TenantID() string       { return s.tenantID }
func (s Scope) OrganizationID() string { return s.organizationID }

// Validate refuses the zero Scope.
func (s Scope) Validate() error {
	if s.tenantID == "" || s.organizationID == "" {
		return fmt.Errorf("%w: scope is empty", ErrInvalidScope)
	}
	return nil
}

// Passage is one piece of a document's text, with its vector under the
// profile it is indexed for.
type Passage struct {
	ID     string
	Text   string
	Vector []float32
}

// Document is the set of passages indexed under one document identifier.
type Document struct {
	ID       string
	Passages []Passage
}

// Validate reports the first broken rule. Its errors name identifiers and
// positions, never passage text.
func (d Document) Validate() error {
	if err := ValidateDocumentID(d.ID); err != nil {
		return err
	}
	if len(d.Passages) == 0 {
		return fmt.Errorf("%w: document has no passage", ErrInvalidDocument)
	}
	seen := make(map[string]struct{}, len(d.Passages))
	for position, passage := range d.Passages {
		if !identifier.MatchString(passage.ID) {
			return fmt.Errorf("%w: passage %d has an invalid identifier", ErrInvalidDocument, position)
		}
		if _, duplicate := seen[passage.ID]; duplicate {
			return fmt.Errorf("%w: passage %d repeats an identifier", ErrInvalidDocument, position)
		}
		seen[passage.ID] = struct{}{}
		if strings.TrimSpace(passage.Text) == "" {
			return fmt.Errorf("%w: passage %d is blank", ErrInvalidDocument, position)
		}
	}
	return nil
}

// ValidateFor checks a document against the profile it is written under:
// every passage has a finite vector of exactly the dimension of the profile,
// fits the cut size of the index, and two passages of one text share one
// vector. Its errors give positions and dimensions, never a text or a value.
func (d Document) ValidateFor(profile Profile) error {
	if err := d.Validate(); err != nil {
		return err
	}
	vectors := make(map[string][]float32, len(d.Passages))
	for position, passage := range d.Passages {
		if len(passage.Vector) != profile.Model.Dimension {
			return fmt.Errorf("%w: passage %d has a vector of %d dimensions, want %d", ErrInvalidDocument, position, len(passage.Vector), profile.Model.Dimension)
		}
		for _, value := range passage.Vector {
			if math.IsNaN(float64(value)) || math.IsInf(float64(value), 0) {
				return fmt.Errorf("%w: passage %d has a vector value that is not finite", ErrInvalidDocument, position)
			}
		}
		text := strings.TrimSpace(passage.Text)
		if len(text) > profile.MaxPassageBytes() {
			return fmt.Errorf("%w: passage %d is longer than the %d bytes the index stores uncut", ErrInvalidDocument, position, profile.MaxPassageBytes())
		}
		if earlier, seen := vectors[text]; seen && !slices.Equal(earlier, passage.Vector) {
			return fmt.Errorf("%w: passage %d repeats the text of another passage with another vector", ErrInvalidDocument, position)
		}
		vectors[text] = passage.Vector
	}
	return nil
}

func ValidateDocumentID(id string) error {
	if !identifier.MatchString(id) {
		return fmt.Errorf("%w: invalid document identifier", ErrInvalidDocument)
	}
	return nil
}

// MaxSearchDocuments bounds the documents one search is filtered by: the
// index binds three parameters per value, and PostgreSQL accepts 65,535 in a
// query.
const MaxSearchDocuments = 20000

// ValidateSearchDocuments checks the documents a search is filtered by: 1 to
// MaxSearchDocuments identifiers. An empty filter is refused, never read as
// no filter.
func ValidateSearchDocuments(documentIDs []string) error {
	if len(documentIDs) == 0 {
		return fmt.Errorf("%w: a search is filtered by at least one document", ErrInvalidSearch)
	}
	if len(documentIDs) > MaxSearchDocuments {
		return ErrTooManyDocuments
	}
	for _, id := range documentIDs {
		if err := ValidateDocumentID(id); err != nil {
			return fmt.Errorf("%w: invalid document identifier", ErrInvalidSearch)
		}
	}
	return nil
}

const (
	// MaxQueryLength bounds a query, in code points.
	MaxQueryLength = 200
	// MaxQueryWords bounds a query, in words separated by white space,
	// before the text-search parser splits them further.
	MaxQueryWords = 16
)

// ValidateSearch checks a query and a limit. A query holds 1 to
// MaxQueryLength code points of valid UTF-8 without a control character
// but white space, at most MaxQueryWords words, and at least one letter or
// digit: quotes and operators are separators,
// so a query of separators only would match nothing. Its errors never quote
// the query.
func ValidateSearch(query string, limit int) error {
	if strings.TrimSpace(query) == "" {
		return fmt.Errorf("%w: query is blank", ErrInvalidSearch)
	}
	if !utf8.ValidString(query) || utf8.RuneCountInString(query) > MaxQueryLength {
		return fmt.Errorf("%w: query must hold at most %d characters", ErrInvalidSearch, MaxQueryLength)
	}
	// PostgreSQL refuses a NUL in a text, and no query needs a control
	// character but white space.
	if strings.ContainsFunc(query, func(r rune) bool { return unicode.IsControl(r) && !unicode.IsSpace(r) }) {
		return fmt.Errorf("%w: query holds a control character", ErrInvalidSearch)
	}
	if len(strings.Fields(query)) > MaxQueryWords {
		return fmt.Errorf("%w: query must hold at most %d words", ErrInvalidSearch, MaxQueryWords)
	}
	if strings.IndexFunc(query, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }) < 0 {
		return fmt.Errorf("%w: query holds no letter or digit", ErrInvalidSearch)
	}
	if limit < 1 || limit > MaxSearchLimit {
		return fmt.Errorf("%w: limit must be between 1 and %d", ErrInvalidSearch, MaxSearchLimit)
	}
	return nil
}

// PassageRef names one passage of one document of an organization.
type PassageRef struct {
	DocumentID string
	PassageID  string
}

// PassageText is the text an index keeps for one passage, read back for a
// snippet. It is document content: never logged, never in an error.
type PassageText struct {
	PassageRef
	Text string
}

const (
	// MaxMatchDocuments bounds the documents a keyword search returns.
	MaxMatchDocuments = 20
	// MaxMatchPassages bounds the matched passages read for one document.
	MaxMatchPassages = 3
)

// Match is one document a keyword search found, with the text of its best
// matched passages, best first.
type Match struct {
	DocumentID string
	Passages   []PassageText
}

// Matches is the outcome of a keyword search: its best documents, and
// whether other matching documents may have been left out.
type Matches struct {
	Documents []Match
	// Truncated reports a search that found more than MaxMatchDocuments
	// documents, or that filled its passage limit, so that more may match.
	Truncated bool
}

// SearchResult is one matching document with the passages that matched. Score
// ranks results within one search only; it is not comparable across searches.
type SearchResult struct {
	DocumentID string
	PassageIDs []string
	Score      float64
}
