// Package domain holds the collection, its scope, the rules of its name and
// description, the documents linked to it, and the grants that open it.
package domain

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

var (
	// ErrInvalidScope reports a tenant, organization or actor that is not
	// usable as the scope of a collection operation.
	ErrInvalidScope = errors.New("invalid collection scope")
	// ErrInvalidCollection reports collection fields that break a rule of
	// this package. Its message never quotes a field value.
	ErrInvalidCollection = errors.New("invalid collection")
	ErrNotFound          = errors.New("collection not found")
	// ErrConflict reports a name already used in the organization, or a
	// collection that changed while an operation was based on its previous
	// state.
	ErrConflict = errors.New("collection conflict")
	// ErrOwnerDeleted reports a write refused because the tenant or the
	// organization of its scope is deleted.
	ErrOwnerDeleted = errors.New("collection owner is deleted")
	// ErrInvalidSelection reports a document selection or a document listing
	// request that breaks a rule of this package.
	ErrInvalidSelection = errors.New("invalid document selection")
	// ErrDocumentGone reports a selected document that is not, or no longer,
	// in the catalog of the organization, or whose source was removed.
	ErrDocumentGone = errors.New("document is not in the catalog")
	// ErrStaleCursor reports a listing that continues after a document no
	// longer listed.
	ErrStaleCursor = errors.New("stale document cursor")
	// ErrInvalidGrant reports a grant whose subject kind or identifier
	// breaks a rule of this package.
	ErrInvalidGrant = errors.New("invalid collection grant")
	// ErrSubjectGone reports a member or a team that is not, or no longer,
	// a member or a team of the organization of the collection.
	ErrSubjectGone = errors.New("grant subject is not in the organization")
	// ErrTooManyEntries reports a readable set above MaxReadableEntries,
	// which is never truncated.
	ErrTooManyEntries = errors.New("too many readable documents")
)

var (
	canonicalUUID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	requestID     = regexp.MustCompile(`^[0-9a-f]{32}$`)
)

const (
	MaxNameLength        = 100
	MaxDescriptionLength = 500
)

// Scope names the tenant and the organization a collection operation runs
// for. The zero value is invalid: build a Scope with NewScope.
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

// Actor is the member who changes a collection, recorded with the request
// that carried the change.
type Actor struct {
	UserID    string
	RequestID string
}

func (a Actor) Validate() error {
	if !canonicalUUID.MatchString(a.UserID) {
		return fmt.Errorf("%w: actor is not a canonical UUID", ErrInvalidScope)
	}
	if !requestID.MatchString(a.RequestID) {
		return fmt.Errorf("%w: request identifier is not 32 hexadecimal digits", ErrInvalidScope)
	}
	return nil
}

// ValidateID accepts the canonical lower-case UUID of a collection.
func ValidateID(id string) error {
	if !canonicalUUID.MatchString(id) {
		return fmt.Errorf("%w: identifier is not a canonical UUID", ErrInvalidCollection)
	}
	return nil
}

// Collection is a flat grouping of the documents of one organization and the
// unit of access. Its identifier is the stable reference Chat links a prompt
// to; its name is unique within the organization, compared without case.
type Collection struct {
	ID          string
	Name        string
	Description string
	// UpdatedAt is the version of the collection: an edit names the one it
	// is based on.
	UpdatedAt time.Time
}

// Normalize trims the name and the description and checks them: a name of 1
// to MaxNameLength printable characters, and a description of at most
// MaxDescriptionLength characters, which may span lines.
func Normalize(item Collection) (Collection, error) {
	item.Name = strings.TrimSpace(item.Name)
	if item.Name == "" || utf8.RuneCountInString(item.Name) > MaxNameLength || !printable(item.Name, false) {
		return Collection{}, fmt.Errorf("%w: the name must hold 1 to %d printable characters", ErrInvalidCollection, MaxNameLength)
	}
	item.Description = strings.TrimSpace(strings.ReplaceAll(item.Description, "\r\n", "\n"))
	if utf8.RuneCountInString(item.Description) > MaxDescriptionLength || !printable(item.Description, true) {
		return Collection{}, fmt.Errorf("%w: the description must hold at most %d printable characters", ErrInvalidCollection, MaxDescriptionLength)
	}
	return item, nil
}

// printable refuses invalid UTF-8 and control characters; lines allows line
// breaks.
func printable(value string, lines bool) bool {
	if !utf8.ValidString(value) {
		return false
	}
	for _, r := range value {
		if unicode.IsControl(r) && (!lines || r != '\n') {
			return false
		}
	}
	return true
}

const (
	// MaxSelection bounds the documents one change adds or removes.
	MaxSelection = 100
	// MaxPageLength bounds a page of documents.
	MaxPageLength = 100
	// MaxContainsLength bounds the text a listing of candidates filters by.
	MaxContainsLength = 200
)

// Document is the catalog metadata of a document, as the Collection
// documents screen shows it: never its content.
type Document struct {
	EntryID    string
	SourceID   string
	SourceName string
	Name       string
	Path       string
	// Missed marks a document the last complete discovery of its source
	// omitted; it stays until a second one omits it.
	Missed bool
}

// Source names a source of the organization a listing of candidates can be
// filtered by.
type Source struct {
	ID   string
	Name string
}

// DocumentQuery asks for one page of documents, ordered by path and entry
// identifier. SourceID and Contains filter the candidates only; Contains
// matches the name or the path without case.
type DocumentQuery struct {
	SourceID string
	Contains string
	// After is the entry identifier the page continues after.
	After string
	Limit int
}

// Validate checks the bounds of a query; Contains is trimmed.
func (q DocumentQuery) Validate() (DocumentQuery, error) {
	q.Contains = strings.TrimSpace(q.Contains)
	switch {
	case q.Limit < 1 || q.Limit > MaxPageLength:
		return DocumentQuery{}, fmt.Errorf("%w: the page length is out of bounds", ErrInvalidSelection)
	case q.SourceID != "" && !canonicalUUID.MatchString(q.SourceID):
		return DocumentQuery{}, fmt.Errorf("%w: the source is not a canonical UUID", ErrInvalidSelection)
	case q.After != "" && !canonicalUUID.MatchString(q.After):
		return DocumentQuery{}, fmt.Errorf("%w: the cursor is not a canonical UUID", ErrInvalidSelection)
	case utf8.RuneCountInString(q.Contains) > MaxContainsLength || !printable(q.Contains, false):
		return DocumentQuery{}, fmt.Errorf("%w: the filter must hold at most %d printable characters", ErrInvalidSelection, MaxContainsLength)
	}
	return q, nil
}

// DocumentPage is one page of documents; Next, when set, is the cursor of the
// following page.
type DocumentPage struct {
	Documents []Document
	Next      string
}

// NormalizeSelection checks the entry identifiers of one change: 1 to
// MaxSelection canonical UUIDs. It returns them sorted without duplicates,
// the order the store locks them in.
func NormalizeSelection(entryIDs []string) ([]string, error) {
	if len(entryIDs) == 0 || len(entryIDs) > MaxSelection {
		return nil, fmt.Errorf("%w: select 1 to %d documents", ErrInvalidSelection, MaxSelection)
	}
	for _, id := range entryIDs {
		if !canonicalUUID.MatchString(id) {
			return nil, fmt.Errorf("%w: a document identifier is not a canonical UUID", ErrInvalidSelection)
		}
	}
	selection := slices.Clone(entryIDs)
	slices.Sort(selection)
	return slices.Compact(selection), nil
}

// SubjectKind names what a grant gives a collection to.
type SubjectKind string

const (
	SubjectMember SubjectKind = "member"
	SubjectTeam   SubjectKind = "team"
)

// Grantee is a member, named by the account of its organization membership,
// or a team of the organization: the subject of a grant. Label is its email or its name, for the
// screens only; Suspended reports an account, a membership or a team that is
// disabled, which keeps its grants but reads nothing while it lasts.
type Grantee struct {
	Kind      SubjectKind
	ID        string
	Label     string
	Suspended bool
}

// ValidateSubject accepts a known kind and a canonical UUID.
func ValidateSubject(kind SubjectKind, id string) error {
	if kind != SubjectMember && kind != SubjectTeam {
		return fmt.Errorf("%w: unknown subject kind", ErrInvalidGrant)
	}
	if !canonicalUUID.MatchString(id) {
		return fmt.Errorf("%w: the subject is not a canonical UUID", ErrInvalidGrant)
	}
	return nil
}

// Grant gives one collection, for reading, to one subject of its
// organization. It holds no right: read is the only one.
type Grant struct {
	Grantee   Grantee
	CreatedAt time.Time
}

// ValidateAccount accepts the canonical UUID of the account whose access is
// asked.
func ValidateAccount(id string) error {
	if !canonicalUUID.MatchString(id) {
		return fmt.Errorf("%w: account is not a canonical UUID", ErrInvalidScope)
	}
	return nil
}

// MaxReadableEntries bounds the documents one search may be filtered by. The
// index binds three parameters per value and PostgreSQL accepts 65,535 in a
// query, so a larger set could not be sent; it is an error, never a
// truncated filter.
const MaxReadableEntries = 20000

// Audit facts of collections. The subject and the actions follow the product
// fact rules of the change journal: <subject>.<verb>.
const (
	Subject      = "collection"
	EventCreated = "collection.created"
	EventUpdated = "collection.updated"
	EventDeleted = "collection.deleted"

	// The link of one document to one collection.
	DocumentSubject      = "collection_document"
	EventDocumentAdded   = "collection_document.added"
	EventDocumentRemoved = "collection_document.removed"

	// The grant of one collection to one subject.
	GrantSubject      = "collection_grant"
	EventGrantGiven   = "collection_grant.given"
	EventGrantRevoked = "collection_grant.revoked"
)
