// Package auth is the bounded context for global provider principals,
// tenant-scoped accounts, browser handoffs, and hostname-bound sessions.
//
// The context owns no credentials. It never sees a password, an access token,
// or a raw ID token: driven identity provider adapters verify upstream data
// and hand the core a domain.Claims value. A provider subject identifies one
// global principal; a verified email may link that principal to matching
// pre-provisioned tenant accounts. Callbacks on the configured base origin
// always issue a short-lived browser-bound handoff, including when that origin
// initiated the flow.
//
// A sign-in start is consumed atomically by the invisible base-origin
// continuation before the provider redirect. That continuation creates the
// state, nonce, PKCE verifier, and independent base-origin browser binding;
// replaying the start is rejected.

// Sessions store only an opaque token in the browser and bind the server row to
// its exact hostname. On the base origin the active tenant is selected in the
// session; on a tenant domain the resolved hostname always wins.
//
// The account carries a tenant role because the tenant-scoped account is the
// tenant membership, but this context treats it as an opaque string: the
// tenancy context owns the vocabulary and the permissions it grants, and auth
// must not import tenancy. A database check constraint guards the stored
// value. Provisioning returns the account representation timestamp; sign-in
// and identity attachment do not change that timestamp. EnsureUser requires this
// context's explicit ProvisioningActor and commits its audit fact with the
// account mutation; the adapter maps it to the tenancy journal.
// Without a declared identity, changing the normalized email detaches the principal in that same
// transaction. The account retains its roles and memberships, but access requires
// a new verified-email attachment. Unchanged emails preserve the link. Sessions
// resolve the current link on each request; other tenant accounts stay usable.
// Its optional WriteCondition requires an existing matching account version;
// the store checks it atomically before mutation and owner protection. Nil
// keeps unconditional Ensure semantics. The condition and failure error belong
// to auth; the persistence adapter maps them without coupling core contexts.
// The optional ExternalIdentity is an exact issuer/subject assertion authorized
// by the control plane. Contact email is not evidence for that assertion. A new
// principal has no verified email until provider sign-in supplies one. One
// principal can have only one account per tenant. Conflicting account links
// and duplicate tenant principals have distinct errors. The declared identity
// participates in representation versions; sign-in attachment does not.
// Keeping identity preserves the link across contact email changes. Omitting
// it removes the declaration and link, restoring verified-email fallback.
// Back-channel logout verifies through the provider port and atomically revokes
// every principal session and pending handoff with a durable replay guard.
// Global principal and host-session stores are required; no legacy fallback
// ships. Handoff completion consumes and creates its session atomically, and
// creation carries the original authentication start time to fence logout.
// An account locale is empty or a canonical App Covenant language tag, kept
// whether or not the interface offers it. EnsureUser trims and validates it
// with the rest of the representation, so an identical PUT stays a no-op.
// SetAccountLocale is the one account write a person makes themselves,
// whatever the member ownership: the store writes only the locale and commits
// it with its audit fact and member publication under the request ID the
// application generated; the stored value is a no-op.
// AccountDeleted is a read-only lifecycle state. Deletion sets disabled_at so
// existing access resolution denies the account. Physical account removal keeps
// principals shared by other tenants; orphan retention remains independent.
//
// APIMembers authenticates the retrieval API, with no session: Verify checks
// a delegated access token through the AccessTokenVerifier port, which a
// deployment without the generic OpenID Connect provider leaves nil so that
// every token is refused, and Resolve finds the member of an organization of
// the tenant of the host through the APIMemberStore port. That resolution
// follows the identity rules of the provider callback, never reads or writes
// the platform role, records no sign-in, creates no session, and writes
// nothing when it refuses with ErrAPIMemberRefused.
package auth
