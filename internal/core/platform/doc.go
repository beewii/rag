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
// The provisioning lifecycle owns deletion and export acknowledgement; platform
// status changes never reactivate a resource pending deletion.
package platform
