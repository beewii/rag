# Upgrading

Every release embeds its migrations. To upgrade:

1. Read the release notes of every version between the deployed one and the
   target, and apply what they ask before starting.
2. Back up the database.
3. Apply migrations with the owner URL, `rag migrate up`, or let `serve`
   apply them when `RAG_DATABASE_AUTO_MIGRATE=true`. In production, run them
   separately and keep owner credentials out of runtime processes; see
   [Deployment](deployment.md).
4. Replace every `serve` and `worker` process with the new version.
5. Check anonymously that the source link in the page header serves the source
   of the deployed revision.

## Changing the indexing profile

An indexing profile never changes in place. To move to another profile the
binary defines, set `RAG_INDEX_PROFILE` to it on the workers: each minute the
worker builds the target beside the served profile of every organization,
while content changes go to both, and switches an organization in one
transaction once its build is final. Search and retrieval keep reading the
served profile until then. Naming the served profile again cancels the
builds. After the switch, going back to the old profile is a full reindex
too: compare the results on a test deployment first. Once no organization
serves or builds the old profile, `rag index retire-profile <profile>` drops
its index.

Migration `000047` registers a second profile, `bekko-a25m-fr-384-v1`, for
French content. Nothing uses it until `RAG_INDEX_PROFILE` names it. Before
that, serve [its model](deployment.md#french-model) beside the current one,
and keep the current one until every organization has switched: moving
reindexes every document, and needs the space of both indexes meanwhile.

## Plugin activation

From migration `000040`, a tenant plugin serves no tenant until the platform
administrator offers it on `/platform/plugins` and the tenant owner enables
it on `/admin/plugins`: after the upgrade, every tenant plugin is off. Plan
the offers and tell the tenant owners before upgrading. A managed deployment
offers every tenant plugin it loads to every tenant when `serve` starts, and
the tenant owners enable it. Platform plugins are
not affected. Before removing a plugin from `RAG_PLUGINS_DIR`, run
`rag plugins uninstall <name>` with the servers and the worker stopped.

## Plugin database roles

Migration `000041` needs the groups `rag_plugin` and `rag_plugin_platform`,
`NOLOGIN NOSUPERUSER NOBYPASSRLS`, and aborts without them, even when no
plugin is installed: create them before upgrading, as
[Deployment](deployment.md#plugin-roles) shows, with the role and schema of
each plugin that keeps data. Its rollback drops the `plugin_api_v1` views and
keeps every plugin role, schema and its data. A plugin object that depends on
a view, such as a plugin's own view over `plugin_api_v1.members`, makes the
rollback stop with a dependency error that names it, before anything is
dropped, and records version 40 as dirty while the objects of 41 remain.
Restore version 41 as the owner, check that exactly one row changed, drop
that object or uninstall the plugin, then run `rag migrate down` again:

```sql
UPDATE schema_migrations SET version = 41, dirty = false WHERE version = 40 AND dirty;
```

## Rollback

Prefer a forward fix to a rollback once production writes happened.
`rag migrate down` reverts one migration at a time, and some down migrations
discard data or refuse to run while data exists: the pages that describe a
feature say which. In particular:

- rolling back `000006` discards sessions, platform audit and outbox history,
  and expands global identity links back onto tenant accounts;
- the index schemas, sources, collections, their documents and grants refuse
  to roll back while they hold data, and so does the per-organization profile
  table while an organization serves or builds a profile other than the first;
- rolling back the French indexing profile (`000047`) refuses while it is the
  target, an organization serves or builds it, or one of its index schemas
  holds a table, even empty: a worker creates them when it deletes a document,
  whether the profile is used or not. Run
  `rag index retire-profile bekko-a25m-fr-384-v1` first, only to roll back: a
  retired profile cannot be used again until the migration is run anew;
- rolling back the synchronization schedule discards run history and refuses
  while a source cleanup is pending; rolling back the indexing queue discards
  the tasks, which the next synchronization queues again; rolling back the
  extraction outcome drops it from the catalog;
- plugin activation (`000040`) refuses to roll back while any offer,
  activation or activation audit row exists;
- the plugin tenancy commands (`000042`) refuse to roll back while a platform
  fact names a plugin, and the member limit (`000043`) while a tenant has a
  limit;
- rolling back plugin events (`000044`) discards the position of every
  plugin in the change feed and its failed events: after migrating up again,
  each plugin starts at the feed horizon and misses the events in between.

## Source URL requirement

`RAG_SOURCE_URL` is required outside development. Every command that loads
the configuration (`serve`, `worker`, `migrate` and the others) fails
validation without it. Set it to the public https location of the source code
of the deployed build, including your own changes: every page links to it, as
AGPLv3 section 13 requires.
