# Epic 8: exposure

## Scope

Epic 8 exposes retrieval to the applications that act for a member: a
retrieval service (#51), a REST API (#52), an MCP server on the same core
services (#53), and the integration with Chat over the chat-to-rag service
binding (#55). In the MVP, Chat is the only consumer of the REST API, and
the MCP server has none yet.

The epic adds no answer generation, no API key, and no identity toward
Xolo. The Connections screen (#54) and a cited answer produced by RAG for
OpenAI-compatible clients (#117) come after the MVP.

Epics 1 to 7 provide what this epic reuses: the index and its profiles, the
effective access service of epic 6, and `reindex.Searcher`, the one read path
into the index. None of the API, the MCP server or the retrieval service
exists yet; #51 to #53 build them.

## Choices

### Answer generation

- RAG returns passages and never generates text. Chat sends the passages
  with the prompt to the model the member chose, through Xolo, and the reply
  cites them by number, as `[n]`. The product invariant stays as it is.
- Chat owns the prompt, the citation rendering and the conversation. It
  keeps the references of the passages a reply cites (number, document name,
  path, source name, collection name) and never their text.
- A cited answer produced by RAG, for clients that speak the OpenAI chat
  completions API, is an extension after the MVP (#117). It first needs a
  review of the invariant, of the identity toward Xolo, and of conversation
  history.

### Consumers and identity

- Chat reaches RAG through the chat-to-rag service binding that Console
  writes in Chat. RAG holds no binding and serves no service-binding
  resource. A binding is a link, never a credential: RAG applies its own
  tenant, organization, member and collection rules on every call.
- The REST API and the MCP server authenticate the member with the
  delegated access token whose audience contains `RAG_API_AUDIENCE`, `rag`
  by default. RAG issues no API key.
- RAG has no identity toward Xolo: retrieval calls no language model, and
  query embeddings come from indecis-serve, as document embeddings do.
- Xolo and external agents are not consumers in the MVP (see
  [MCP server](#mcp-server)).

### Collection per conversation

- In Chat, a conversation may be linked to one collection, chosen with the
  model at the first message and fixed with it. The link is optional: a
  conversation without a collection never calls RAG.
- A retrieval request therefore names exactly one collection, and
  `collection_id` is required. Every passage of a response belongs to that
  collection. Retrieval over the whole readable set of a member, without a
  collection, is deferred.

### Retrieval

- Retrieval is hybrid: the PostgreSQL index of amoxtli runs its full-text
  leg and its vector leg, and fuses them by reciprocal rank. It runs on the
  profile the organization serves.
- The vector leg embeds the query through the embedding port, with the model
  of that profile and the key of the deployment, so a query and the passages
  it is compared with always come from the same model. No other model stage
  runs: no hypothetical document, no judge, no reranking by a model.
- The readable documents of the collection, from the effective access
  service of epic 6, filter both legs inside the query, before fusion,
  ranking and the limit. A collection the member may not read gets the same
  answer as an unknown one, `collection_not_found`, and the request never
  falls back to the rest of the readable set.
- A readable collection with no readable document returns an empty result
  without calling the index or the embedding service. A collection above
  the bound of epic 6, 20,000 readable entries, is an explicit error,
  `too_many_documents`, and is never truncated.
- Effective access is read on every request: a revoked grant, a removed link
  or a suspension takes effect on the next request. The index data of a
  suspended tenant or organization is searched by nobody, as in
  [epic 7](07-search.md#suspension).
- Reads go through `reindex.Searcher`, which the architecture test keeps the
  one read path into the index. Its `Index` port searches by keyword only
  today: #51 adds the query embedding and the hybrid search behind it.
- A query is the text the client sends: 1 to 2000 Unicode code points of
  valid UTF-8 after trimming surrounding whitespace, with no word bound. As
  in epic 7, it holds no control character but white space and at least one
  letter or digit, and quotes and operators are not syntax.
- Retrieval validates its query with bounds of its own. The keyword search
  of the interface keeps `domain.ValidateSearch` and its bounds of 200 code
  points and 16 words ([epic 7](07-search.md#content-search)), which
  `reindex.Searcher.Search` applies today: #51 gives the retrieval path its
  own validation beside it.
- `limit` counts passages: 6 by default, at most 8. Several passages of one
  document may be returned. Passages come best first by fused score, and a
  score ranks passages within one response only.

### REST API

- The API is versioned under `/api/v1` and served on the public listener,
  on a provisioned tenant host only. The base origin serves no API route
  and answers 404. The organization is addressed by its identifier, the key
  Console writes in every application; the interface keeps `/o/{slug}`.
- `GET /api/v1/organizations/{organization_id}/collections` returns the
  collections the member may read, ordered by name, read through the
  effective access service:

  ```json
  {"collections": [{"id": "...", "name": "..."}]}
  ```

- `POST /api/v1/organizations/{organization_id}/retrieve` takes a JSON body
  in which `limit` is optional:

  ```json
  {"query": "...", "collection_id": "...", "limit": 6}
  ```

  and returns the passages, best first:

  ```json
  {"passages": [{"text": "...", "score": 0.031,
    "document": {"id": "...", "name": "...", "path": "..."},
    "source": {"id": "...", "name": "..."},
    "collection": {"id": "...", "name": "..."}}]}
  ```

- No passage is not an error: a readable collection with no match returns
  200 with `{"passages": []}`.
- Every response, success or error, carries `Cache-Control: no-store`.
- These routes carry no session cookie, so they need no CSRF token. Every
  other middleware protection stays active, and cross-origin browser
  requests stay refused.

### Errors

Errors are `application/problem+json` with the members `status`, `title`
and `code`, a stable code. No error carries a query, a passage, a document
name, a path or a token.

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

### Member resolution

- A request carries the delegated access token in the `Authorization`
  header as a bearer token. Only signed JWT access tokens issued by the
  configured provider (`RAG_AUTH_OIDC_ISSUER_URL`) are accepted, checked
  against its published keys; an opaque token is refused.
- The token needs a valid signature, made with an algorithm the provider
  signs its ID tokens with, the configured issuer, an `exp` claim not past,
  a subject of 1 to 255 bytes with no control character, and an audience
  containing `RAG_API_AUDIENCE`. A token with
  several audiences is accepted when one of them is that value. This check
  is separate from the verification of browser ID tokens, which keeps its
  sole-audience rule.
- `RAG_API_AUDIENCE` defaults to `rag` and holds one audience of 1 to 255
  bytes, with no whitespace or comma.
- The tenant comes from the request host, as for the interface. The account
  is resolved with the identity rules of the provider callback: the
  principal of the token's issuer and subject, then the attachment of
  matching accounts by a verified email claim, in every tenant as the
  callback does, under
  [Principals, accounts, and tenant selection](../authentication.md#principals-accounts-and-tenant-selection)
  and [Explicit provisioned identities](../authentication.md#explicit-provisioned-identities).
- The API uses its own variant of that resolution, not the callback's. It
  may write, in one transaction, only what those identity rules write: the
  principal of an unknown identity with a verified email, its external
  identity, the principal's verified email, and the attachment of matching
  accounts that carry no declared identity. The browser path records no
  audit fact for these writes, and neither does the API.
- The variant never reads or writes the platform role, whatever the token
  claims, records no sign-in time, and creates no session. A request whose
  resolution ends in a refusal rolls back and writes nothing.
- An active tenant, organization, account and membership are required.
- The token is verified on every request and never stored, logged or put in
  an error.
- The rate limit applies per member, keyed by the tenant, issuer and
  subject of the token, and counts a request before the member is resolved:
  60 requests per minute by default (`RAG_API_RATE_LIMIT_PER_MEMBER`,
  `RAG_API_RATE_LIMIT_WINDOW`), in each process. A request body holds at
  most 64 KiB (`RAG_API_MAX_BODY_BYTES`); a larger one is `invalid_query`.

### Standalone and managed

The API works the same in both deployment modes, with the identity provider
RAG is configured with. In managed mode, accounts and memberships come from
Console; in standalone mode they are local. The member signs in to the
client application, which asks that provider for a token whose audience
also holds the `rag` audience, for instance as a trusted peer of the RAG
client, as Chat does. The token stays the member's: a token issued to a
client identity resolves to no account and is refused.

The API needs the generic OpenID Connect provider (`RAG_AUTH_OIDC_ISSUER_URL`).
Without it, as with the development-only GitHub and Google providers alone,
every API request is `unauthorized`.

### MCP server

- The MCP server exposes the capabilities of the REST API, listing the
  readable collections and retrieving passages, over the same core services,
  the same authorization checks and the same delegated-token
  authentication. For one member and one query, it returns the same
  passages as the REST API.
- #53 settles the tool names, their schemas and the transport.
- The MCP bridge of Xolo authenticates to an MCP server with a static header
  or with OAuth and dynamic client registration, neither of which carries
  the member's delegated token. Xolo is therefore not a consumer in the MVP.

### Connections screen

The Connections screen of the design canvas moves after the MVP (#54): RAG
issues no local credential and holds no binding, so it has nothing to
manage.

## Personal data

- Queries and passages are personal data of the organization. A query is
  not persisted, and a passage is returned to the client of the member and
  never cached.
- Logs and errors carry tenant, organization, collection and account
  identifiers and counts only, never a query, a passage, a document name, a
  path or a token.
- The text of a query reaches indecis-serve for its embedding, as passage
  text does: a third party running it is a processor
  ([epic 5](05-indexing.md#personal-data)).
- Passages returned to Chat reach Xolo and its model providers. Chat keeps
  the references of cited passages, document names and paths included,
  under its own retention, export and purge. A grant revoked in RAG does not
  remove references Chat already keeps; Chat's documents record it.

## Deferred

| Topic | Owner |
| --- | --- |
| A cited answer produced by RAG for OpenAI-compatible clients, and an identity toward Xolo | #117, after the MVP |
| The Connections screen | #54, after the MVP |
| Retrieval over the whole readable set, without a collection | After the MVP |
| Xolo and external agents as consumers, and tokens for external agents | After the MVP |
| Opaque access tokens and token introspection | After the MVP |
| MCP tool names, schemas and transport | #53 |
| Caching effective access, and lifting the 20,000 bound | Epic 9 review (#57) |
| An approximate vector ranking for large tenants: the MVP ranks exactly every chunk that passes the access filter | Epic 9 review (#57) |
| Relevance tuning and reranking | Epic 10 review |

## Exit criteria

- Retrieval: tests cover a hit found by meaning with no shared keyword, a
  hit on an exact term, no hit, a long natural-language query, both legs
  filtered before the limit, a collection with no readable document that
  calls neither the index nor the embedding service, the bound error, and a
  query embedded with the model of the profile it searches (#51).
- Non-leak tests cover a member of another tenant, of another organization,
  without a grant, with a revoked grant, with a removed team membership, and
  an administrator without a grant: no passage and no collection in any
  response (#51, #52).
- REST API: tests cover each error code with its status; a token with a bad
  signature, another issuer, a past expiry, another audience, and several
  audiences including the configured one; an unknown, suspended or non-member
  account; a member of another tenant on this host; the base origin; a
  deployment without the generic OpenID Connect provider; the query bounds at
  2000 and 2001 code points, a query of more than 16 words, which is accepted, a
  query with a control character, and a query with no letter or digit; a first
  request by a provisioned member who never signed in to the interface, which
  attaches the account, and one by a member whose account declares another
  identity, which is `forbidden`; a token with and without the platform
  permissions claim, which leaves the platform role unchanged; a refused
  request, which writes nothing; limits 1, 8, 0 and 9; `Cache-Control: no-store`
  on every response. A contract test fixes the request and response shapes, and
  Chat can run it (#52).
- MCP server: for one member and one query, it returns the same passages as
  the REST API, and refuses what the REST API refuses (#53).
- Chat end to end: a reply in a conversation linked to a collection cites
  passages returned by RAG; a member without a grant does not see the
  collection; a revoked grant is refused at the next turn; Chat explains an
  unavailable RAG (#55).
- No log line carries a query, a passage or a token (#51, #52, #53).
- `internal/architecture/readpath_test.go` keeps `reindex.Searcher` the one
  read path into the index (#51).
