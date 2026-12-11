// Package config loads and validates the application configuration.
//
// The process reads only environment variables carrying the RAG_ prefix;
// it never reads .env files itself. Every new field gets a sensible default
// in its env tag and an explicit rule in Validate. Configuration stays a
// plain value type with no behavior beyond validation, except for values that
// are strictly derived from another field, such as provider callback URIs.
// Production keeps migration, data-plane, provisioning and webhook database identities
// distinct, and refuses SMTP credentials without STARTTLS because net/smtp
// would reject them at send time. TrustedProxies stays empty for direct
// exposure; TrustedProxyPrefixes parses it for the HTTP adapter.
// ConsoleURL and ChatURL, empty by default, add Console and Chat to the
// application switcher; each is an absolute http or https URL of at most 2048
// characters without credentials, query or fragment, https in production.
// APIAudience, rag by default, is the one audience of 1 to 255 bytes with no
// whitespace or comma a retrieval API token must contain; the API allows a
// member APIRateLimitPerMember requests, 60, per APIRateLimitWindow, 1m,
// between 1s and 1m, and a body of APIMaxBodyBytes, 64KiB, between 1KiB and
// 1MiB.
// SourceAllowedNetworks, empty by default, lists the private networks, and
// outside production the loopback networks, that source connectors may dial;
// SourceAllowedPrefixes parses it with the same rules. SourceTestTimeout, 10
// seconds by default and at most 20, bounds a connection test run within a
// request; SourceDialTimeout, 5 seconds by default, bounds one connector dial
// and never exceeds the test timeout.
// The RAG_SYNC_* settings bound source synchronization: SyncInterval, 1 hour
// by default, between 5 minutes and 24 hours; SyncFullInterval, 7 days, from
// SyncInterval to 90 days, the longest a source that reports its changes
// goes without a complete discovery; SyncConcurrency, 4, from 1 to
// 64; SyncTenantConcurrency, 2, from 1 to SyncConcurrency; SyncLease, 5
// minutes, from 1 to 30 minutes and longer than the dial timeout;
// SyncMaxBackoff, 6 hours, from 1 minute to 24 hours; SyncRunRetention, 30
// days, from 1 hour to 10 years.
// The RAG_EXTRACTION_* settings bound the extraction of one document:
// ExtractionMaxBytes, 64 MiB by default, from 1 MiB to 1 GiB, read as a
// ByteSize (plain bytes, KiB, MiB or GiB); ExtractionMaxExpanded, 256 MiB,
// from ExtractionMaxBytes to 4 GiB; ExtractionTimeout, 10 minutes, from 1
// minute to 1 hour; ExtractionConcurrency, 4, from 1 to 64.
// OCRModels, empty by default, is the absolute path of the indecis-ocr
// models; OCRMaxPages, 500, from 1 to 5000; OCRMaxPixels, 40 million, from 1
// to 200 million; OCRConcurrency, 2 or ExtractionConcurrency when lower if
// left unset or empty, from 1 to ExtractionConcurrency.
// The RAG_EMBEDDING_* settings reach indecis-serve: EmbeddingURL, empty by
// default, which leaves indexing off, is an absolute http or https base URL
// with no userinfo, query or fragment, https outside development except for
// a loopback host; EmbeddingAPIKey, empty, at most 1 KiB of visible ASCII
// since it goes in a header, requires the URL; EmbeddingTimeout, 60 seconds,
// from 1 second to 10 minutes; EmbeddingBatchSize, 32, from 1 to 2048;
// EmbeddingConcurrency, 2, from 1 to 64. Neither the URL nor the key is ever
// quoted in an error. IndexProfile, bekko-a25m-384-v1 by default, is checked
// here for its syntax only, a name followed by -v and a version; the CLI
// checks it against the profiles the code defines and the migrations
// registered, so this package keeps its single core dependency.
// The RAG_INDEXING_* settings bound the indexing queue: IndexingConcurrency,
// 2 or ExtractionConcurrency when lower if left unset or empty, from 1 to
// ExtractionConcurrency; IndexingTenantConcurrency, 1, from 1 to
// IndexingConcurrency; IndexingLease, 5 minutes, from 1 to 30 minutes;
// IndexingMaxAttempts, 5, from 1 to 20; IndexingMaxBackoff, 1 hour, from 1
// minute to 24 hours; IndexingMaxPassages, 10000, from 100 to 100000.
// SourceCredentialKey and SourceCredentialRetiredKeys hold the source
// credential keys as id:base64 strings of 32 bytes; SourceCredentialKeys
// parses them, refuses retired keys without a current key and duplicate
// identifiers, and never quotes a key in an error. Both empty is a deployment
// without credential storage. The CLI builds the keyring, so this package
// keeps its single core dependency. Standalone allows
// an optional mTLS provisioning listener; managed requires it. ResourceOwnership
// overrides mode defaults per built-in type with local or control_plane. Any
// explicit control_plane owner requires the listener. Ownership returns a fresh
// effective map; LocalAdministration derives platform/auth composition. Provisioning budgets default to
// 600 requests per URI per minute. The limit must be positive and the window
// between one second and one minute to keep retry delays bounded.
// Managed webhooks have independent polling, timeout, lease, attempts and
// retention settings. The lease exceeds the timeout; optional PEM roots extend
// system trust. Startup validates all four database URLs, including in standalone.
//
// This package deliberately imports tenancy/domain for hostname normalization
// so the configured base hostname is accepted by exactly the same rule as a
// provisioned tenant hostname. Two implementations would drift, and a host the
// configuration accepts but the resolver rejects is a startup that looks
// healthy and serves nothing. Keep this the only core dependency here; anything
// beyond validation helpers belongs in an adapter.
// DefaultLocale must name a catalog of internal/i18n by its canonical tag; it
// is the language of last resort for pages and the language of access emails.
// DeletionRetention defaults to 30 days (one second through ten years); it is
// persisted when deletion is scheduled. PurgePollInterval defaults to one minute
// (one second through one hour). Expiry alone never authorizes a purge.
// SourceURL is the AGPLv3 section 13 source offer. It may be empty only in
// development; otherwise it must be an absolute https URL of at most 2048
// characters, without credentials, fragment, out-of-range port or surrounding
// whitespace. Validation errors never echo the value.
// PluginsDir enables plugins when set and must carry no NUL or surrounding
// whitespace. PluginsStartTimeout (one second through two minutes) bounds a
// plugin handshake; PluginsRestartCooldown (one second through one hour)
// spaces restarts; PluginsMemLimit is empty or a GOMEMLIMIT size.
// PluginsEventTimeout (one second through two minutes) bounds one event
// delivery, PluginsEventMaxAttempts (1 through 100) the deliveries of one
// event, and PluginsSlotTimeout (50 milliseconds through five seconds) the
// plugin slots of one page.
// PluginEnv holds every RAG_PLUGIN_<NAME>__<VAR> variable, read from the
// process environment by Load, by plugin name (NAME in lower case with '_' as
// '-') and then by VAR, with its value verbatim; the plugin host passes them
// to that plugin only. A key without "__", a NAME that is not a plugin name,
// a VAR that is not upper case, digits and underscores starting with a
// letter, a VAR the host sets (GOMEMLIMIT, PLUGIN_*) or a NUL in a value is
// refused, and the error names the key only. DATABASE_URL must be a
// postgres:// URL that logs in as rag_plugin_<name>, without a user
// parameter and with sslmode=verify-full in production, so a plugin never
// receives a host role; a plugin whose role
// name would pass 63 bytes, or named platform, the group of platform
// plugins, may not have one.
// PluginsSecretKey is empty, which refuses plugin secrets, or standard base64
// of exactly 32 bytes; PluginsSecretKeyBytes decodes it.
package config
