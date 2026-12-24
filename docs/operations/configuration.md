# Configuration

`make setup` and `make dev` create `.env` from `.env.dist` only when it is
missing. The Go process never reads `.env`; outside Make, inject `RAG_*`
variables with the shell, orchestrator, or secret manager.

## Variables

The exhaustive list, with provider variables, is `.env.dist`. The main variables are:

| Variable | Default |
|---|---|
| `RAG_HTTP_ADDRESS` | `:8080` |
| `RAG_DATABASE_URL` | local `rag_app` URL |
| `RAG_DATABASE_MIGRATION_URL` | local `rag` owner URL |
| `RAG_PROVISIONING_DATABASE_URL` | local `rag_provisioner` URL |
| `RAG_DATABASE_MAX_CONNS` | `0` (pgx default) |
| `RAG_DATABASE_AUTO_MIGRATE` | `true` |
| `RAG_DELETION_RETENTION` | `720h`; one second through 3650 days, fixed at deletion |
| `RAG_PURGE_POLL_INTERVAL` | `1m`; one second through one hour |
| `RAG_DEPLOYMENT_MODE` | `standalone` (`standalone` or `managed`) |
| `RAG_RESOURCE_OWNERSHIP` | empty; comma-separated `resource:local` or `resource:control_plane` overrides |
| `RAG_BASE_URL` | `http://localhost:8080` |
| `RAG_SESSION_TTL` | `336h` |
| `RAG_TENANT_CACHE_TTL` | `5s` (`0` disables, maximum `1m`) |
| `RAG_DEFAULT_LOCALE` | `en`; must name a catalog in `internal/i18n/locales` |
| `RAG_PLUGINS_DIR` | empty (plugins disabled); `./bin/plugins` in `.env.dist`, `/plugins` in the image |
| `RAG_PLUGINS_START_TIMEOUT` | `10s`; one second through two minutes |
| `RAG_PLUGINS_RESTART_COOLDOWN` | `30s`; one second through one hour |
| `RAG_PLUGINS_MEM_LIMIT` | empty, or a `GOMEMLIMIT` size such as `512MiB` |
| `RAG_PLUGINS_SECRET_KEY` | empty (plugin secrets refused), or standard base64 of 32 bytes |
| `RAG_PLUGINS_EVENT_TIMEOUT` | `10s`; one second through two minutes; bounds one event delivery to a plugin, its activation read included |
| `RAG_PLUGINS_EVENT_MAX_ATTEMPTS` | `8`; 1 through 100; failed deliveries of one event before it is recorded as failed and skipped |
| `RAG_PLUGINS_SLOT_TIMEOUT` | `500ms`; 50 milliseconds through five seconds; bounds the plugin slots of one page |
| `RAG_PLUGIN_<NAME>__<VAR>` | none; passed to plugin `<name>` only, as `<VAR>` (see [Plugins](../development/plugins.md)) |
| `RAG_CONSOLE_URL` | empty (Console absent from the application switcher); absolute URL without credentials, query or fragment, at most 2048 characters, `https` in production |
| `RAG_CHAT_URL` | empty (Chat absent from the application switcher); same rules as `RAG_CONSOLE_URL` |
| `RAG_SOURCE_URL` | empty; development only, otherwise an absolute https URL of at most 2048 characters, without credentials or fragment |
| `RAG_AUTH_OIDC_PLATFORM_PERMISSIONS_CLAIM` | `permissions` |
| `RAG_DEV_PLATFORM_ADMIN_EMAIL` | empty; development only |
| `RAG_AUTH_REQUEST_TTL` | `10m` |
| `RAG_AUTH_HANDOFF_TTL` | `1m` (maximum one minute) |
| `RAG_AUTH_DISCOVERY_TIMEOUT` | `10s` |
| `RAG_AUTH_PROVIDER_TIMEOUT` | `15s` |
| `RAG_AUTH_RATE_LIMIT_PER_CLIENT` | `30` per tenant, client, and minute |
| `RAG_AUTH_RATE_LIMIT_GLOBAL` | `6000` per tenant and minute |
| `RAG_API_AUDIENCE` | `rag`; one audience of 1 to 255 bytes, no whitespace or comma, that a retrieval API token must contain |
| `RAG_API_RATE_LIMIT_PER_MEMBER` | `60` retrieval API requests per member and window, in each process |
| `RAG_API_RATE_LIMIT_WINDOW` | `1m`; between `1s` and `1m` |
| `RAG_API_MAX_BODY_BYTES` | `64KiB`; between `1KiB` and `1MiB` |
| `RAG_TRUSTED_PROXIES` | empty (direct exposure, forwarding headers ignored) |
| `RAG_SOURCE_ALLOWED_NETWORKS` | empty (connectors reach public addresses only; loopback may be listed outside production) |
| `RAG_SOURCE_TEST_TIMEOUT` | `10s`; positive, at most `20s`, so a connection test fits the 30-second write timeout of the server |
| `RAG_SOURCE_DIAL_TIMEOUT` | `5s`; positive, at most `RAG_SOURCE_TEST_TIMEOUT` |
| `RAG_SOURCE_CREDENTIAL_KEY` | empty (credentials can be neither saved nor used); `id:base64` of 32 bytes |
| `RAG_SOURCE_CREDENTIAL_RETIRED_KEYS` | empty; comma-separated `id:base64` keys that only open credentials during a rotation |
| `RAG_SYNC_INTERVAL` | `1h`; 5 minutes to 24 hours between two runs of a source |
| `RAG_SYNC_FULL_INTERVAL` | `168h`; `RAG_SYNC_INTERVAL` to 90 days, the longest a source whose connector reports its changes goes without a complete discovery |
| `RAG_SYNC_CONCURRENCY` | `4`; 1 to 64 sources one worker runs at once |
| `RAG_SYNC_TENANT_CONCURRENCY` | `2`; 1 to `RAG_SYNC_CONCURRENCY` sources of one tenant all workers run at once |
| `RAG_SYNC_LEASE` | `5m`; 1 to 30 minutes, longer than `RAG_SOURCE_DIAL_TIMEOUT` |
| `RAG_SYNC_MAX_BACKOFF` | `6h`; 1 minute to 24 hours, the cap of the delay after a failed run |
| `RAG_SYNC_RUN_RETENTION` | `720h`; 1 hour to 10 years of run history |
| `RAG_EXTRACTION_MAX_BYTES` | `64MiB`; 1 MiB to 1 GiB read from one document, in memory |
| `RAG_EXTRACTION_MAX_EXPANDED` | `256MiB`; `RAG_EXTRACTION_MAX_BYTES` to 4 GiB a document may expand to |
| `RAG_EXTRACTION_TIMEOUT` | `10m`; 1 minute to 1 hour for one document |
| `RAG_EXTRACTION_CONCURRENCY` | `4`; 1 to 64 documents extracted at once by one worker |
| `RAG_OCR_MODELS` | empty (OCR unavailable); absolute path of the indecis-ocr models |
| `RAG_OCR_MAX_PAGES` | `500`; 1 to 5000 pages of one PDF |
| `RAG_OCR_MAX_PIXELS` | `40000000`; 1 to 200 million pixels of one image or rendered page |
| `RAG_OCR_CONCURRENCY` | `2`, or `RAG_EXTRACTION_CONCURRENCY` when lower; 1 to `RAG_EXTRACTION_CONCURRENCY` documents read by OCR at once |
| `RAG_EMBEDDING_URL` | empty (indexing off); base URL of indecis-serve, without userinfo, query or fragment, `https` except for a loopback host or in development |
| `RAG_EMBEDDING_API_KEY` | empty; the bearer key of indecis-serve, at most 1 KiB of visible ASCII, never logged; requires `RAG_EMBEDDING_URL` |
| `RAG_EMBEDDING_TIMEOUT` | `60s`; 1 second to 10 minutes for one request |
| `RAG_EMBEDDING_BATCH_SIZE` | `32`; 1 to 2048 texts in one request |
| `RAG_EMBEDDING_CONCURRENCY` | `2`; 1 to 64 requests one worker sends at once |
| `RAG_INDEX_PROFILE` | `bekko-a25m-384-v1`, or `bekko-a25m-fr-384-v1` for French; a profile the binary defines and the migrations registered, not retired |
| `RAG_INDEXING_CONCURRENCY` | `2`, or `RAG_EXTRACTION_CONCURRENCY` when lower; 1 to `RAG_EXTRACTION_CONCURRENCY` tasks one worker runs at once |
| `RAG_INDEXING_TENANT_CONCURRENCY` | `1`; 1 to `RAG_INDEXING_CONCURRENCY` tasks of one tenant all workers run at once |
| `RAG_INDEXING_LEASE` | `5m`; 1 to 30 minutes, renewed every third of its length |
| `RAG_INDEXING_MAX_ATTEMPTS` | `5`; 1 to 20 attempts of a task whose failure can change |
| `RAG_INDEXING_MAX_BACKOFF` | `1h`; 1 minute to 24 hours, the cap of the delay after a failure or an embedding outage |
| `RAG_INDEXING_MAX_PASSAGES` | `10000`; 100 to 100,000 passages of one document |
| `RAG_PROVISIONING_HTTP_ADDRESS` | empty (listener disabled) |
| `RAG_SMTP_ADDRESS` | `localhost:1025` |
| `RAG_WORKER_MAX_ATTEMPTS` | `5` |
| `RAG_ACCESS_EMAIL_RETENTION` | `720h` |
| `RAG_ORPHAN_PRINCIPAL_RETENTION` | `720h` |

Webhook delivery settings are listed in [Managed webhooks](../reference/webhooks.md#retries-and-limits).

## Extraction memory

Extraction holds a document in memory, never in a temporary file. One worker
extracts at most `RAG_EXTRACTION_CONCURRENCY` documents at once, of which at
most `RAG_OCR_CONCURRENCY` through OCR. Its extraction memory is therefore
bounded by `RAG_EXTRACTION_CONCURRENCY` times the bytes and the expansion of
one document, plus, for each OCR document, one decoded page of up to
`RAG_OCR_MAX_PIXELS` pixels at up to 4 bytes a pixel (160 MB at the default)
and the working memory of the OCR. Size the worker from it.
A document larger than `RAG_EXTRACTION_MAX_BYTES`, or that expands beyond
`RAG_EXTRACTION_MAX_EXPANDED`, fails with the `too_large` reason. PDF streams
are decompressed by indecis-ocr without that bound.

## Production rules

Provider variables are listed in `.env.dist`. Empty complete credential sets
disable providers; partial sets fail startup. Production requires HTTPS for
the base URL and OIDC issuer, permits only generic OIDC, requires four distinct
PostgreSQL usernames, requires `sslmode=verify-full` on all database URLs, and
requires `RAG_SMTP_STARTTLS=true` when SMTP credentials are set.
