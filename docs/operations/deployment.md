# Deployment

Check every item of the [release gates](security-maintenance.md#release-gates) against the real environment before a production deployment.

## Container image

Each release publishes the image `ghcr.io/beewii/rag`; see
[Releasing](../development/releasing.md) for its tags and attestations, and
`make docker-build` builds the same image locally. It runs as `nonroot`,
exposes `8080` (public HTTP) and `8443` (provisioning listener), and starts
`serve` by default. Run `worker` as a second process from the same image, and
`migrate up` with the owner URL before starting a new version. The image
carries poppler for OCR, the bundled plugins in `/plugins`, and the license
texts in `/usr/share/doc/rag/`. Set `RAG_SOURCE_URL` to the source of the
deployed build; see [Upgrading](upgrading.md#source-url-requirement).

## Database roles

The PostgreSQL role names are fixed:

- `rag` owns the database and runs every migration. It may be
  `NOSUPERUSER NOBYPASSRLS`; no runtime role may be a member of it, because
  its owner-only account policies would then apply to that role. It is a
  member of `rag_app`, the other way around, to purge the index tables that
  role owns;
- `rag_app` runs the public data plane and is `NOBYPASSRLS`;
- `rag_provisioner` runs the control plane and CLI and is `NOBYPASSRLS`;
- `rag_webhook` runs managed delivery and is `NOBYPASSRLS`, without access
  to accounts, sessions or public application data.

Roles are a deployment prerequisite, not a migration step: the migrations
abort when one of the four roles, or one of the plugin groups below, is
missing, so create them and their
credentials before running migrations, in every environment including a fresh
install, `rag_webhook` with CONNECT on the database and USAGE on public. The
migrations grant minimum table and function privileges; they do not create
credentials. Production configuration requires four distinct PostgreSQL
usernames and `sslmode=verify-full` on all four URLs. Principal account
resolution uses hardened, fixed-search-path functions that are not executable
by `PUBLIC`.

The owner also needs one administrator statement, run with the role creation,
so that it can purge the index tables `rag_app` creates; the migrations abort
without it:

```sql
GRANT rag_app TO rag WITH INHERIT TRUE, SET FALSE;
```

The migrations revoke `CREATE` on schema `public` and on the database from
`PUBLIC` and `rag_app`, and abort if `rag_app` still holds it through another
role.

### Plugin roles

Migration `000041` aborts unless the two plugin groups exist as `NOLOGIN
NOSUPERUSER NOBYPASSRLS`, even without any plugin: `rag_plugin` for tenant
plugins and `rag_plugin_platform` for platform plugins. A plugin that keeps
data logs in as its own role `rag_plugin_<name>`, a member of the group of its
scope only, and owns the schema `plugin_<name>` it migrates; no plugin gets a
role of the host. The name keeps its hyphens, so quote it, and the role name
must fit 63 bytes: a plugin with a database has a name of at most 52
characters, and none is named `platform`.

```sql
CREATE ROLE rag_plugin NOLOGIN NOSUPERUSER NOBYPASSRLS;
CREATE ROLE rag_plugin_platform NOLOGIN NOSUPERUSER NOBYPASSRLS;
GRANT CONNECT ON DATABASE rag TO rag_plugin, rag_plugin_platform;

-- For each plugin that keeps data, here the tenant plugin my-plugin:
CREATE ROLE "rag_plugin_my-plugin" LOGIN PASSWORD '...' NOSUPERUSER NOBYPASSRLS IN ROLE rag_plugin;
CREATE SCHEMA "plugin_my-plugin" AUTHORIZATION "rag_plugin_my-plugin";
```

Give the plugin its URL as `RAG_PLUGIN_MY_PLUGIN__DATABASE_URL`, which it
receives as `DATABASE_URL`; every command refuses to start when that URL does
not log in as `rag_plugin_<name>`. Grant a plugin role nothing else: the
migration grants the groups the `plugin_api_v1` views, and nothing in the core
tables or the tenant index schemas. A rollback of the host migrations leaves
the plugin roles and schemas in place; `rag plugins uninstall <name>` lets the
plugin drop its schema, and the role is then dropped by hand.

`scripts/postgres/ensure-roles.dev.sql` and
`scripts/postgres/ensure-plugin-role.dev.sql` cover local development only:
they set well-known passwords published in this repository and reset them on
every run. `make dev` applies them through Compose (`make roles`, for the
plugins of `PLUGINS` and `PLATFORM_PLUGINS`). Production creates the roles
with real credentials by another means.

## Extensions

RAG needs PostgreSQL 17 or later with the `vector` (pgvector) and `unaccent`
extensions installed in schema `public`. The migrations abort without them and
do not create them: pgvector is not a trusted extension, and the migration
owner is not a superuser. Install pgvector on the server, then run as a
superuser in the application database:

```sql
CREATE EXTENSION IF NOT EXISTS vector WITH SCHEMA public;
CREATE EXTENSION IF NOT EXISTS unaccent WITH SCHEMA public;
```

CI runs the integration tests on PostgreSQL 17 with pgvector 0.8.2, the oldest
supported server, and on PostgreSQL 18.

The local stack runs the `pgvector/pgvector` image, and
`scripts/postgres/extensions.sql` creates both extensions when a cluster is
initialized.

## Index storage and connections

Each tenant has one index schema per indexing profile, `idx_<tenant>_p<n>`,
where `rag_app` creates and owns the index tables. Each tenant and profile in
use opens its own pool of two connections at most, on top of
`RAG_DATABASE_MAX_CONNS`. The pool keeps no minimum and closes a connection
idle for one minute, so a tenant without index activity holds none. Each index
write also holds one connection of the application pool, and a tenant runs two
writes at a time, so leave room in `RAG_DATABASE_MAX_CONNS` for the index
writes in flight.

A worker refuses to start while the database registers an indexing profile
its binary does not define, so a release that defines a profile ships with,
or before, the migration that registers it.

## Embeddings

Indexing and retrieval embed text through indecis-serve, which the operator
runs beside RAG and names with `RAG_EMBEDDING_URL` and
`RAG_EMBEDDING_API_KEY`. Without them indexing is off, tasks wait in the
queue, and the retrieval API answers `unavailable`. The model of the served
profile must match the one indecis-serve exposes.

Serve the compact model each release attaches to its GitHub release, not the
raw Hugging Face one: indecis decodes a raw model to float32 at load time,
about 510 MB of memory, and maps a compact one, about 30 MB, for the same
retrieval quality. The archive holds the files of the model at its root:

```bash
mkdir -p /srv/indecis/bekko-embedding-v1-a25m && cd /srv/indecis
for file in bekko-embedding-v1-a25m-compact.tar.gz bekko-embedding-v1-a25m-compact.tar.gz.sha256; do
  curl -fsSLO "https://github.com/beewii/rag/releases/download/<version>/$file"
done
sha256sum -c bekko-embedding-v1-a25m-compact.tar.gz.sha256
tar xzf bekko-embedding-v1-a25m-compact.tar.gz -C bekko-embedding-v1-a25m
indecis-serve -model bekko-embedding-v1-a25m=/srv/indecis/bekko-embedding-v1-a25m -max-len 512
```

`scripts/indecis/compact-model.sh` builds it from a pinned Hugging Face
revision and a pinned indecis release; the archive only changes with those
pins. The table of the compact model is in int8: its vectors differ slightly
from those of the raw model, so index and query with the same one, and
reindex when moving from one to the other.

### French model

The profile `bekko-a25m-fr-384-v1` embeds with `bekko-a25m-fr-v1`, the first
model trained further for French retrieval, at the same cost, and weighs the
vector ranking of a hybrid search at 0.8 against 0.2 for the full-text one.
[Its card](../../scripts/indecis/bekko-a25m-fr-v1/README.md) gives its
training data, its measures and its license, CC BY-SA 4.0, which the archive
carries: keep `README.md` and `LICENSE.txt` with any copy you pass on. It
does not depend on the RAG version, so it has a release of its own:

```bash
mkdir -p /srv/indecis/bekko-a25m-fr-v1 && cd /srv/indecis
curl -fsSLO https://github.com/beewii/rag/releases/download/model-bekko-a25m-fr-v1/bekko-a25m-fr-v1.tar.gz
echo "88872b48cf8e828b36f0885f774125ecc10d22a0c145b3d7b899491db954f6f0  bekko-a25m-fr-v1.tar.gz" | sha256sum -c -
tar xzf bekko-a25m-fr-v1.tar.gz -C bekko-a25m-fr-v1
```

While organizations move from one profile to the other, both models are in
use, so indecis-serve must expose both:

```bash
indecis-serve -model bekko-embedding-v1-a25m=/srv/indecis/bekko-embedding-v1-a25m \
  -model bekko-a25m-fr-v1=/srv/indecis/bekko-a25m-fr-v1 -max-len 512
```

## OCR models

OCR reads the models of an indecis-ocr release, which RAG does not ship.
Download them from the public release, check them, and set `RAG_OCR_MODELS`:

```sh
mkdir -p /srv/indecis-ocr && cd /srv/indecis-ocr
for file in indecis-ocr-models-v0.1.0.tar.gz lm.bin SHA256SUMS; do
  curl -fsSLO "https://github.com/beewii/indecis-ocr/releases/download/v0.1.0/$file"
done
sha256sum -c SHA256SUMS && tar xzf indecis-ocr-models-v0.1.0.tar.gz
```

Use the version of `github.com/beewii/indecis-ocr` that `go.mod` pins.
Without the models, a scanned page or an image fails with `ocr_unavailable`.

The image and every Go build of the `Makefile` run with `GOEXPERIMENT=simd`,
the experimental SIMD of Go that indecis vectorizes OCR with. A build without
it reads the same text, slower, so the image build and `make build-server`
fail when the binary lacks the setting, which `go version -m` shows.

## Source connectors

Source connectors dial only the private networks `RAG_SOURCE_ALLOWED_NETWORKS`
lists, and never a link-local or cloud metadata address. Source credentials
are sealed with AES-256-GCM under `RAG_SOURCE_CREDENTIAL_KEY`, which never
enters the database; `rag source-credentials rotate` moves them under a new
key, following [the key runbook](security-maintenance.md#source-credential-keys).
`serve` and `worker` need the same keys, allowed networks and dial timeout.

## Certificates

Certificates load at startup. Rotate a server certificate with a rolling
restart. Rotate a client CA by deploying an old+new bundle, rotating clients,
then deploying the new-only bundle. One replica may briefly lose provisioning
availability; retrying idempotent PUTs is safe.

## Personal data

A global principal intentionally correlates one identity across tenants. The
outbox identifiers are transient personal data. The required purpose,
transparency, rights-search, purge, and retention decisions are documented in
[the security and GDPR checklist](../development/security-privacy-checklist.md), with
current EDPB and CNIL sources. Validate the 30-day operational defaults against
the deployed product's actual legal and backup requirements before production.
