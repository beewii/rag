// Package domain defines standalone platform administration invariants.
package domain

import (
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"regexp"
	"strings"
	"unicode/utf8"
)

var (
	ErrForbidden = errors.New("platform permission required")
	ErrNotFound  = errors.New("platform record not found")
	ErrConflict  = errors.New("platform record conflicts with existing data")
	// ErrPurgeDue refuses to cancel a deletion whose purge may have begun:
	// its export is confirmed and its retention is over.
	ErrPurgeDue = errors.New("tenant purge is due")
)

type ValidationError struct{ Field, Message string }

func (e *ValidationError) Error() string { return fmt.Sprintf("%s: %s", e.Field, e.Message) }

// Actor is the platform administrator, by principal and platform role, or a
// platform plugin, by URI, whose Host commands the plugin host authorizes
// against its manifest and the resource ownership before calling.
type Actor struct{ PrincipalID, PlatformRole, RequestID, URI string }

// PluginActorPrefix starts the URI of a plugin actor, followed by its name.
const PluginActorPrefix = "urn:rag:actor:plugin:"

var (
	pluginActorURI = regexp.MustCompile(`^urn:rag:actor:plugin:[a-z](-?[a-z0-9]){0,62}$`)
	requestID      = regexp.MustCompile(`^[0-9a-f]{32}$`)
)

// PluginActor is the actor of a Host command of the named plugin; its facts
// share requestID, 32 lowercase hexadecimal digits.
func PluginActor(name, requestID string) Actor {
	return Actor{URI: PluginActorPrefix + name, RequestID: requestID}
}

// IsPlugin reports whether the actor is a plugin.
func (a Actor) IsPlugin() bool { return a.URI != "" }

type Status string

const (
	StatusDeleted   Status = "deleted"
	StatusActive    Status = "active"
	StatusSuspended Status = "suspended"
)

type Tenant struct {
	ID, Slug, Name, Domain string
	Status                 Status
	InitialEmailStatus     string
}

const (
	InitialOrganizationSlug = "home"
	InitialOrganizationName = "Home"
)

type CreateTenant struct{ Slug, Name, Domain, OwnerEmail string }

func Authorize(actor Actor) error {
	if actor.IsPlugin() {
		if actor.PrincipalID != "" || actor.PlatformRole != "" || !pluginActorURI.MatchString(actor.URI) || !requestID.MatchString(actor.RequestID) {
			return ErrForbidden
		}
		return nil
	}
	if actor.PlatformRole != "admin:platform" || !canonicalUUID(actor.PrincipalID) {
		return ErrForbidden
	}
	return nil
}

func NormalizeID(value string) (string, error) {
	if !canonicalUUID(value) {
		return "", &ValidationError{Field: "tenant_id", Message: "must be a canonical lowercase UUID"}
	}
	if _, err := hex.DecodeString(strings.ReplaceAll(value, "-", "")); err != nil {
		return "", &ValidationError{Field: "tenant_id", Message: "must be a canonical lowercase UUID"}
	}
	return value, nil
}

func NormalizeHostname(value string) (string, error) {
	input, err := NormalizeCreate(CreateTenant{Slug: "valid", Name: "valid", Domain: value, OwnerEmail: "x@example.test"})
	if err != nil {
		return "", err
	}
	if input.Domain == "" {
		return "", &ValidationError{Field: "domain", Message: "must be a valid DNS hostname"}
	}
	return input.Domain, nil
}

func ParseStatus(value string) (Status, error) {
	status := Status(strings.TrimSpace(value))
	if status != StatusActive && status != StatusSuspended {
		return "", &ValidationError{Field: "status", Message: "must be active or suspended"}
	}
	return status, nil
}

func NormalizeCreate(input CreateTenant) (CreateTenant, error) {
	input.Slug = strings.ToLower(strings.TrimSpace(input.Slug))
	if input.Slug == "" || len(input.Slug) > 63 || input.Slug[0] == '-' || input.Slug[len(input.Slug)-1] == '-' {
		return CreateTenant{}, &ValidationError{Field: "slug", Message: "must be a lowercase DNS label"}
	}
	for _, r := range input.Slug {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' {
			return CreateTenant{}, &ValidationError{Field: "slug", Message: "must be a lowercase DNS label"}
		}
	}
	input.Name = strings.TrimSpace(input.Name)
	if input.Name == "" || len(input.Name) > 200 || !utf8.ValidString(input.Name) || hasControl(input.Name) {
		return CreateTenant{}, &ValidationError{Field: "name", Message: "must contain 1 to 200 printable UTF-8 bytes"}
	}
	input.OwnerEmail = strings.ToLower(strings.TrimSpace(input.OwnerEmail))
	if input.OwnerEmail == "" || len(input.OwnerEmail) > 320 || !strings.Contains(input.OwnerEmail, "@") || hasControl(input.OwnerEmail) {
		return CreateTenant{}, &ValidationError{Field: "owner_email", Message: "must be a normalized email address"}
	}
	input.Domain = strings.ToLower(strings.TrimSpace(input.Domain))
	if input.Domain != "" {
		if len(input.Domain) > 253 || net.ParseIP(input.Domain) != nil || strings.ContainsAny(input.Domain, "/:@?#[]") || strings.HasSuffix(input.Domain, ".") {
			return CreateTenant{}, &ValidationError{Field: "domain", Message: "must be a valid DNS hostname"}
		}
		for _, label := range strings.Split(input.Domain, ".") {
			if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
				return CreateTenant{}, &ValidationError{Field: "domain", Message: "must be a valid DNS hostname"}
			}
			for _, r := range label {
				if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' {
					return CreateTenant{}, &ValidationError{Field: "domain", Message: "must be a valid DNS hostname"}
				}
			}
		}
	}
	return input, nil
}

func canonicalUUID(value string) bool {
	if len(value) != 36 || value[8] != '-' || value[13] != '-' || value[18] != '-' || value[23] != '-' || strings.ToLower(value) != value {
		return false
	}
	for i, r := range value {
		if i == 8 || i == 13 || i == 18 || i == 23 {
			continue
		}
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}

func hasControl(value string) bool {
	for _, r := range value {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}
