// Package retrievalapi is the retrieval REST API, a driving adapter separate
// from the web interface: a client acting for a member lists the collections
// that member may read and retrieves passages from one of them, under
// /api/v1 on a tenant host. The public HTTP adapter routes /api/ paths to it
// with the tenant of the host, inside its common middleware, and the base
// origin or a host that names no active tenant answers not_found.
//
//	GET  /api/v1/organizations/{organization_id}/collections
//	POST /api/v1/organizations/{organization_id}/retrieve
//
// A request carries the member's delegated access token as a bearer token.
// The handler verifies it, then counts the request against the rate limit of
// the member, keyed by tenant, issuer and subject, then resolves the active
// member in the organization; the routes carry no session cookie and need no
// CSRF token. Listing reads the readable collections through the search
// context, ordered by name; retrieval decodes one JSON object of known
// members, with collection_id required, an omitted limit meaning 6 and an
// explicit one 1 to 8, and the query checked with the retrieval bounds, and
// calls the retrieval service. A readable collection with no match answers
// 200 with an empty passages array.
//
// Every response carries Cache-Control: no-store. An error is
// application/problem+json with status, title and a stable code:
// unauthorized (401, with WWW-Authenticate: Bearer), forbidden (403),
// collection_not_found (404), invalid_query (400), too_many_documents (422),
// rate_limited (429, with Retry-After), unavailable (503) and internal (500);
// not_found (404) and method_not_allowed (405) answer paths and methods the
// API does not serve. No error and no log line carries a query, a passage, a
// document name, a path or a token. See docs/implementation/08-exposure.md;
// the JSON shapes are fixed by testdata/contract.json.
package retrievalapi
