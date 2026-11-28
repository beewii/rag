# Epic 6: collections and access

## Scope

Epic 6 groups the documents of an organization into collections and grants
them to members and teams. It covers the collections context, the link
between catalog entries and collections, the grants, the effective access
service that every read path asks, the index filter that applies it, and the
Collections, Collection documents and Collection access screens.

It adds no search screen (epic 7), no retrieval API or MCP server (epic 8),
and no inheritance of native source permissions (a later extension).

## Choices

### Two meanings of collection

- A collection of RAG is a business grouping of documents and the unit of
  access, distinct from a source and from an index.
- amoxtli also has collections. The index adapter uses exactly one per
  organization, named by the organization UUID, as the organization
  boundary of a schema that has no scope column and no RLS
  (`internal/adapter/driven/amoxtli/document.go`, `adapter.go`). It stays
  that, and only that: a RAG collection is never an amoxtli collection, and
  collection membership is never written to passages.

### Collections

- A collection belongs to one organization. It has a stable identifier, the
  reference Chat links a prompt to, a name unique within the organization,
  and an optional description.
- Collections are flat: a collection has no parent, as teams have none.
- Collections, their links and their grants are organization data: they
  carry `tenant_id` and `organization_id`, with composite foreign keys,
  forced RLS and tenant-leading indexes, and take part in the
  [resource lifecycle](../resource-lifecycle.md): write barrier, export
  coverage and purge (#41, #42, #43).
- Removing a collection, after a confirmation, removes its links and its
  grants in the same transaction.

### Collection content

- A document enters a collection only by an explicit link between a catalog
  entry and a collection of the same organization, set from the Collection
  documents screen for one or several selected documents at a time.
- The link is many-to-many. A document in two collections is readable
  through either of them; a document in no collection is readable by no
  member.
- Membership by rule, by folder or by source is not in the MVP.
- A link leaves with its catalog entry: when the removal rule takes the
  entry out, or its source is removed, its links go in the same
  transaction. Removing a link takes effect on the next request, without
  reindexing (#42).
- Removing a source removes the links of its entries in its own
  transaction, although the entries wait for the cleanup of the source: an
  entry whose source is removed is never listed nor linked again.
- The Collection documents screen lists the documents of a collection and
  removes a selection; its add page lists the entries of the organization
  that the collection does not hold, filtered by source and by a text the
  name or the path contains. A change holds at most 100 documents and is
  all or none: a selected entry that left the catalog refuses it.

### Access model

- A grant gives one collection to one subject of the collection's own
  organization: a member, named by the account of their organization
  membership, or a team. Identity-provider groups are not subjects, and
  there is no grant to the whole organization: access is always explicit.
- A grant carries one right, read: search the collection and retrieve its
  passages. The schema holds no right column; another right would be a new,
  explicit migration.
- Teams grant no access by themselves. A grant that names a team is what
  opens the collection to its members.
- In the MVP, these grants are the business access control. Inheriting
  native permissions from sources can come later; links and grants are kept
  apart from sources so that it can.

### Effective access

- One core service of the collections context answers, for a member of an
  organization, the set of collections they may read: the collections
  granted to them directly, and those granted to a team they belong to.
  Grants add up: removing one path leaves the others. It also answers the
  catalog entries linked to those collections, or to one of them, which is
  what a search filters by: no read path reads the links itself.
- A grant counts only while every link of its path is active: the account,
  its organization membership and the organization, and for a team grant
  the team and the team membership. Suspension keeps the grant, which works
  again when the suspension ends.
- The service reads the current rows on every request, with no cache and no
  reindex, so a revoked grant, a removed link or a suspension takes effect
  on the next request. A request already running finishes with the access
  it started with.
- A tenant role never opens content, and administration rights open none
  either (see [Administration](#administration)).
- Every read path asks this service: the search screen (epic 7), the
  retrieval API and the MCP server (epic 8). The member comes from the
  session, or from the verified token for the `rag` audience, which is never
  persisted. Consumers in other core contexts reach the service through a
  port they own, which an adapter wires to it, so core packages keep their
  boundaries (#43).

### Relation to the index

- Links and grants live in the organization tables, never in the index. The
  index write records the catalog entry identifier of each document as
  amoxtli document metadata under the key `_rag_entry`, which does not
  change passages or vectors. The `_` prefix is the one amoxtli reserves to
  the application: the key stays filterable and is never published.
- A search receives, from the effective access service, the entries the
  member may read: the entries linked to a readable collection, or to one
  readable collection the request names. The amoxtli adapter keeps the
  organization collection and adds an `In` filter on the entry key through
  `SearchFiltered`, which the PostgreSQL index of amoxtli v0.19.0
  implements (`index.FilterableIndex`). The filter applies before ranking
  and before the limit, so passages the member may not read never take a
  place in the results.
- A request that names a collection the member may not read gets the same
  answer as an unknown collection, not found, and never falls back to the
  rest of the readable set.
- An empty readable set returns no result without querying the index.
  Never send an empty filter: amoxtli reads it as no filter, which matches
  every document. An index that does not offer filtering is an error,
  never an unfiltered search.
- amoxtli v0.19.0 binds three parameters for each value of an `In` filter,
  and PostgreSQL accepts at most 65,535 in one query, so a readable set
  above about 21,800 entries cannot be sent. The bound is 20,000 entries
  (#43): a search over a larger set is an explicit error, never a truncated
  filter; lifting the bound is deferred.
- A document indexed without the entry key matches no filter, so it is
  unreachable until it is indexed again: migration 000035 queues the task
  of every indexed document again, under every profile, at reindex
  priority, and the worker writes each document with its key. The indexing workers stop
  before it runs.
- `reindex.Searcher` is the one read path into the index. A test of
  `internal/architecture` fails when production code outside it, the
  access service and the index adapter calls effective access or the index
  search.
- Grant, link and suspension changes never reindex. The search reads the
  serving profile, as epic 5 decided.

### Administration

- A new organization permission, `manage_collections`, held by `org:owner`
  and `org:admin`, creates, renames, describes and removes collections,
  links documents to them and grants them. The HTTP adapter checks it
  before any use case, as it checks `manage_sources` (#41).
- `manage_collections` opens no content. Its screens show the catalog
  metadata needed to choose documents, as the Catalog screen does for
  `manage_sources`, but never a passage or a search result. An
  administrator who wants to read a collection grants it to themselves,
  which leaves an audit fact.
- Writes record audit and change facts through
  `persistence.RecordResourceEvent`: one for each collection change, link
  added or removed, and grant given or revoked. A link that leaves with a
  catalog entry the removal rule of synchronization takes out records none,
  as the entry records none: no member asked for it, and the data plane role
  may name only a member as the actor of a fact.

### Removal of a subject

- Removing an organization membership removes the grants that name that
  account in the organization, in the same transaction, with one audit fact
  per grant, as it already removes the account from its teams.
- Removing a team, which requires it to have no members, removes the
  grants that name it, in the same transaction, with one audit fact per
  grant.
- A purge of a member removes the grants that name it, and the facts of
  those grants, whose key names the member.
- A grant never outlives its subject, so recreating an account or a team
  restores no access.

### Managed mode

- Members, memberships and teams come from Console and stay read-only in
  RAG. Collections, links and grants are local to RAG in both modes: no
  collection route takes the console write gate, so
  `RAG_RESOURCE_OWNERSHIP` never makes them read-only.
- A grant names a member or a team by the identifier Console provisioned.
  The cascades above are a step of the persistence adapter's removal of a
  membership or a team: they run inside the provisioning transaction that
  removes it, and a deletion from Console revokes the grants at once.

### Personal data

- A grant that names a member links a person to the collections they read;
  a team grant does so through the team. Grants are organization personal
  data, shown only to holders of `manage_collections`, exported with the
  organization, and removed with their subject, their collection, or their
  owner's purge.
- Logs and errors carry tenant, organization, collection, entry, account
  and team identifiers only, never a collection name or description, a
  document name or path, a search query, or a passage.
- The leakage tests of the
  [security and GDPR checklist](../security-privacy-checklist.md) cover
  collections: no search, API or MCP response returns a passage outside
  the collections the member may read.

## Deferred

| Topic | Owner |
| --- | --- |
| Identity-provider groups as grant subjects | A later extension |
| Membership by rule, folder or source | The review that asks for it, after the MVP |
| Rights other than read, such as delegated collection management | The review that asks for it, after the MVP |
| Inheriting native permissions from sources | A later extension |
| Caching or materializing effective access, and lifting the bound on the readable entry filter, for large organizations | Epic 9 review ([epic 7 review](07-search.md#deferred)) |
| Whether the index of a suspended owner stays searchable | Settled: searched by nobody while it lasts, [epic 7 review](07-search.md#suspension) |

## Exit criteria

- An administrator creates, renames, describes and removes collections; a
  collection of another tenant or organization cannot be read or changed;
  `manage_collections` is held by owner and admin only (#41).
- Tests refuse a link across organizations, and prove that a document
  removed from a collection, or from the catalog, is no longer reachable
  through it, with no reindex (#42).
- Tests of the effective access service cover a direct grant, a team grant,
  both at once with one revoked, a revoked grant, a suspended account,
  membership, team and team membership, a removed membership and team, a
  member of another organization, a document in two collections and one in
  none, an administrator without a grant, who reads nothing, and a request
  naming a collection the member may not read, which answers not found (#43).
- Index tests prove that passages outside the readable set never take a
  place in the limit, that an empty set returns nothing without a search,
  that a set above the bound is an error, and that a document indexed
  without the entry key is unreachable (#43).
- A test fails if a read path obtains collections or searches the index
  without going through the effective access service (#43).
- The Collections, Collection documents and Collection access screens have
  handler tests for the full HTML document and the HTMX fragment, and
  every migration pair is tested in both directions (#41, #42, #43).
