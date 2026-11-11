// Package domain holds the scope, document, and search result types of the
// index, and their validation.
package domain

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// MaxSearchLimit bounds the number of passages one search may ask for.
const MaxSearchLimit = 100

var (
	ErrInvalidScope    = errors.New("invalid index scope")
	ErrInvalidDocument = errors.New("invalid index document")
	ErrInvalidSearch   = errors.New("invalid index search")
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

// Passage is one piece of a document's text. The engine may split a long
// passage; every piece keeps the passage identifier.
type Passage struct {
	ID   string
	Text string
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

func ValidateDocumentID(id string) error {
	if !identifier.MatchString(id) {
		return fmt.Errorf("%w: invalid document identifier", ErrInvalidDocument)
	}
	return nil
}

func ValidateSearch(query string, limit int) error {
	if strings.TrimSpace(query) == "" {
		return fmt.Errorf("%w: query is blank", ErrInvalidSearch)
	}
	if limit < 1 || limit > MaxSearchLimit {
		return fmt.Errorf("%w: limit must be between 1 and %d", ErrInvalidSearch, MaxSearchLimit)
	}
	return nil
}

// SearchResult is one matching document with the passages that matched. Score
// ranks results within one search only; it is not comparable across searches.
type SearchResult struct {
	DocumentID string
	PassageIDs []string
	Score      float64
}
