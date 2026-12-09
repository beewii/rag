// Package domain holds tenancy entities and their invariants.
package domain

import (
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

var (
	ErrDeleted   = errors.New("resource is pending deletion")
	ErrNotFound  = errors.New("record not found")
	ErrConflict  = errors.New("record conflicts with existing data")
	ErrForbidden = errors.New("actor does not hold the required permission")
	// ErrLastOwner protects the only remaining owner of a tenant or an
	// organization, whose removal would leave nobody able to restore access.
	ErrLastOwner = errors.New("record is the last remaining owner")
	// ErrMemberLimit refuses a write that would give a tenant more active
	// members than its limit.
	ErrMemberLimit = errors.New("tenant has reached its active member limit")
)

type ValidationError struct {
	Field   string
	Message string
}

func (e *ValidationError) Error() string { return fmt.Sprintf("%s: %s", e.Field, e.Message) }

type Status string

const (
	StatusDeleted   Status = "deleted"
	StatusActive    Status = "active"
	StatusSuspended Status = "suspended"
)

func ParseStatus(value string) (Status, error) {
	status := Status(strings.TrimSpace(value))
	if status != StatusActive && status != StatusSuspended {
		return "", &ValidationError{Field: "status", Message: "must be active or suspended"}
	}
	return status, nil
}

// TenantRole is the role an account holds in its own tenant. Its context is the
// tenant, never an organization: an owner supervises organizations, accounts,
// and the audit trail, and still needs a membership to reach the contents of
// any organization.
type TenantRole string

const (
	TenantRoleOwner  TenantRole = "owner"
	TenantRoleMember TenantRole = "member"
)

func ParseTenantRole(value string) (TenantRole, error) {
	role := TenantRole(strings.TrimSpace(value))
	if role != TenantRoleOwner && role != TenantRoleMember {
		return "", &ValidationError{Field: "tenant_role", Message: "must be owner or member"}
	}
	return role, nil
}

// OrganizationRole is the role a membership carries inside one organization.
type OrganizationRole string

const (
	OrganizationRoleOwner  OrganizationRole = "owner"
	OrganizationRoleAdmin  OrganizationRole = "admin"
	OrganizationRoleMember OrganizationRole = "member"
)

func ParseOrganizationRole(value string) (OrganizationRole, error) {
	role := OrganizationRole(strings.TrimSpace(value))
	if role != OrganizationRoleOwner && role != OrganizationRoleAdmin && role != OrganizationRoleMember {
		return "", &ValidationError{Field: "role", Message: "must be owner, admin, or member"}
	}
	return role, nil
}

// Permission is what callers ask for. Comparing role names anywhere other than
// the two Permits methods below would spread the role vocabulary across the
// code and make a new role a cross-cutting change.
type Permission string

const (
	PermissionManageOrganizations       Permission = "manage_organizations"
	PermissionManageAccounts            Permission = "manage_accounts"
	PermissionViewAuditLog              Permission = "view_audit_log"
	PermissionManageOrganizationMembers Permission = "manage_organization_members"
	// PermissionManageOrganizationOwners separates an organization admin from an
	// organization owner: an admin manages ordinary members, only an owner
	// grants or revokes ownership.
	PermissionManageOrganizationOwners Permission = "manage_organization_owners"
	// PermissionManagePlugins opens the pages plugins serve through the host.
	// Plugins act on the whole tenant, so only the tenant owner holds it.
	PermissionManagePlugins Permission = "manage_plugins"
)

// Permits reports whether a tenant role grants a permission. A tenant role
// never grants an organization-scoped permission, which is what keeps a tenant
// owner out of organization content.
func (r TenantRole) Permits(permission Permission) bool {
	for _, role := range TenantRoles() {
		if role.Name == r {
			return slices.Contains(role.Permissions, permission)
		}
	}
	return false
}

// Permits reports whether an organization role grants a permission.
func (r OrganizationRole) Permits(permission Permission) bool {
	for _, role := range OrganizationRoles() {
		if role.Name == r {
			return slices.Contains(role.Permissions, permission)
		}
	}
	return false
}

// RoleDefinition is a closed role and its exact grants. Catalogues return fresh
// values so discovery callers cannot modify authorization policy.
type RoleDefinition[R ~string] struct {
	Name        R
	Permissions []Permission
}

func TenantRoles() []RoleDefinition[TenantRole] {
	return []RoleDefinition[TenantRole]{
		{TenantRoleOwner, []Permission{PermissionManageOrganizations, PermissionManageAccounts, PermissionViewAuditLog, PermissionManagePlugins}},
		{TenantRoleMember, []Permission{}},
	}
}

func OrganizationRoles() []RoleDefinition[OrganizationRole] {
	return []RoleDefinition[OrganizationRole]{
		{OrganizationRoleOwner, []Permission{PermissionManageOrganizationMembers, PermissionManageOrganizationOwners, PermissionManageTeams, PermissionManageSources, PermissionManageCollections}},
		{OrganizationRoleAdmin, []Permission{PermissionManageOrganizationMembers, PermissionManageTeams, PermissionManageSources, PermissionManageCollections}},
		{OrganizationRoleMember, []Permission{}},
	}
}

type Tenant struct {
	UpdatedAt time.Time
	ID        string
	Slug      string
	Name      string
	Status    Status
}

type TenantDomain struct {
	UpdatedAt time.Time
	TenantID  string
	Hostname  string
	Status    Status
}

type Organization struct {
	UpdatedAt time.Time
	ID        string
	TenantID  string
	Slug      string
	Name      string
	Status    Status
}

type OrganizationMembership struct {
	UpdatedAt      time.Time
	TenantID       string
	OrganizationID string
	UserID         string
	Role           OrganizationRole
	Status         Status
}

// Actor is the authenticated account performing a tenancy use case. Every
// mutation records it in the audit trail, so it is never optional.
type Actor struct {
	RequestID  string
	TenantID   string
	UserID     string
	TenantRole TenantRole
}

// MembershipChange is a requested membership state together with whether the
// actor may touch ownership. Persistence re-reads the stored role under the
// same lock as the write, so an organization admin cannot promote or demote an
// owner by racing a concurrent request.
type MembershipChange struct {
	Membership   OrganizationMembership
	ManageOwners bool
}

// OrganizationAccess pairs an organization with the role the requesting account
// holds in it. Resolving it fails with ErrNotFound when no active membership
// exists, so tenant scope never grants organization access.
type OrganizationAccess struct {
	Organization Organization
	Role         OrganizationRole
}

// Account is the tenant-scoped view of a person the tenant console supervises.
// It carries identity metadata only; organization contents are never part of
// it.
type Account struct {
	IdentityIssuer      string
	IdentitySubject     string
	UpdatedAt           time.Time
	TenantID            string
	UserID              string
	Email               string
	DisplayName         string
	Locale              string
	TenantRole          TenantRole
	Status              Status
	FirstLoginCompleted bool
}

type AccountCreation struct {
	TenantID   string
	Email      string
	TenantRole TenantRole
}

// OrganizationMember is a membership joined with the account it names, for the
// member lists the console and the organization pages render.
type OrganizationMember struct {
	TenantID       string
	OrganizationID string
	UserID         string
	Email          string
	DisplayName    string
	Role           OrganizationRole
	Status         Status
}

type EventAction string

const (
	EventOrganizationCreated       EventAction = "organization.created"
	EventOrganizationStatusChanged EventAction = "organization.status_changed"
	EventMembershipGranted         EventAction = "organization_membership.granted"
	EventMembershipRoleChanged     EventAction = "organization_membership.role_changed"
	EventMembershipStatusChanged   EventAction = "organization_membership.status_changed"
	EventAccountStatusChanged      EventAction = "account.status_changed"
	EventAccountTenantRoleChanged  EventAction = "account.tenant_role_changed"
	EventAccountCreated            EventAction = "account.created"
)

type EventSubject string

const (
	SubjectTenant                 EventSubject = "tenant"
	SubjectTenantDomain           EventSubject = "tenant_domain"
	SubjectOrganization           EventSubject = "organization"
	SubjectOrganizationMembership EventSubject = "organization_membership"
	SubjectAccount                EventSubject = "account"
)

// Event is one append-only audit record. A tenant owner who joins an
// organization to reach its contents produces an EventMembershipGranted record,
// which is what makes the escalation visible instead of silent.
type Event struct {
	TenantID    string
	ActorUserID string
	ActorURI    string
	RequestID   string
	Action      EventAction
	SubjectType EventSubject
	SubjectID   string
	OccurredAt  time.Time
}

// NormalizeID accepts only the canonical lowercase UUID form. The control plane
// generates every identifier, so a value that merely parses as a UUID is still
// rejected when it is uppercase or braced.
func NormalizeID(field, value string) (string, error) {
	invalid := &ValidationError{Field: field, Message: "must be a canonical lowercase UUID"}
	if len(value) != 36 || value[8] != '-' || value[13] != '-' || value[18] != '-' || value[23] != '-' {
		return "", invalid
	}
	decoded, err := hex.DecodeString(strings.ReplaceAll(value, "-", ""))
	if err != nil || len(decoded) != 16 || strings.ToLower(value) != value {
		return "", invalid
	}
	return value, nil
}

func NormalizeSlug(value string) (string, error) {
	value = strings.ToLower(strings.TrimSpace(value))
	if len(value) == 0 || len(value) > 63 {
		return "", &ValidationError{Field: "slug", Message: "must contain 1 to 63 characters"}
	}
	for i, r := range value {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || (r == '-' && i > 0 && i < len(value)-1) {
			continue
		}
		return "", &ValidationError{Field: "slug", Message: "must be a lowercase DNS label"}
	}
	return value, nil
}

func NormalizeName(field, value string) (string, error) {
	value = strings.TrimSpace(value)
	if len(value) == 0 || len(value) > 200 || !utf8.ValidString(value) {
		return "", &ValidationError{Field: field, Message: "must contain 1 to 200 UTF-8 bytes"}
	}
	for _, r := range value {
		if r < 0x20 || r == 0x7f {
			return "", &ValidationError{Field: field, Message: "must not contain control characters"}
		}
	}
	return value, nil
}

func NormalizeHostname(value string) (string, error) {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "" || len(value) > 253 || !isASCII(value) || strings.HasSuffix(value, ".") || strings.ContainsAny(value, "/:@?#[]") || net.ParseIP(value) != nil {
		return "", &ValidationError{Field: "hostname", Message: "must be a lowercase ASCII DNS hostname without a scheme, port, path, or trailing dot"}
	}
	labels := strings.Split(value, ".")
	for _, label := range labels {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return "", &ValidationError{Field: "hostname", Message: "must be a valid DNS hostname"}
		}
		for _, r := range label {
			if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' {
				continue
			}
			return "", &ValidationError{Field: "hostname", Message: "must be a valid DNS hostname"}
		}
	}
	return value, nil
}

func isASCII(value string) bool {
	for _, r := range value {
		if r > 127 {
			return false
		}
	}
	return true
}
