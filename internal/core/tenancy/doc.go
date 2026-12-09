// Package tenancy is the bounded context for customer isolation and workspace
// access. It owns tenants, their provisioned hostnames, organizations,
// organization memberships, teams, the authorization vocabulary for both, and
// the audit trail of every tenancy change. Authentication remains in the auth
// context, where one global principal may be linked to several accounts.
//
// Authorization has two orthogonal axes and they never substitute for one
// another. A tenant role supervises the tenant: it lists, creates, and
// suspends organizations and accounts, acts on subject requests, and reads the
// audit trail. It never opens an organization, because resolving one requires
// an active membership with no exception for tenant scope. An organization
// role works inside one organization and never supervises the tenant. One
// account can hold both.
//
// Callers ask for a Permission, never for a role name. The two Permits methods
// in the domain package are the only place a role name is compared, so adding
// a role is not a cross-cutting change, and an unrecognized role grants
// nothing. The tenant role is stored on the account, which the auth context
// owns and carries verbatim; this context owns what the value means. The
// tenant owner alone holds manage_plugins, which opens the plugin pages.
//
// Every mutation records an audit event in the same transaction as the change,
// so a tenant owner that grants itself a membership to reach an organization's
// contents leaves a visible trace rather than a silent one. Standalone tenant
// creation applies the same rule while bootstrapping the Home organization and
// its first owner membership. Managed provisioning continues to ensure tenant,
// organization, account, and membership resources independently. Standalone
// account creation also writes its identifier-only access-email outbox row in
// that transaction.
//
// Every Ensure operation requires an explicit ProvisioningActor (URI and request
// ID). An effective PUT records one created/updated fact, including multi-field
// changes; an identical PUT records none. Local console operations keep their
// separate per-fact vocabulary. Audit readers expose either an account or URI
// actor, including the reserved CLI identity.
// Ensure also accepts an optional WriteCondition: nil is unconditional, while
// a supplied condition requires an existing matching version, even for no-ops.
// Persistence enforces it atomically with the write and owner invariant.
//
// ProvisioningReader validates keys for a separate control-plane read port. It
// includes suspended resources and requires authorization by its driving adapter,
// never a browser actor. Members use the tenancy Account read view; identity
// binding and writes remain owned by auth. ReadPage carries only the immutable
// continuation key and bounded page size. UpdatedAt represents declared state,
// not sign-in activity; transport adapters derive validators from it.
// Account read views carry declared issuer/subject metadata for provisioning
// round trips. Authentication owns its validation, binding and conflict rules.
// ChangeReader owns a narrow publication read port with bounded pages and a
// captured safe position. Publication facts carry identifiers and versions,
// never representations or actors. Transport signing and CloudEvents encoding
// remain adapter responsibilities; expired history requires reconstruction.
// TenantRoles and OrganizationRoles return fresh closed role catalogues used
// by both Permits and discovery. Exported catalogue values cannot mutate policy.
// ResourceDeleter validates the provisioning actor and immutable leaf keys.
// Its narrow store port requires atomic conditional deletion, journal facts and
// last-owner protection; missing unconditional leaves succeed. Parent deletion
// and dependent product-resource cleanup are outside this service.
// ErrMemberLimit refuses a write that would activate an account, new or
// suspended, beyond the tenant's active member limit; persistence checks it
// under the tenant owner lock, which a limit change takes too.
// Lifecycle validates scheduled parent deletion and explicit version-bound
// export acknowledgement through a consumer-owned port. Deleted state is readable
// but not a PUT input. Persistence freezes subtrees, preserves last owners and
// runs retention/acknowledgement-gated purge with product cleanup atomically.
// Teams group members of one organization. They are flat and carry no roles;
// the manage_teams organization permission governs the console. A team
// membership requires the member's organization membership in the same
// organization, whatever its status, and suspension never cascades. The Teams
// service serves both writers through one consumer-owned TeamStore port.
// The manage_sources organization permission, held by organization owners and
// admins, governs the sources of an organization. The sources context owns
// them and never imports this one: the HTTP adapter checks the permission.
// The manage_collections organization permission, held by the same roles,
// governs the collections of an organization in the same way, and opens no
// content.
package tenancy
