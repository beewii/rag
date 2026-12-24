// Package persistence is the driven adapter for PostgreSQL connectivity
// (pgxpool) and embedded, versioned SQL migrations. It implements the auth,
// tenancy, platform, and access-email stores. Every tenant-scoped operation runs in a transaction
// with a transaction-local app.tenant_id setting so PostgreSQL row security
// remains active for reads as well as writes and cannot leak through the pool.
// Query paths use withTenantReadOnly so PostgreSQL rejects an accidental write.
// Principals, identities, browser flows, sessions, platform events, and the
// operational outbox are global. The data-plane role owns the outbox delivery
// lifecycle, including retention deletion. Narrow SECURITY DEFINER functions
// resolve only the active tenant accounts of one principal and never
// organization data.
// Owner-changing mutations first take a transaction-scoped advisory lock keyed
// by tenant or organization, before reading or locking individual owners.
// Provisioning and console writes share these locks across connections and
// replicas. Read-committed write transactions re-read counts after the lock;
// bootstrap remains allowed, and inactive owners do not count. Organization
// owners count membership state independently of account or ancestor status.
// Tenancy console mutations then check the last-owner invariant, apply
// the change, and append the audit record in one transaction, so an applied
// change can never lack its record and the invariant cannot lose a race.
// Standalone platform tenant creation similarly commits the tenant, optional
// domain, first owner account, Home organization and owner membership, access
// email, and both global and tenant audit records as one unit. The owner
// account is linked immediately only when its email matches the platform
// actor's verified principal email. Managed ensure operations remain
// independent and never bootstrap implicit organization access. Rejected owner
// transitions roll back all fields and timestamps and append no audit event.
//
// Migration 000009 journals every effective provisioning PUT with an explicit
// URI actor and request ID. Each upsert takes its scope lock (tenant owners,
// domain, organization owners, team or team membership), then locks its row,
// then compares the declared fields of the version it replaces, read in a CTE,
// with those it returns, independent of timestamp collisions; PostgreSQL 17 has
// no OLD/NEW in RETURNING. Without the scope lock, two concurrent first writes
// both find no row and both report a creation. A key hidden by row security in
// another tenant gets a plain insert, whose unique violation is a conflict.
// Restricted triggers assign a
// shared sequence and publish identifier-only facts from both audit journals.
// The data plane cannot read or write global publication; the provisioner can
// read it and refresh its safe horizon, but cannot insert into it directly.
// refresh_change_horizon runs in a short read-committed transaction and uses a
// nonblocking exclusive advisory lock against shared writer locks. Readers must
// bound publication queries by that horizon. Historical audit is not replayed.
// Operator-only prune_change_history removes expired audit and a settled
// publication prefix; its retained floor bounds event cursors, even when empty.
// Rollback discards URI audit and all publication.
// ChangeStore refreshes the horizon in a separate committed transaction, then
// reads the floor, horizon and rows in one read-only repeatable-read snapshot.
// Migration 000010 persists the feed UUID shared by replicas; rolling it back
// and reapplying changes the source without deleting publication rows.
// Conditional Ensure writes check the existing row timestamp under FOR UPDATE
// after scope locks and before owner guards, upserts and journal writes. Missing
// or stale resources fail without mutation; nil conditions remain unconditional.
// Without an explicit identity, EnsureUser clears principal_id when email changes, in the
// same upsert and transaction as the representation and audit fact. Row locking
// serializes this detachment with sign-in attachment. Existing sessions and
// handoffs cannot authorize the detached account because account resolution
// reads its current principal_id; other accounts and global sessions survive.
// Migration 000011 adds subscriptions and one pending delivery per subscription.
// The dedicated rag_webhook role reads publication and signing secrets but
// cannot read account/session data. Enqueue copies immutable CloudEvents bytes
// and advances a subscription checkpoint atomically, locking the retention
// state against pruning. Claims use SKIP LOCKED; lease UUIDs and configuration
// generations fence acknowledgements. The restricted maintenance function runs
// journal, orphan-principal and terminal-delivery retention under its owner.
// Subscription public timestamps exclude secret rotation. Rollback drops the
// webhook queue and secrets, preserving publication and feed identity.
// Migration 000012 stores the declared identity on users, permits NULL verified
// principal emails and enforces one account per principal per tenant. Only the
// provisioner can execute provision_identity; it cannot directly write global
// identities. That function locks the principal before account row locks, as
// sign-in does. Failed conditions and conflicts roll back even newly created
// principals. Email attachment skips explicit identities and already occupied
// tenant links. Identity removal detaches; retaining it preserves the principal
// across contact email changes. Rollback refuses email-less principals and then
// drops declaration metadata while preserving existing principal links.
//
// Migrations live in internal/adapter/driven/persistence/migrations as
// numbered up/down pairs and ship inside the binary; they are the only way the
// schema changes. Migration 000008 preserves account updated_at during identity
// attachment and adds a persistent cursor key readable only by the provisioner
// (and migration owner), plus bytewise hostname pagination indexing. Replicas
// sharing a database share the key. Rolling back 000008 invalidates its cursors.
// ProvisioningReadStore uses typed, paginated queries separate from console
// authorization. Scoped lists check their parent under RLS; each result reads
// its representation and timestamp together, including suspended resources.
// Sign-ins and local no-op writes preserve representation timestamps.
// Rolling back defaults to a single step; a full rollback
// requires the explicit down-all action because it may destroy data.
//
// This adapter may implement ports owned by a core context. Core packages must
// never import persistence or its PostgreSQL types.
// Migration 000013 adds hashed logout replay keys and a principal logout time.
// Revocation locks the principal and commits the guard, session/handoff deletion
// and time together. Handoff creation rejects older authentication starts;
// completion locks that same principal before atomically consuming and rotating.
// Both workers purge expired guards through a restricted database-time function.
// Rollback removes only replay guards and logout times. Legacy pre-000006 SQL
// and direct session seeding are test helpers, absent from the production binary.
// Migration 000014 adds optional identifier key/version metadata to tenant audit
// rows. RecordResourceEvent accepts context-neutral adapter values in the caller's
// transaction; built-in console/provisioning writers use it too. Product facts
// share sequence, horizon, feed, webhooks and retention. RLS and actor-column
// grants remain enforced; explicit metadata cannot override built-in resources.
// Rollback preserves audit text and publication but removes audit key/version
// metadata. Stop product writers before restoring the built-in-only publisher.
// Migration 000015 grants the provisioner DELETE on domains and memberships
// only. Deletion locks the hostname or organization owner set, checks conditions
// and journals the old version before removal in the same transaction. Rollback
// revokes grants; it cannot restore deleted rows. Export reads seven built-in
// families in one read-only repeatable-read snapshot under tenant RLS, omitting
// principal IDs and secrets. Operator-only DetachWebhooks checks a recorded
// platform administrator and removes subscriptions/deliveries atomically;
// resources, identities, sessions, audit and publication survive.
// Migration 000016 adds irreversible scheduled deletion and an export receipt
// gate. Normal mutations acquire a shared lifecycle barrier before row locks;
// schedule/purge use its exclusive counterpart. Deleted roots freeze descendants.
// Purge uses narrowly granted owner functions under explicit RLS context and
// commits product cleanup, dependent deletion, actor sanitization, publication
// removal and a global terminal fact atomically. Failed hooks/FKs roll back.
// Parent table DELETE is never granted to a runtime role. Rollback refuses
// pending deletions and cannot restore purged data.
// Migration 000017 adds forced-RLS teams and team memberships. Team UUIDs are
// instance-unique; memberships reference the organization membership, which a
// purge or deletion removes by cascade. TeamStore publishes keyed team facts,
// deletes only empty teams, and DeleteMembership revokes the member's team
// memberships with explicit facts first. Rollback refuses while teams exist.
// Migration 000018 lets a NOBYPASSRLS migration owner SELECT and UPDATE users
// only while app.tenant_id is empty, so the owner-run principal listing,
// resolution, attachment and orphan deletion see every tenant's accounts.
// Those functions refuse a tenant context (SQLSTATE 55000), so a caller inside
// a tenant transaction cannot narrow them to that tenant and miss or remove a
// principal still linked elsewhere. The unscoped UPDATE policy only reaches
// unlinked accounts, the ones attachment may link. Owner code
// that must stay scoped sets the tenant first; the owner never inserts or
// deletes accounts unscoped, and no runtime role may inherit the owner. A restricted-owner integration
// cluster covers this; rollback needs a superuser or BYPASSRLS owner again.
// Migration 000019 adds users.locale, empty or a canonical App Covenant tag
// under a check constraint, and returns it from
// resolve_active_principal_account so sessions carry it. EnsureUser writes and
// compares it with the other declared fields. UserStore.SetLocale, run by the
// application role, locks the account, writes only the locale and records an
// account.updated fact as the person, under the application's request ID, so
// the journal publishes member.updated.v1 in the same transaction; the stored
// value records nothing. Rollback discards every stored locale.
// Migration 000020 creates nothing: it checks that the vector and unaccent
// extensions are installed in public, where every tenant index search_path
// ends, and names the missing one otherwise. An administrator installs them,
// because vector is not a trusted extension. Rollback is a no-op.
// Migration 000021 gives each tenant one index schema, named by
// index_schema_name: idx_ and the 32 hexadecimal digits of the tenant UUID. A
// trigger creates it in the transaction that inserts the tenant, owned by rag
// with USAGE and CREATE for rag_app only, and existing tenants are backfilled.
// A schema left under that name is replaced when empty and refuses the tenant
// when it still holds objects. The migration revokes CREATE on public and on
// the database from PUBLIC and rag_app and aborts if rag_app still holds it.
// It also aborts unless rag inherits rag_app, an administrator step: the
// purge runs as rag on index tables that rag_app owns. Rollback refuses while
// an index schema holds a table, then drops the empty schemas; the revoked
// CREATE privileges stay revoked.
// Migration 000022 replaces the purge_product_resources hook with a call to
// purge_index_resources. A tenant purge drops the tenant index schema; an
// organization purge deletes the chunks and the document metadata whose source
// starts with rag://<organization UUID>/, and the chunks cascade to their
// collection links; a member purge removes nothing. The hook runs as rag on
// tables rag_app owns, so it locks the three tables and refuses one that
// carries a trigger, a rule or a row security policy instead of running it,
// or a link table that lost its cascade. A tenant the index never opened has
// no table and is skipped. Rollback restores the no-op hook.
// Migration 000023 adds sources, organization data local to RAG under forced
// row-level security, read and written by rag_app only. Their provider
// location is a JSON object without credentials, and names are unique per
// organization without case. A trigger freezes the sources of a deleted
// owner, and SourceStore takes the lifecycle barrier on every write, records
// identifier-only source facts, and keeps a connection test result without
// changing the version of the source. The foreign key on organizations has no
// cascade: purge_product_resources now deletes the sources of a purged tenant
// or organization, then calls purge_index_resources, and a hook that forgot
// them would make the purge fail. Rollback refuses while sources exist, then
// restores the 000022 hook.
// Migration 000024 adds source_credentials, one sealed credential per source:
// a format version, a key identifier, a nonce and a ciphertext, never a
// credential in clear. It cascades from its source, so removing or purging a
// source removes its credential, and the guard of sources freezes it for a
// deleted owner. SourceStore.ReplaceCredential advances the version of the
// source and records a source.credential_replaced fact with identifiers only;
// LoadCredential reads under the shared lifecycle lock and refuses a deleted
// owner. SourceCredentialRotation runs on the owner connection, tenant by
// tenant, and re-encrypts one credential per transaction, skipping rows a
// concurrent write holds. Rollback refuses while a credential exists.
// Migration 000025 adds catalog_entries, the document catalog of sources under
// forced row-level security, read and written by rag_app only: one row per
// source and provider identifier, compared and ordered bytewise, holding
// metadata only. It has a foreign key on the organization without cascade and
// none on the source: CatalogStore locks the source row FOR KEY SHARE in every
// write and refuses an absent source, and every read checks the source in the
// repeatable-read snapshot it reads the entries from, so the entries a
// removed source leaves wait for its cleanup. SourceStore locks
// its rows FOR NO KEY UPDATE, so a source edit never waits for a catalog
// write while a removal does. A page is one upsert that keeps entry UUIDs,
// records the run and clears the missed marker, and records no audit fact.
// The guard of sources freezes the catalog of a deleted owner, and
// purge_product_resources deletes the entries of a purged tenant or
// organization before its sources. Rollback refuses while an entry exists,
// then restores the 000023 hook.
// Migration 000026 adds source_schedules, one row per source without
// row-level security, holding identifiers, the due time, a pending manual
// trigger, the failure count and a lease, and source_runs under forced
// row-level security, which keep their cursor while running only. Existing
// sources are due at once. SourceStore.Create schedules a source, and
// SourceStore.Delete deletes its runs and turns its schedule into a cleanup,
// taking the lease back. SynchronizationStore claims a due source with FOR
// UPDATE SKIP LOCKED, counting the unexpired leases of its tenant again under
// an advisory lock on that tenant; every other write runs under the tenant
// context and the lifecycle barrier, locks the schedule row, and refuses a
// lease that expired or changed hands. A page, the cursor after it and the
// run counters commit in one transaction, the last page ending the run with
// them; a failure ending a run rechecks the source and its owner, and ends
// it cancelled when either is no longer active. The order of locks is the
// barrier, the source row, the schedule row, then runs and entries. The purge
// hook deletes runs and schedules first. Rollback discards run history and
// refuses while a cleanup is pending.
// Migration 000027 adds source_runs.discovered. The last page of a run sets
// it instead of ending the run; the sweep then removes, one fenced
// transaction per batch, only the entries missed earlier and still unseen by
// the run, after the worker deleted their index content, and Complete marks
// the unseen ones missed and ends the run in one transaction. Rollback drops
// the column: a run in progress resumed afterwards walks its source again.
// Migration 000028 adds the content revision and the extraction outcome of
// catalog entries, never extracted text. A page that synchronization sees
// change advances the revision and resets the outcome to pending in its own
// transaction; CatalogStore.RecordExtraction writes an outcome under the
// write barrier and the source lock, for the current revision only.
// Rollback drops the outcomes, which extraction obtains again.
// Migration 000029 adds index_profiles, the global registry of indexing
// profiles, which rag_app reads and only migrations write: an identifier, a
// storage number and a dimension, the code holding the rest of each
// definition, and registers bekko-a25m-384-v1 under storage 1. Each tenant
// then has one index schema per profile not retired, named by
// index_schema_name(tenant, storage): idx_, the 32 digits of the tenant and
// _p and the storage number. The tenant trigger creates the schema of every
// such profile, and registering a profile creates its schema for every
// tenant, both with the grants of 000021. The profile-less schema of 000021
// is dropped when its chunk, link and metadata tables are absent or empty
// and it holds no table amoxtli does not create; the migration aborts
// otherwise. purge_index_resources covers every profile
// schema of its tenant, through purge_index_organization, which keeps the
// checks of 000022. Rollback refuses while a profile schema holds a table,
// then restores the 000021 and 000022 functions and the empty profile-less
// schemas. ListIndexProfiles reads the registry.
// Migration 000030 adds indexing_tasks, one task per catalog entry and
// profile: identifiers, revision, state, classified reason, attempts, due
// time and lease, never text. Like source_schedules it has no row-level
// security and belongs to rag_app; its foreign key on the entry has no
// cascade, so every path that deletes an entry deletes its tasks first, and
// purge_product_resources deletes the tasks of its owner. Each committed
// catalog page queues the tasks of its entries under every profile not
// retired, a newer revision making a task pending again, and keeps the
// content state indexing recorded for an entry whose content did not change.
// IndexingStore claims a due task as SynchronizationStore claims a source,
// under the tenant cap, and every later write locks the entry, then the task,
// and checks its lease and revision. Removable, Remove, Forget and the removal
// of a source delete the tasks before the index content. Rollback discards
// the tasks.
// Migration 000031 adds organization_index_profiles, the profile each
// organization serves and the one being built for it, and index_target, the
// target the indexing worker records; identifiers only, without row-level
// security. Every organization that has a source serves the first profile,
// and a first catalog page gives a new one the target. A page locks the
// state of its organization FOR SHARE before its entries and queues the
// served and the built profiles only; the content state follows the served
// one. ReindexStore starts, cancels and switches builds under the state row
// lock, in the order source, state, entries, tasks; the switch waits for
// every build task of an enabled source to be final, a source outage being
// queued again, and records the content state from the new profile.
// RetireIndexProfile, run as the migration owner, locks the state table and
// refuses a profile in use. Rollback is refused while another profile than
// the first is served or built. For the Indexing screen, Failures reads the
// failed tasks of the served and the built profile with the name and the
// path of their entries, under the tenant, paged by path, and Retry makes
// pending again those tasks only, under the state lock.
// Migration 000032 adds collections, local to RAG like sources: a name unique
// within its organization without case, a description, and a composite key
// that later document links and grants reference. The table runs under
// forced row-level security, its foreign key on the organization has no
// cascade, and a trigger freezes the collections of an owner pending
// deletion; purge_product_resources deletes them first. CollectionStore
// writes under the lifecycle barrier and records one identifier-only fact per
// creation, edit and removal, an identical edit recording none. Rollback is
// refused while a collection exists, and restores the 000031 hook.
// Migration 000033 adds collection_documents, the links between catalog
// entries and collections, keyed by tenant, organization, collection and
// entry, with composite foreign keys on both sides that prove both belong to
// the same organization, and no cascade. CollectionStore links a selection
// all or none after locking the collection, then the sources and the entries
// of the selection in identifier order, so a removal of any of them waits
// for the links or refuses them. Every removal of a collection, a source, or
// catalog entries locks them, then removes their links through
// removeCollectionLinks in the same transaction, before the purge hook does
// for a purged owner. A link change records one fact for the member who asked
// for it; links that leave with the entries synchronization removes record
// none, as the entries do, since the data plane role may name only a member
// as an actor. Rollback is refused while a link exists, and restores the
// 000032 hook.
// Migration 000034 adds collection_grants: one row gives a collection to a
// member, by the composite key of its organization membership, or to a team,
// exactly one of the two, with composite foreign keys that prove both belong
// to the organization of the collection, and no cascade. rag_provisioner may
// read and delete them, since removing a membership or a team in the same
// transaction removes its grants, with one fact each for the actor of the
// removal; removing a collection does too, and the purge hook removes them
// first, for a member purge as well. Grant facts carry the member or team in
// their key, so a member purge erases them. CollectionStore reads effective
// access in one read-only statement whose every join names the tenant and
// the organization, over active tenants, organizations, accounts,
// memberships, teams and team memberships. Rollback is refused while a grant
// exists, and restores the 000033 hook. Migration 000035 queues the task
// of every indexed document again, so that it is written with its entry key;
// its rollback changes nothing.
// SearchStore reads the catalog for the search context in read-only tenant
// transactions: the readable set of the member is a bound uuid[] parameter of
// its WHERE clause, beside the filters, before the ordering by path and the
// limit, and the collection labels of a result are restricted to readable
// collections. Paths are stored COLLATE "C" and folded under the default
// collation of the database, which must be Unicode-aware, as the UTF-8
// clusters of the local stack and CI are, for a non-ASCII path to match
// without case. It relies on the primary and unique keys of catalog entries:
// an index the planner may prefer on freshly written rows, before their
// statistics, would turn a search over the readable set into a scan per
// entry.
//
// RetrievalStore names, for the retrieval service, the collection of a
// retrieval and the documents of its passages with their sources, in one
// read-only tenant transaction whose every join names the tenant and the
// organization; a document no longer in the collection is not named.
//
// UserStore.ResolveAPIMember resolves the member of a retrieval API token in
// one transaction: the identity rules of ResolvePrincipal without the
// platform role, then resolve_active_principal_account outside a tenant
// context, then the membership of an active organization under the tenant
// context; a refusal at any step rolls the whole transaction back. Concurrent
// first requests of one member converge: the principal and the identity are
// inserted with ON CONFLICT DO NOTHING and read back, and only an identity
// linked to another principal refuses.
//
// Migration 000036 adds plugin_configs and plugin_secrets under forced RLS,
// granted to the application role only, cascading from tenants and frozen
// while the tenant is pending deletion; its rollback refuses while rows
// remain. PluginSettingsStore seals secrets with AES-256-GCM, the nonce
// prefixed, and the additional data tenant|plugin|key; it records no audit
// fact, since plugin settings are not tenancy facts.
// Migration 000038 adds plugin_instance_configs and plugin_instance_secrets,
// the settings a plugin shares across tenants, without tenant or RLS, granted
// to the application role only; its rollback refuses while rows remain. The
// Instance methods of PluginSettingsStore seal with the additional data
// instance|plugin|key, which no tenant secret shares.
//
// Migration 000039 adds plugin_role_grants, the roles each plugin permission
// is granted to for the whole instance, without tenant or RLS: roles are
// checked against the six grantable ones, and the application role may only
// read and insert. PluginGrantStore seeds the default roles of a manifest
// with ON CONFLICT DO NOTHING, so a grant outlives a manifest that drops it,
// and reads the keys granted to a set of roles by plugin; the HTTP adapter
// counts only those the live plugin declares. The rollback refuses while
// grants remain.
//
// Migration 000040 adds plugin activation. plugin_offers and
// plugin_offer_tenants are instance data without RLS: an offer covers every
// tenant or the listed ones, with a revision that refuses a change from a
// stale read. plugin_activations and plugin_activation_events are under
// forced RLS, cascade from tenants and are frozen while the tenant is pending
// deletion; the audit stays out of tenancy_events. plugin_enabled_tenants(),
// owner-run and granted to the application role outside any tenant context,
// lists the tenants that enabled a plugin; plugin_activated_tenants() lists
// those it serves, for the plugin its session role rag_plugin_<name> names.
// PluginActivationStore locks the offer row: ReplaceOffer holds it for update
// and turns the plugin off, in the same transaction, for every live tenant
// the new offer leaves out, while Enable holds it in share mode, so the two
// serialize. OfferToAllTenants records an offer to every tenant without an
// actor and widens a narrower one; an offer to every tenant already recorded
// keeps its revision. LifecycleStore.PurgeDue calls the notice set by
// BeforeTenantPurge before each tenant purge it attempts,
// once pending_resource_purges confirms the deletion is still due.
// The rollback refuses while offers, activations or audit rows remain.
//
// Migration 000041 publishes plugin_api_v1, the frozen read contract of
// plugins, and aborts unless the groups rag_plugin and rag_plugin_platform
// exist as NOLOGIN NOSUPERUSER NOBYPASSRLS. Its security_barrier views, owned
// by rag, list explicit columns without email, display name or locale: seven
// tenant views, granted to rag_plugin, keep the rows of the tenants
// plugin_activated_tenants() returns, which rag_plugin may run since a view
// calls its functions with its reader's rights; two platform views of
// tenants and domains are granted to rag_plugin_platform. Policies FOR
// SELECT TO rag on organizations, organization_memberships, teams and
// team_memberships let the views read those tenants under forced RLS
// without a tenant context; the function returns nothing for a host session,
// so they widen no host read. Plugin roles get no grant on a core table or
// an index schema. The rollback keeps the plugin roles and schemas.
// Migration 000042 lets platform facts name a plugin actor (actor_uri, which a
// check limits to plugin URIs), lets
// the application role record tenant facts of a plugin through
// record_plugin_tenancy_event, which takes plugin URIs only, so it still
// writes no other URI actor, and gives it two tenant-only lifecycle functions:
// schedule_tenant_deletion over schedule_resource_deletion, and
// cancel_tenant_deletion over cancel_resource_deletion, which under the
// exclusive lifecycle lock clears deleted_at, keeps disabled_at, drops the
// deletion record with its export confirmation and records status_changed,
// and refuses once the purge is due, when the worker may be calling the purge
// hooks. Every function rag_app calls for a plugin takes plugin URIs only.
// Migration 000043 adds tenants.max_active_members, 0 for none; its
// tenant.limits_changed fact takes no feed sequence and is never published.
// Account activations in the console and provisioning stores check it after
// lockTenantOwners, which PlatformStore.SetTenantLimits takes too.
//
// Migration 000045 admits the plugin provider in sources: the location of a
// plugin source holds the plugin, the reference it issued and its label, and
// the source has no row in source_credentials. Its rollback refuses while a
// plugin source exists.
//
// Migration 000044 adds plugin_event_cursors, the position of each plugin
// in the change feed with the event it retries, its failed attempts, the time
// of the next one and a lease, and plugin_event_failures, the events a plugin
// failed every attempt of, identifiers only, the last 100 per plugin: both
// instance data without tenant or RLS, read and written by the application
// role. It reads no publication row: next_plugin_event, owner-run, returns
// the horizon and the first event of the given types after a sequence in
// one snapshot, never a collection grant, and the role may refresh the
// horizon. A statement trigger on change_publication sets history_lost_at
// on every cursor behind a row that retention or a resource purge deletes.
// PluginEventStore places a new plugin at the horizon it settles just
// before, claims under FOR UPDATE SKIP LOCKED with a lease committed before
// any call, moves the cursor to the horizon and ends any expired lease when
// no event of its types is left, and applies an outcome only under the
// lease of the claim (ErrLeaseLost otherwise).
// The rollback drops the cursors, so every plugin starts at the horizon again.
// Migration 000046 adds the mode of a run, discovery or changes, its
// change_token and discovered_at. The last page of a discovery records the
// token its connector reported and the time; a failure, a cancellation or a
// restart of a discovery clears both. Begin starts a run of changes when the
// latest ended run of the source keeps a token read with the same version
// of the source and a discovered_at within the full interval, and copies
// both to the new run; CommitChanges writes a page of changes, the removals
// Vanished marked, the token after it and the counters in one transaction,
// the last page ending the run and scheduling the next. The token lives on
// the runs, under their row-level security, and leaves with them. Rollback
// cancels the runs of changes in progress and drops the columns: the next
// run of each source walks a discovery.
// Migration 000047 registers the profile bekko-a25m-fr-384-v1 under storage 2,
// which creates its empty index schema in every tenant. Rollback refuses while
// it is the target, an organization serves or builds it, or one of its schemas
// holds a table, then drops those schemas and the registration.
package persistence
