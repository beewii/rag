// Package cli is the application's only composition root. It assembles the
// Cobra commands and concrete adapters, and owns the server lifecycle:
// configuration loading, logger construction, optional owner-role migration,
// provisioning composition, coordinated public/control-plane startup, and
// graceful shutdown of both listeners. Options.Build supplies the application
// version exposed by the provisioning manifest. The composition root also
// loads the persistent provisioning cursor key and feed UUID, and injects both
// resource and change read services into the managed listener. Every command
// that loads the configuration fails outside development without
// RAG_SOURCE_URL, the source code offer serve passes to the HTTP adapter as
// Options.SourceCodeURL.
// provision ensure supplies the reserved urn:rag:cli:provision actor and one
// generated request ID for all of its resource writes.
// The worker always drains access emails and performs their maintenance. When
// subscriptions are control-plane owned it also runs HTTPS webhook delivery
// using a separate database identity, with coordinated cancellation. Local
// subscription ownership refuses residual subscriptions at worker startup.
// provision export captures a feed cursor before a consistent resource snapshot,
// writing personal data only to a new 0600 NDJSON file with a completion digest.
// provision detach requires explicit webhook discard and owner credentials;
// operators must stop all writers first. Neither operation remaps identifiers.
// HTTP ownership derives from the same validated configuration for both listeners.
//
// Every external dependency (config loading, serving, migrations, output
// streams) is injected through Options so commands stay testable without a
// database or network. The composition root also owns the bounded, no-redirect
// HTTP client shared by identity-provider adapters. New commands must follow
// the same pattern instead of reaching for globals.
// Build commit is injected into the full manifest profile. Product adapters
// register additional provisioning Resources at this composition boundary;
// the application contains no production example resource.
// A third concrete worker loop purges acknowledged, expired resources in both
// modes through the dedicated maintenance connection, never owner credentials.
// One scope per transaction bounds failure; cancellation stops all loops.
// A fourth loop synchronizes sources as rag_app, in both modes: it shares the
// connectors and the credential keyring with serve, and deletes the index
// content of removed sources through the tenant indexes.
// A fifth loop indexes the catalog as rag_app, in both modes: it composes the
// extraction step of the sources context with the native extractors and
// indecis-ocr, the indecis-serve embedder, the index and the task store into
// the pipeline of the indexing context, through a bridge that copies the
// extracted text, since neither core imports the other. Without an embedding
// endpoint it claims nothing until it stops. Beside it, the reconciliation
// of the reindex context follows RAG_INDEX_PROFILE every minute.
// index retire-profile drops the index of a profile no organization serves
// or builds, through the owner connection, and refuses the target of
// RAG_INDEX_PROFILE.
// serve composes the sources use cases: the S3 and SMB connectors over the
// network policy of RAG_SOURCE_ALLOWED_NETWORKS, the credential keyring when
// a key is configured, and the source store, before any listener starts. It
// composes the console of the Indexing screen from the task store alone, and
// the search of the Search screen and the retrieval of the retrieval API on
// one effective access service, one catalog store and one index adapter,
// used for searches and passage reads only: a keyword search embeds no
// query, and retrieval embeds its query through indecis-serve when
// RAG_EMBEDDING_URL is set; opening a tenant index still runs the first-use
// setup of amoxtli. The retrieval API verifies its tokens with the generic
// OpenID Connect provider only, and bounds a request to 25 seconds, below
// the write timeout. serve closes the embedding client and the index before
// the application pool.
// source-credentials rotate builds the credential keyring from the RAG_*
// keys and re-encrypts every source credential under the current one through
// the owner connection, one credential per transaction. It prints counts
// only, never a key or a credential, and fails while any credential remains
// under another key.
// When RAG_PLUGINS_DIR is set, serve builds the plugin manager from the
// configuration, like the pools, and starts it just before the servers run.
// Its Shutdown is deferred after every pool and the index, so plugins stop
// once requests have drained and before the pools and the index close. The
// manager and the plugin activation service need each other: the service is
// built over hooks the manager is set on once built, before it starts. In
// managed mode, serve then offers every tenant plugin the manager loaded to
// every tenant, and fails if it cannot. It then runs one event delivery loop
// for each loaded plugin that declares event types, over the application
// pool, stopped and joined before the plugins and the pools close; the
// worker and plugins uninstall deliver no event.
// The worker, when RAG_PLUGINS_DIR is set, opens an application pool and
// starts its own plugin processes before its loops: the purge loop calls
// the tenant purge hook before each tenant purge, and synchronization and
// indexing reach connector plugins through the connector of plugin sources,
// which serve composes the same way over its own processes. They stop once
// every loop has returned, before that pool closes. A plugins directory the
// manager refuses fails the worker, as it fails serve. plugins uninstall starts one plugin alone, through an
// application pool, to call its uninstall hook, and changes no data.
package cli
