# Epic 7: search in RAG

## Scope

Epic 7 lets a member search, from the interface, the documents they may
read: by their catalog metadata, and by keywords in their text, with
snippets. It covers the catalog search (#46), the keyword search with its
snippets (#47) and the Search screen (#48).

The search is lexical: it embeds no query and generates no text. It adds no
retrieval API or MCP server (epic 8), no semantic or hybrid retrieval (epic
8), and no relevance tuning (epic 10).

## Choices

### Who searches what

- Every member of an organization may open the Search screen: it needs no
  organization permission, since it shows only what the member may read.
- A search covers only the catalog entries the effective access service of
  epic 6 returns for the member: those linked to a collection granted to
  them, directly or through a team. A search that names a collection the
  member may not read gets the same answer as an unknown collection, not
  found, and never falls back to the rest of the readable set.
- Administration rights open no content, as epic 6 decided: an
  administrator without a grant finds nothing. A document in no collection
  appears in no search; its metadata stays on the Source catalog and
  Collection documents screens, which are administration, not search.
- The readable set is applied in the query, before filters, counts, sorting,
  pagination and the limit, so no page, count or filter choice is built from
  an entry the member may not read. An empty readable set returns no result
  without querying the catalog or the index.
- Effective access is read on every request: a revoked grant, a removed link
  or a suspension takes effect on the next search.
- The search uses the bound of epic 6: a readable set above 20,000 entries is
  an explicit error, which the screen explains with an invitation to search
  one collection; it is never truncated.

### Suspension

- The index data of a suspended tenant or organization is kept, and nobody
  searches it while the suspension lasts: effective access requires an
  active tenant, organization, account and membership, and for a team grant
  an active team and team membership. Searching resumes when the suspension
  ends, without reindexing.
- A disabled source stops synchronizing; its documents stay in the catalog
  and in the index, and stay searchable through their collections.

### Catalog search

- Filters: a text the name or the path contains, compared without case and
  matched literally (no pattern character); the content type; the source;
  one readable collection; and a range of modification dates, both bounds
  inclusive, either one optional. The source and collection choices list
  only those the member may read through the readable set.
- Filters combine with AND. A filter left empty selects everything readable.
- Results are ordered by path, then by entry identifier, as the Source
  catalog screen orders them, and paged by a cursor of 50 entries that
  continues after the path and identifier of the last one. The cursor names
  that entry: one that left the catalog starts again from the first page,
  and one that is no longer readable still positions the page, its path
  never shown. No total is shown.
- Filtering runs in the database, under the tenant, inside the query that
  applies the readable set (#46).

### Content search

- Keywords search the passages of the profile the organization serves, in
  the PostgreSQL full-text index of amoxtli, through `reindex.Searcher`, the
  one read path into the index. No query is embedded: the vector leg is not
  used by this search.
- Matching follows amoxtli v0.19.0, unchanged: it detects the language of
  each passage when it is written and of each query when it runs, among
  the configurations PostgreSQL ships, such as English, French, German or
  Spanish. A text of a detected language is stemmed and its stop words are
  dropped under that language, always unioned with the `simple`
  configuration, so the literal forms of content words still match; when
  the language of a query is detected reliably, its stop words are dropped
  from both, so they match nothing. A text whose language is not
  detected reliably falls back to `simple`, the configuration of the serving
  profile; a query is short, so most queries fall back to it, and their
  stop words then match like other words. Matching ignores case and accents
  (`unaccent`) in every case.
- A query is a list of plain terms that amoxtli ORs together. Quotes,
  operators and wildcards are never syntax: the text-search parser treats
  them as separators between terms. A query holds 1 to 200 characters and
  at most 16 words, counted as whitespace-separated words before amoxtli
  parses them; a longer one is refused as invalid.
- Keywords combine with the catalog filters in one request: the filters
  narrow the readable set in the database, and the index searches only
  among the remaining entries, before ranking and the limit. The readable
  set is computed once per request.
- Keyword results are ranked by score, best first, one result per document,
  and are not paged: the screen shows the best 20 documents and asks for a
  narrower query beyond them. amoxtli bounds a search by passages: the
  search asks for 100 and keeps the first 20 documents, fewer when a few
  documents hold most of the matched passages. The score ranks results within one response
  only and is not shown.

### Snippets

- A snippet is built at query time from the passage text the index already
  keeps, as decided in epic 1, and only for passages of documents that
  passed the readable filter. No other text is persisted for it: it is never
  stored outside the index, never cached and never logged.
- The index adapter reads the text of the matched passages back from its
  own schema, by document and passage, under the organization of the
  search. amoxtli v0.19.0 keeps that text but offers no method to read it,
  so the read is tied to its tables, and an amoxtli upgrade reviews it as a
  schema change (#47).
- A result shows at most 3 snippets, one per matched passage, best first,
  each at most 200 characters, cut on word boundaries around the first
  match. Matched terms are marked with `<mark>` and bold text, never by
  color alone. A snippet is escaped when rendered.
- Marking is approximate: the search marks a word that shares, folded to
  lower case without accents, a prefix covering all but two letters of a
  keyword of at least three letters, which approaches the stemming of the
  index without reproducing it. A snippet whose passage has no marked word
  starts at the start of the passage.
- Lengths of queries and snippets count Unicode code points of the raw
  text, before marking and escaping.

### Result shape

- A result is one document: its name, its path, the name of its source, the
  readable collections that hold it, and, for a keyword search, its
  snippets.
- No result links to the external source. The S3 and SMB connectors have no
  browsable address, and none is invented; a link per connector comes with
  the first connector that has one.
- A result opens nothing else: RAG never serves the document itself.

## Personal data

- Queries, snippets, document names and paths are personal data of the
  organization. Logs and errors carry tenant, organization, collection,
  entry and account identifiers only, never a query, a snippet, a name or a
  path.
- A query is not persisted. A snippet is passage text, removed with the
  passages by the purge of its owner.
- The leakage tests of the
  [security and GDPR checklist](../security-privacy-checklist.md) cover
  search: no result, count, filter choice or snippet comes from an entry
  outside the readable set.

## Deferred

| Topic | Owner |
| --- | --- |
| Use of the vector leg, and hybrid retrieval | Settled: hybrid in retrieval, not in this search, [epic 8 review](08-exposure.md#retrieval) |
| Caching or materializing effective access, and lifting the 20,000 bound | Epic 9 review |
| Choosing or forcing the language of a query or a passage, or disabling language detection, which needs an amoxtli option or a new indexing profile | Epic 10 review |
| Query syntax beyond plain terms: phrases, exclusions, wildcards | Epic 10 review |
| Paging keyword results, and relevance tuning | Epic 10 review |
| A link to the external source, per connector | The review of the first connector that has a browsable address |

## Exit criteria

- Catalog search: tests cover each filter, their combinations, the date
  bounds, ordering, the cursor and a stale cursor (#46).
- Non-leak tests cover a member of another tenant, of another organization,
  without a grant, and an administrator without a grant: no result, no
  count, no filter choice and no snippet (#46, #47).
- An empty readable set queries neither the catalog nor the index, a set
  above the bound is an explicit error, and a named unreadable collection is
  not found (#46, #47).
- Keyword search: tests cover a match, no match, accents and case, an
  English and a French query matching an inflected form, quotes and
  operator characters as separators, an over-long query refused, and
  filters combined with keywords before the limit (#47).
- A snippet comes only from a readable passage, holds at most 200
  characters with its matches marked, and is escaped in the page (#47, #48).
- A revoked grant and a suspension take effect on the next search (#46,
  #47).
- The Search screen has handler tests for the full HTML document and the
  HTMX fragment, including no result, an invalid query and the bound error,
  and its keyboard, mobile reflow and screen-reader checks are done (#48).
- No log line carries a query or a snippet (#46, #47, #48).
