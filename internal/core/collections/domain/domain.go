// Package domain holds the collection, its scope, and the rules of its name
// and description.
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

// Audit facts of collections. The subject and the actions follow the product
// fact rules of the change journal: <subject>.<verb>.
const (
	Subject      = "collection"
	EventCreated = "collection.created"
	EventUpdated = "collection.updated"
	EventDeleted = "collection.deleted"
)
