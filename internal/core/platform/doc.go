// Package platform owns standalone tenant lifecycle and its global audit trail.
// Platform authorization never grants tenant or organization access. Creating
// a tenant creates an owner account for the supplied email, an active Home
// organization, and an owner membership for that account. When the supplied
// email is the platform actor's verified email, that account is linked to the
// actor's principal immediately; its tenant and organization roles remain
// separate from the platform role. Bootstrap records the tenant, optional domain,
// first account, organization and membership in the same transaction; request
// IDs connect their facts without exposing the actor in the publication data.
// Deleted tenants remain visible without mutation actions until scheduled purge.
// The provisioning lifecycle owns export acknowledgement; platform status
// changes never reactivate a resource pending deletion.
//
// A platform plugin acts through the Host commands as its own actor,
// urn:rag:actor:plugin:<name> with a request ID, which Authorize accepts in
// place of the platform administrator: the plugin host has already checked
// the plugin's scope, its declared commands and local ownership. A tenant it
// creates links no principal, and its facts name the plugin. The plugin alone
// schedules and cancels a tenant deletion, cancellation leaving the tenant
// suspended until it is reactivated and refused once the purge is due, and sets the tenant's active member
// limit, 0 for none, which the tenancy stores enforce on every activation.
package platform
