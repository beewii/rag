package config

import "slices"

// resourceTypes lists the built-in resources whose writer can be configured.
var resourceTypes = []string{"tenant", "tenant_domain", "organization", "member", "organization_membership", "team", "team_membership", "webhook_subscription"}

// administrationTypes are the families whose local ownership enables platform
// administration. Teams and webhook subscriptions never do.
var administrationTypes = []string{"tenant", "tenant_domain", "organization", "member", "organization_membership"}

// Ownership returns a fresh map of the effective writer for each built-in
// resource. Deployment mode supplies defaults; explicit entries override them.
func (c Config) Ownership() map[string]string {
	owner := "local"
	if c.DeploymentMode == DeploymentManaged {
		owner = "control_plane"
	}
	result := map[string]string{}
	for _, resource := range resourceTypes {
		result[resource] = owner
		if value, ok := c.ResourceOwnership[resource]; ok {
			result[resource] = value
		}
	}
	return result
}

func (c Config) LocalAdministration() bool {
	for resource, owner := range c.Ownership() {
		if slices.Contains(administrationTypes, resource) && owner == "local" {
			return true
		}
	}
	return c.Standalone()
}
