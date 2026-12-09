// Package domain holds the offer and activation rules of tenant plugins.
package domain

import (
	"errors"
	"regexp"
	"slices"
	"strings"
)

var (
	// ErrRevisionConflict reports an offer changed since the revision the
	// caller read.
	ErrRevisionConflict = errors.New("plugin offer changed since it was read")
	// ErrNotOffered reports a plugin the platform does not offer to the
	// tenant.
	ErrNotOffered = errors.New("plugin not offered to the tenant")
	// ErrFrozen reports a tenant pending deletion, whose activations do not
	// change.
	ErrFrozen = errors.New("tenant is pending deletion")
	// ErrUnknownTenant reports an offer that names a tenant that does not
	// exist.
	ErrUnknownTenant = errors.New("unknown tenant")
	// ErrHook reports a lifecycle hook that failed or could not be called.
	ErrHook = errors.New("plugin lifecycle hook failed")
)

// ValidationError reports a malformed input field.
type ValidationError struct{ Field, Message string }

func (e *ValidationError) Error() string { return e.Field + ": " + e.Message }

var pluginName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)

// Offer is what the platform offers a tenant plugin to: every tenant, or the
// listed ones. Revision counts its changes, 0 before the first.
type Offer struct {
	Plugin     string
	AllTenants bool
	TenantIDs  []string
	Revision   int64
}

// Covers reports whether the offer reaches tenantID.
func (o Offer) Covers(tenantID string) bool {
	return o.AllTenants || slices.Contains(o.TenantIDs, tenantID)
}

// Activation is the state of one plugin for one tenant. Recorded reports a
// tenant that enabled the plugin once, which keeps its row when it disables
// it.
type Activation struct {
	Plugin   string
	Offered  bool
	Enabled  bool
	Recorded bool
}

// Active reports a plugin that serves the tenant.
func (a Activation) Active() bool { return a.Offered && a.Enabled }

// TenantActor is the tenant member who enables or disables a plugin.
type TenantActor struct{ TenantID, UserID string }

// PlatformActor is the platform principal who changes an offer.
type PlatformActor struct{ PrincipalID string }

// NormalizePlugin checks a plugin name.
func NormalizePlugin(name string) (string, error) {
	if !pluginName.MatchString(name) {
		return "", &ValidationError{Field: "plugin", Message: "must be a plugin name"}
	}
	return name, nil
}

// NormalizeID checks a canonical lowercase UUID.
func NormalizeID(field, value string) (string, error) {
	if !canonicalUUID(value) {
		return "", &ValidationError{Field: field, Message: "must be a canonical lowercase UUID"}
	}
	return value, nil
}

// NormalizeOffer checks an offer and sorts its tenants without duplicates. An
// offer to every tenant lists none.
func NormalizeOffer(offer Offer) (Offer, error) {
	var err error
	if offer.Plugin, err = NormalizePlugin(offer.Plugin); err != nil {
		return Offer{}, err
	}
	if offer.Revision < 0 {
		return Offer{}, &ValidationError{Field: "revision", Message: "must not be negative"}
	}
	if offer.AllTenants {
		offer.TenantIDs = nil
		return offer, nil
	}
	tenants := make([]string, 0, len(offer.TenantIDs))
	for _, tenant := range offer.TenantIDs {
		tenant = strings.TrimSpace(tenant)
		if _, err := NormalizeID("tenant_ids", tenant); err != nil {
			return Offer{}, err
		}
		tenants = append(tenants, tenant)
	}
	slices.Sort(tenants)
	offer.TenantIDs = slices.Compact(tenants)
	return offer, nil
}

func canonicalUUID(value string) bool {
	if len(value) != 36 {
		return false
	}
	for i, r := range value {
		switch {
		case i == 8 || i == 13 || i == 18 || i == 23:
			if r != '-' {
				return false
			}
		case (r < '0' || r > '9') && (r < 'a' || r > 'f'):
			return false
		}
	}
	return true
}
