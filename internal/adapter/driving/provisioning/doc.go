// Package provisioning is the mTLS-only JSON control-plane adapter. It exposes
// idempotent PUT, unit GET, and paginated lists for tenants, domains,
// organizations, accounts, memberships, teams and team memberships (when
// Options.Teams is set) on a listener separate from the
// public HTML application. GET /v1/manifest announces the injected application
// version and target contract draft under the same mTLS and request middleware.
// Discovery alone is not certification of the contract profile.
// A single lowercase hexadecimal request ID is preserved; invalid or missing
// IDs are replaced before context propagation, response headers and logging.
// Omitting a member display name or locale clears it; explicit null is
// rejected before invoking the member service. The locale must be empty or a
// canonical tag of contract draft 0.1.0-draft.3 and is returned unchanged.
// Every authorized request consumes a fixed-window budget keyed by URI SAN,
// local to the handler/process. Certificates sharing a URI share its budget;
// other URIs are independent. Rejections precede body reads and service calls,
// return 429 rate_limited with a positive rounded-up Retry-After, and retain
// request IDs and audit logging. Budget state is bounded by the URI allowlist.
// The default budget is 600 requests per minute; CLI configuration overrides it.
// Last active owner demotion or suspension returns 409 last_owner. Persistence
// serializes the check and write within the tenant or organization; bootstrap
// and parent suspension remain allowed. A member PUT that would activate an
// account beyond the tenant's active member limit returns 409 member_limit.
// Integration tests run the five writes against a disposable managed process
// and PostgreSQL through make test-contract. The independent App Covenant
// runner then exercises S-01-S-13. All applicable provisioning assertions must pass
// with exit code zero; blocked coverage or execution errors fail the target.
// The runner covers only the provisioning profile. Application integration tests cover
// unit/list reads, ETags, pagination, conditional writes and reconstruction
// separately. GET returns the PUT representation; each list item carries its key,
// representation and ETag from one row. Suspended resources remain readable.
// Lists sort immutable keys, default to 100 rows (maximum 1000), and use signed
// scope/limit-bound cursors that expire 24 hours after traversal begins.
// The composition root injects the database's persistent cursor signing key.
// Reads retain mTLS, rate limiting and request IDs; responses are not cached.
// Effective PUTs propagate the authorized URI SAN and selected request ID to
// atomic audit/publication writes. The urn:rag: namespace is reserved for
// local actors and is never authorized by TLS or request allowlists.
// GET /v1/events/cursor captures the safe horizon before collection traversal;
// GET /v1/events returns identifier-only CloudEvents and a continuation cursor.
// Its signed cursors bind the persistent source and position, independently of
// page size, and expire below the retention floor (410). List and event cursors
// are not interchangeable. Consumers re-read current resources, enumerate new
// parents' children, and restart their entire generation after expiration.
// If-Match accepts a wildcard or entity-tag list; the contract deliberately
// compares weak and strong tags by opaque value. Malformed syntax returns 400;
// a missing resource or stale version returns 412, including no-op PUTs.
// ETags derive from updated_at at microsecond precision, including PUT's own
// RETURNING row, without a second read that could observe another writer.
// Webhook subscriptions use PUT, GET and the same list pagination middleware.
// Signing secrets are write-only; public URL/status representations and ETags
// exclude them. The delivery-status subresource exposes lag, terminal failures
// and sticky history-loss markers without returning secrets or event bodies.
// These subscription resources extend the draft's delivery-only wire contract.
// Members optionally declare an exact identity {issuer, subject}. The mTLS
// caller asserts that binding. PUT, GET and lists return it; omission on PUT
// removes the declaration and link, while null is invalid. Core auth validates
// the key. Account/principal conflicts return identity_conflict/principal_conflict
// without leaking the conflicting account. This extends the current draft;
// application tests cover it separately from the independent provisioning profile.
// The rag-v1 manifest profile adds build commit, registered resource paths,
// ownership, event vocabulary and authorization catalogues. The default response
// preserves the strict common draft. Resources injected through Options use
// typed PUT/GET/list transport within the same middleware; descriptors and routes
// are registered together. Product examples remain test-only. Duplicate types
// and conflicting route patterns are composition errors. Core contexts never
// import this adapter to implement their use cases.
// Ownership applies to PUT and leaf DELETE before input decoding or service
// calls. Local resources return 409 resource_owned_locally; reads stay available.
// Only tenant domains, organization memberships, team memberships and teams
// without memberships support physical DELETE, optional If-Match, idempotent
// absence and, for memberships, last-owner protection. Successful
// deletions publish identifier-only facts atomically; consumers re-read and
// accept 404 or a recreated current resource. Parent resources use scheduled deletion.
// Parent DELETE schedules tenant/organization/member deletion and returns 202.
// GET {unit}/deletion exposes the deadline and receipt. POST {unit}/purge-confirmation
// requires an explicit matching ETag and a SHA-256 digest attesting export receipt.
// Full discovery advertises this extension. Deleted resources remain readable;
// PUT cannot resurrect them. All lifecycle routes use the existing middleware
// and mutations enforce the corresponding resource ownership.
package provisioning
