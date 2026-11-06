package provisioning

import (
	"net/http"
	"net/url"
	"slices"

	"github.com/kvitrvn/go-saas/internal/core/tenancy/domain"
)

const ManifestProfile = "go-saas-v1"

// ContractVersion is the exact App Covenant draft this adapter implements.
const ContractVersion = "0.1.0-draft.3"

type manifestIdentity struct {
	Name            string `json:"name"`
	Version         string `json:"version"`
	ContractVersion string `json:"contract_version"`
}
type manifestRole struct {
	Name        string              `json:"name"`
	Permissions []domain.Permission `json:"permissions"`
}
type roleCatalogue struct {
	Scope       string              `json:"scope"`
	Model       string              `json:"model"`
	Roles       []manifestRole      `json:"roles"`
	Permissions []domain.Permission `json:"permissions"`
}
type lifecycleCapability struct {
	Resources          []string `json:"resources"`
	ConfirmationSuffix string   `json:"confirmation_suffix"`
	DeletionSuffix     string   `json:"deletion_suffix"`
}
type fullManifest struct {
	Lifecycle lifecycleCapability `json:"lifecycle"`
	manifestIdentity
	Profile       string               `json:"profile"`
	Commit        string               `json:"commit"`
	Resources     []ResourceDescriptor `json:"resources"`
	EventTypes    []string             `json:"event_types"`
	Authorization []roleCatalogue      `json:"authorization"`
}

func (h *handler) manifest(w http.ResponseWriter, r *http.Request) {
	if !h.validateRead(w, r) {
		return
	}
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || len(query) > 1 || (len(query) == 1 && (len(query["profile"]) != 1 || query.Get("profile") != ManifestProfile)) {
		writeError(w, 400, "invalid_parameter", "The manifest profile is invalid.")
		return
	}
	identity := manifestIdentity{Name: "go-saas", Version: h.applicationVersion, ContractVersion: ContractVersion}
	w.Header().Set("Link", `</v1/manifest?profile=go-saas-v1>; rel="alternate"; type="application/json"`)
	if len(query) == 0 {
		writeJSON(w, http.StatusOK, identity)
		return
	}
	events := []string{}
	for _, resource := range h.resources {
		events = append(events, resource.EventTypes...)
	}
	slices.Sort(events)
	events = slices.Compact(events)
	resources := slices.Clone(h.resources)
	slices.SortFunc(resources, func(a, b ResourceDescriptor) int {
		if a.Type < b.Type {
			return -1
		}
		if a.Type > b.Type {
			return 1
		}
		return 0
	})
	commit := h.applicationCommit
	if commit == "" {
		commit = "unknown"
	}
	writeJSON(w, 200, fullManifest{Lifecycle: lifecycleCapability{Resources: []string{"tenant", "organization", "member"}, ConfirmationSuffix: "/purge-confirmation", DeletionSuffix: "/deletion"}, manifestIdentity: identity, Profile: ManifestProfile, Commit: commit, Resources: resources, EventTypes: events,
		Authorization: []roleCatalogue{describeRoles("tenant", domain.TenantRoles()), describeRoles("organization", domain.OrganizationRoles())}})
}

func describeRoles[R ~string](scope string, definitions []domain.RoleDefinition[R]) roleCatalogue {
	result := roleCatalogue{Scope: scope, Model: "closed", Roles: []manifestRole{}, Permissions: []domain.Permission{}}
	for _, role := range definitions {
		result.Roles = append(result.Roles, manifestRole{Name: string(role.Name), Permissions: role.Permissions})
		result.Permissions = append(result.Permissions, role.Permissions...)
	}
	slices.Sort(result.Permissions)
	result.Permissions = slices.Compact(result.Permissions)
	return result
}

func builtinDescriptor(unit, collection string) (ResourceDescriptor, bool) {
	d := ResourceDescriptor{UnitPath: unit, CollectionPath: collection, Ownership: "control_plane", Keys: []string{"tenant_id"}, EventTypes: []string{}}
	actions := []string{"created", "updated"}
	switch unit {
	case "/v1/tenants/{tenantID}":
		d.Type = "tenant"
		actions = append(actions, "status_changed")
	case "/v1/tenants/{tenantID}/domains/{hostname}":
		d.Type = "tenant_domain"
		d.Keys = append(d.Keys, "hostname")
		actions = append(actions, "status_changed", "deleted")
	case "/v1/tenants/{tenantID}/organizations/{organizationID}":
		d.Type = "organization"
		d.Keys = append(d.Keys, "organization_id")
		actions = append(actions, "status_changed")
	case "/v1/tenants/{tenantID}/members/{memberID}":
		d.Type = "member"
		d.Keys = append(d.Keys, "member_id")
		actions = append(actions, "status_changed", "tenant_role_changed")
	case "/v1/tenants/{tenantID}/organizations/{organizationID}/members/{memberID}":
		d.Type = "organization_membership"
		d.Keys = append(d.Keys, "organization_id", "member_id")
		actions = append(actions, "granted", "role_changed", "status_changed", "deleted")
	case teamUnitPath:
		d.Type = "team"
		d.Keys = append(d.Keys, "organization_id", "team_id")
		actions = append(actions, "status_changed", "deleted")
	case teamMembershipUnitPath:
		d.Type = "team_membership"
		d.Keys = append(d.Keys, "organization_id", "team_id", "member_id")
		actions = append(actions, "granted", "status_changed", "deleted")
	case "/v1/webhook-subscriptions/{subscriptionID}":
		d.Type = "webhook_subscription"
		d.Keys = []string{"subscription_id"}
		actions = nil
	default:
		return ResourceDescriptor{}, false
	}
	if d.Type == "tenant" || d.Type == "organization" || d.Type == "member" {
		actions = append(actions, "deleted", "export_confirmed", "purged")
	}
	for _, action := range actions {
		d.EventTypes = append(d.EventTypes, d.Type+"."+action+".v1")
	}
	return d, true
}
