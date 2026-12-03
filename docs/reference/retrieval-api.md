# Retrieval API

The retrieval API serves passages to a client acting for a member, such as
Chat. It returns documents and passages only and never generates an answer.
It is served by `internal/adapter/driving/retrievalapi` under `/api/v1`, on
the public listener and on provisioned tenant hosts only: the base origin
answers 404. The organization is addressed by its identifier, the key the
control plane writes in every application.

## Authentication

A request carries the member's delegated access token as `Authorization:
Bearer`. Only the generic OpenID Connect provider verifies it: a signed JWT of
`RAG_AUTH_OIDC_ISSUER_URL`, not expired, with a subject and an audience that
contains `RAG_API_AUDIENCE`; without that provider every request is
`unauthorized`. RAG issues no local API key. The member is resolved on every
request with the identity rules of the sign-in callback, attaching a
provisioned account on the first request, but never touches the platform
role, records no sign-in, creates no session, and writes nothing when it
refuses. The token is never stored or logged. See
[Authentication](authentication.md#delegated-access-tokens).

These routes carry no session cookie, so they need no CSRF token. Every other
middleware protection stays active, and cross-origin browser requests stay
refused.

## Routes

| Route | Answer |
|---|---|
| `GET /api/v1/organizations/{organization_id}/collections` | `{"collections": [{"id", "name"}]}`, the collections the member may read, by name |
| `POST /api/v1/organizations/{organization_id}/retrieve` | for `{"query", "collection_id", "limit"}`, `{"passages": [{"text", "score", "document": {"id", "name", "path"}, "source": {"id", "name"}, "collection": {"id", "name"}}]}`, best first; no match is `{"passages": []}` |

`internal/adapter/driving/retrievalapi/testdata/contract.json` fixes the JSON
shapes, and `go test ./internal/adapter/driving/retrievalapi -run Contract`
checks them.

## Retrieval

`internal/core/indexing/retrieval` returns, for a member, a query and one
collection, the best passages of that collection the member may read, each
with its text, fused score, document, source and collection.
`reindex.Searcher.RetrievePassages` validates the query (1 to 2000 code
points, no word bound), reads the readable documents of the collection on
every call, embeds the query with the model of the served profile through
indecis-serve, and runs `HybridSearch` of the amoxtli adapter: the full-text
and the vector rankings, both filtered by the readable documents before their
fusion by reciprocal rank and the limit of 6 passages, 8 at most.
`persistence.RetrievalStore` names the documents, sources and collection. A
collection the member may not read is not found, and one with no readable
document returns nothing without calling indecis-serve or the index.

`serve` embeds queries through indecis-serve when `RAG_EMBEDDING_URL` is set;
otherwise retrieval answers `unavailable`.

## Errors

Errors are `application/problem+json` with `status`, `title` and a stable
`code`. No error or log line carries a query, a passage, a name, a path or a
token. Every response, success or error, carries `Cache-Control: no-store`.

| Code | Status | When |
| --- | --- | --- |
| `unauthorized` | 401 | No bearer token, or a token whose signature, issuer, expiry or audience fails; the response carries `WWW-Authenticate: Bearer` |
| `forbidden` | 403 | No account for the token in the tenant of the host, an inactive account or membership, or an organization the member does not belong to |
| `collection_not_found` | 404 | A collection unknown or not readable by the member |
| `invalid_query` | 400 | A malformed or oversized body or identifier, a missing `collection_id`, an empty query or one above 2000 code points, a query with a control character or no letter or digit, a limit outside 1 to 8 |
| `too_many_documents` | 422 | A collection above the bound of 20,000 readable entries |
| `rate_limited` | 429 | The member exceeded the rate limit; the response carries `Retry-After` |
| `unavailable` | 503 | The embedding service or the index cannot be reached; never an empty result |
| `internal` | 500 | Any other failure |

A path or a method the API does not serve answers `not_found` (404) or
`method_not_allowed` (405), in the same shape.

## Limits

Requests count against `RAG_API_RATE_LIMIT_PER_MEMBER` per
`RAG_API_RATE_LIMIT_WINDOW` in each process, before the member is resolved.
A request body is at most `RAG_API_MAX_BODY_BYTES`. See
[Configuration](../operations/configuration.md).
