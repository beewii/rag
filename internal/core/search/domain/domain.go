// Package domain holds the scope, the filters, the results and the choices
// of a catalog search.
package domain

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

var (
	// ErrInvalidScope reports a tenant, organization or account that is not
	// usable as the scope of a search.
	ErrInvalidScope = errors.New("invalid search scope")
	// ErrInvalidFilter reports a filter or a cursor that breaks a rule of
	// this package. Its message never quotes a value.
	ErrInvalidFilter = errors.New("invalid search filter")
	// ErrNotFound reports a collection the member may not read, which
	// answers as one that does not exist.
	ErrNotFound = errors.New("collection not found")
	// ErrTooManyEntries reports a readable set above the bound of effective
	// access, which is never truncated.
	ErrTooManyEntries = errors.New("too many readable documents")
	// ErrStaleCursor reports a cursor whose entry left the catalog.
	ErrStaleCursor = errors.New("stale search cursor")
)

var canonicalUUID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

const (
	// PageLength is the number of results of a page.
	PageLength = 50
	// MaxContainsLength bounds the name or path text, in code points.
	MaxContainsLength = 200
	// MaxContentTypeLength bounds the content type, in bytes, as the catalog
	// stores it.
	MaxContentTypeLength = 255
	// MaxKeywordsLength and MaxKeywordsWords bound keywords, in code points
	// and in words separated by white space.
	MaxKeywordsLength = 200
	MaxKeywordsWords  = 16
)

// Scope names the tenant and the organization a search runs in. The zero
// value is invalid: build a Scope with NewScope.
type Scope struct {
	tenantID       string
	organizationID string
}

// NewScope accepts canonical lower-case UUIDs only.
func NewScope(tenantID, organizationID string) (Scope, error) {
	if !canonicalUUID.MatchString(tenantID) {
		return Scope{}, fmt.Errorf("%w: tenant is not a canonical UUID", ErrInvalidScope)
	}
	if !canonicalUUID.MatchString(organizationID) {
		return Scope{}, fmt.Errorf("%w: organization is not a canonical UUID", ErrInvalidScope)
	}
	return Scope{tenantID: tenantID, organizationID: organizationID}, nil
}

func (s Scope) TenantID() string       { return s.tenantID }
func (s Scope) OrganizationID() string { return s.organizationID }

// Validate refuses the zero Scope.
func (s Scope) Validate() error {
	if s.tenantID == "" || s.organizationID == "" {
		return fmt.Errorf("%w: missing tenant or organization", ErrInvalidScope)
	}
	return nil
}

// ValidateAccount accepts the canonical UUID of the member who searches.
func ValidateAccount(id string) error {
	if !canonicalUUID.MatchString(id) {
		return fmt.Errorf("%w: account is not a canonical UUID", ErrInvalidScope)
	}
	return nil
}

// Filter narrows a search; an empty field selects everything readable. The
// fields combine with AND.
type Filter struct {
	// Contains is a text the name or the path holds, compared without case
	// and matched literally.
	Contains    string
	ContentType string
	SourceID    string
	// CollectionID is one readable collection.
	CollectionID string
	// ModifiedFrom and ModifiedTo bound the modification time, both
	// inclusive, either one optional.
	ModifiedFrom, ModifiedTo *time.Time
}

// Request asks for one page of a search.
type Request struct {
	Filter Filter
	// Keywords, when set, make the search a keyword search: the best
	// documents among those the filter selects, unpaged, with snippets.
	Keywords string
	// After is the entry identifier of the last result of the previous page
	// of a search without keywords.
	After string
}

// Validate trims the text filters and checks every bound.
func (r Request) Validate() (Request, error) {
	f := &r.Filter
	f.Contains = strings.TrimSpace(f.Contains)
	f.ContentType = strings.TrimSpace(f.ContentType)
	switch {
	case utf8.RuneCountInString(f.Contains) > MaxContainsLength || !printable(f.Contains):
		return Request{}, fmt.Errorf("%w: the text must hold at most %d printable characters", ErrInvalidFilter, MaxContainsLength)
	case len(f.ContentType) > MaxContentTypeLength || !printable(f.ContentType):
		return Request{}, fmt.Errorf("%w: the content type must hold at most %d printable bytes", ErrInvalidFilter, MaxContentTypeLength)
	case f.SourceID != "" && !canonicalUUID.MatchString(f.SourceID):
		return Request{}, fmt.Errorf("%w: the source is not a canonical UUID", ErrInvalidFilter)
	case f.CollectionID != "" && !canonicalUUID.MatchString(f.CollectionID):
		return Request{}, fmt.Errorf("%w: the collection is not a canonical UUID", ErrInvalidFilter)
	case r.After != "" && !canonicalUUID.MatchString(r.After):
		return Request{}, fmt.Errorf("%w: the cursor is not a canonical UUID", ErrInvalidFilter)
	case f.ModifiedFrom != nil && f.ModifiedTo != nil && f.ModifiedFrom.After(*f.ModifiedTo):
		return Request{}, fmt.Errorf("%w: the date range ends before it starts", ErrInvalidFilter)
	}
	r.Keywords = strings.TrimSpace(r.Keywords)
	if r.Keywords == "" {
		return r, nil
	}
	switch {
	case !utf8.ValidString(r.Keywords) || strings.ContainsFunc(r.Keywords, func(r rune) bool { return unicode.IsControl(r) && !unicode.IsSpace(r) }):
		return Request{}, fmt.Errorf("%w: the keywords must hold printable characters", ErrInvalidFilter)
	case utf8.RuneCountInString(r.Keywords) > MaxKeywordsLength:
		return Request{}, fmt.Errorf("%w: the keywords must hold at most %d characters", ErrInvalidFilter, MaxKeywordsLength)
	case len(strings.Fields(r.Keywords)) > MaxKeywordsWords:
		return Request{}, fmt.Errorf("%w: the keywords must hold at most %d words", ErrInvalidFilter, MaxKeywordsWords)
	case strings.IndexFunc(r.Keywords, isWordRune) < 0:
		return Request{}, fmt.Errorf("%w: the keywords hold no letter or digit", ErrInvalidFilter)
	case r.After != "":
		return Request{}, fmt.Errorf("%w: a keyword search has no next page", ErrInvalidFilter)
	}
	return r, nil
}

// Filtered reports whether the filter narrows the readable set beyond the
// collection, which the readable set applies itself.
func (f Filter) Filtered() bool {
	return f.Contains != "" || f.ContentType != "" || f.SourceID != "" || f.ModifiedFrom != nil || f.ModifiedTo != nil
}

// printable refuses invalid UTF-8 and control characters.
func printable(value string) bool {
	if !utf8.ValidString(value) {
		return false
	}
	for _, r := range value {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// Collection names a readable collection.
type Collection struct {
	ID   string
	Name string
}

// Source names a source that holds a readable document.
type Source struct {
	ID   string
	Name string
}

// Result is the catalog metadata of one readable document: never its
// content. Collections holds only the readable collections that hold it.
type Result struct {
	EntryID     string
	SourceID    string
	SourceName  string
	Name        string
	Path        string
	ContentType string
	ModifiedAt  time.Time
	Collections []Collection
	// Snippets holds the snippets of a keyword search, best first.
	Snippets []Snippet
}

// MaxKeywordResults bounds the documents a keyword search returns.
const MaxKeywordResults = 20

// Match is one document a keyword search found, with the text of its best
// matched passages, best first.
type Match struct {
	EntryID  string
	Passages []string
}

// Matches is the outcome of a keyword search: its best documents, and
// whether other matching documents may have been left out.
type Matches struct {
	Documents []Match
	Truncated bool
}

// Page is one page of results; Next, when set, is the cursor of the
// following page.
type Page struct {
	Results []Result
	Next    string
	// Truncated reports a keyword search that may have left matching
	// documents out: narrowing it may find them.
	Truncated bool
}

// Choices lists the sources and the collections a member may filter by:
// those of the readable set only.
type Choices struct {
	Sources     []Source
	Collections []Collection
}
