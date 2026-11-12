# Epic 2: sources and connectors

## Scope

Epic 2 lets an organization declare a source, a connection to an external
document system, and defines the contract a provider adapter implements. It
covers the source model, the connector contract, the storage of source
credentials, the first connectors, and the Sources and Add source screens.

It adds no synchronization and no catalog (epic 3), no extraction (epic 4),
no inheritance of native source permissions, and no file upload.

## Choices

### First batch

- The S3-compatible object storage connector comes first. It carries epics 1
  to 5 end to end: a connected bucket whose catalog is indexed.
- The SMB file share connector comes second. It needs the source model (#13)
  and credential storage (#14), and does not block the S3 path through
  epics 3 to 5.
- Google Drive is not in the MVP; the product vision already names only S3
  and SMB as initial connectors.
  Reading a drive needs the `drive.readonly` scope, which Google classifies
  as restricted: a public application needs OAuth app verification, and a
  security assessment when it stores or transmits that data on servers. The
  non-sensitive `drive.file` scope only covers files a person opens or
  creates with the application, so it cannot discover a drive. #17 stays
  open as post-MVP.
- RAG never accepts a file as a source. There is no upload endpoint, no
  multipart source form, and no temporary file kept for a source: a source
  is always a remote reference.

### Sources

- A source belongs to one organization. Its rows carry `tenant_id` and
  `organization_id` with composite foreign keys, run under forced row-level
  security with tenant-leading indexes, and go through the tenant transaction
  helper.
- Sources are local to RAG, in managed mode too: Console never provisions
  them.
- The organization roles owner and admin manage the sources of their
  organization: declare, test the connection, edit, replace the credential,
  disable, and remove. A member sees no source configuration. A tenant owner
  does not open them, as for any organization content.
- That right is a new permission, `manage_sources`, in the closed permission
  catalogue of the tenancy context, granted to the owner and admin roles. The
  HTTP adapter checks it before calling the sources context, which does not
  import tenancy.
- A source is active or disabled. RAG keeps the result of its last connection
  test, with its time, as a classified reason. It never keeps a raw provider
  message, which may echo part of a request.
- Every write takes the lifecycle write barrier and refuses a deleted tenant
  or organization (`LockLifecycleWrites`, `RequireLiveResource`). Changes are
  recorded through `RecordResourceEvent` with identifiers only.
- Removing a source deletes its row and its credential in one transaction.
  What happens to the catalog and the index content of a removed source is
  decided by the epic 3 review.
- A tenant or organization purge deletes its sources and their credentials.
  The migration of #13 extends `purge_product_resources` for sources and
  keeps its call to `purge_index_resources`; the migration of #14 makes the
  credentials go with them. Each restores the previous hook on rollback.

### Connector contract

- The contract lives in the sources core context that #13 creates. Each
  provider gets one driven adapter under `internal/adapter/driven`. Providers
  are not hidden behind a generic file-protocol abstraction.
- Every provider offers three capabilities:
  - a connection test, which reports a classified outcome: the endpoint is
    unreachable, the credential is refused, the permission is missing, or the
    location does not exist;
  - discovery, as a paginated listing with an opaque cursor. Each item carries
    its stable identifier in the source, its name, its path or key, its size,
    its type when known, its modification time, and a version or change
    indicator;
  - a streamed read of one item, which honours the cancellation of its
    context and never writes a local file.
- The optional capabilities are declared per provider: incremental changes,
  change events, native permissions, and a reliable content fingerprint. A
  provider declares a capability it lacks as absent; the adapter never
  emulates it.
- An entity tag is never a content hash. A failed discovery never deletes a
  catalog; epic 3 applies that rule.
- What the first batch offers:
  - S3: the object key is the stable identifier, with the version identifier
    when the bucket keeps versions. The entity tag and the modification time
    are change indicators, not a fingerprint. A checksum an object carries is
    not a reliable fingerprint either (#15): not every service or object has
    one, its algorithm varies per object, and an object uploaded in parts may
    carry a composite of its part checksums rather than a checksum of its
    content. S3 declares no optional capability.
  - SMB: the path is the identifier (#16). SMB exposes no file identifier a
    later call could reopen after a rename, so a rename is a removal and an
    addition. The modification time and the size are the change indicators.
    SMB offers no fingerprint, no incremental changes, and no change events;
    the adapter does not invent them.

### Network access

- Connectors dial from the RAG server, toward an endpoint an organization
  administrator typed. Every connector therefore dials through one guarded
  dialer, which checks the address it actually connects to, after
  resolution, on every connection. A check on the host name alone would let
  a DNS answer change between the check and the connection.
- The dialer checks the address after normalization: an IPv4 address mapped
  into IPv6 is checked as IPv4.
- Link-local addresses (`169.254.0.0/16` and `fe80::/10`, which include cloud
  metadata endpoints such as `169.254.169.254`), unspecified, broadcast, and
  multicast addresses are always refused.
- Private and shared ranges (`10.0.0.0/8`, `172.16.0.0/12`,
  `192.168.0.0/16`, `100.64.0.0/10`, and `fc00::/7`) are refused unless they
  belong to a network the operator lists in a `RAG_*` variable, empty by
  default. #13 creates the variable and the dialer. A file share on the local
  network is reachable once the operator lists that network.
- Loopback is refused in production. Outside production, the operator may
  list a loopback network in the same variable, which is how local
  development and the adapter tests reach a local S3 or SMB server.
- A connector never uses a proxy from the environment: through a proxy, the
  dialer would check the proxy and not the endpoint. A redirect is followed
  only through the same dialer.
- S3 endpoints use HTTPS; plain HTTP is accepted outside production only.
  SMB negotiates version 2.0.2 or later, requires signing, and encrypts when
  the server or the share requires it (#16).
- A connection test runs within the request, under a bounded timeout.

### S3-compatible connector

Settled in #15; the adapter is `internal/adapter/driven/s3`.

- The client library is the AWS SDK for Go v2, its `service/s3` module
  only. It is the reference implementation of the protocol, signs with
  SigV4, and returns typed error codes the connection test classifies. The
  connector builds each client from explicit options: it never imports the
  SDK `config` module, so no AWS environment variable, profile, shared file,
  or instance metadata reaches it. The client sends every request through
  the guarded HTTP client, without retries, logging, or the default
  checksums many S3-compatible services refuse. The SDK stays inside the
  adapter. Writing SigV4, key escaping, and XML parsing in RAG was rejected:
  a defect there would be a security defect.
- The connector follows no redirect, so a signed request never reaches
  another location. It refuses a plain HTTP endpoint in production before
  any request, as a failed test.
- Requests use path-style addressing, which needs no DNS name per bucket,
  and sign for the region of the source, `us-east-1` when it names none.
- The connection test lists one key below the prefix, then reads its
  metadata, a folder marker included, which needs the read permission. An empty bucket or prefix
  proves the listing only. Discovery and reads need `s3:ListBucket` and
  `s3:GetObject`.
- Discovery lists one page of keys below the prefix, taken literally, and
  passes the continuation token through as the cursor. It asks for
  URL-encoded keys, since S3 accepts keys that XML cannot carry, and decodes
  them only when the answer says it encoded them; on a service that ignores
  the request, such a key fails its page. It reads the metadata
  of each key, because only that answer carries the version identifier and
  the content type: one request per object, bounded by the page length.
  Listing versions was rejected: it returns every past version and delete
  marker, needs another permission, and S3-compatible services support it
  unevenly. A key ending in `/` is a folder marker and is skipped.
- An item is the full key as identifier, the key after the last `/` of the
  prefix as path, so that two keys never share a path, and its last segment
  as name. Its version is the version identifier when the bucket keeps
  versions, and the entity tag otherwise.
- A read streams the current object at a key below the prefix: the port
  names an item, not a version.
- The local test server is versitygw, a Go S3 gateway under the Apache 2.0
  license, on its POSIX backend with versioning, in the `test` profile of
  `compose.yaml`. `make test-integration` runs it on loopback and proves
  signatures, pagination, and versions against a real server. Garage does
  not implement bucket versioning, and SeaweedFS runs master, volume, and
  filer servers behind its S3 gateway. The error paths run under
  `make test` against an in-process fake on a loopback network listed for
  the tests.

### SMB connector

Settled in #16; the adapter is `internal/adapter/driven/smb`.

- The client library is `github.com/cloudsoda/go-smb2`, under the BSD
  2-Clause license, pinned at a commit: the fork of
  `github.com/hirochachacha/go-smb2` that rclone uses. Its last release,
  v1.1.0 (2022), trusts the offsets of a directory listing and can panic on
  the answer of a hostile server, which would stop RAG; the fork bounds them,
  accepts the unsigned interim answers a slow server sends under required
  signing, and is maintained. It speaks SMB 2.0.2 to 3.1.1 and never SMB 1. Its Kerberos code is compiled in
  and unused. Writing SMB, NTLM, signing, and encryption in RAG was rejected
  for the same reason as SigV4.
- The connector dials each TCP connection with the guarded dialer and hands
  it to the library, which never dials on its own. One call is one
  connection, one session, and one share; nothing is kept between calls. A
  canceled context closes the connection, which ends a stalled request.
- Authentication is NTLM with the account of the credential. Signing is
  required on every session, so a server that cannot sign is refused, as is a
  guest session. Encryption applies when the server or the share requires
  it; a signed session without encryption protects integrity, not
  confidentiality.
- The connection test lists the source directory and opens the first file a
  discovery would return. A tree without a file proves the listing only.
- Discovery walks the tree below the source directory depth first, each
  directory sorted by name, and returns regular files only: links, junctions,
  other reparse points, and names that could leave a directory are skipped.
  The cursor encodes the path of the last file of a page, bound to the share
  and the source directory, so a page resumes after it, and skips the
  directories the walk has passed, even when files were added before it. The
  walk is live, not a snapshot. A directory that cannot be listed fails its
  page.
- The library follows a link the server reports by opening its target. The
  connector refuses every handle opened under another name than the one it
  asked for, so no walk and no read goes through a link. A link the server
  resolves itself is invisible to a client: the permissions of the account on
  the share remain the boundary.
- An item is its path in the share as identifier, its path below the source
  directory, and its name. Its version is the last write time and the size.
  No content type is reported.
- The local test server is Samba, in the `dockurr/samba` image pinned by
  digest, with the test configuration in `scripts/smb/`: signing mandatory,
  SMB 2.0.2 at least, no link leaving a share, and an encrypted share.
  `make test-integration` runs it on loopback and proves every outcome of the
  connection test, discovery, encryption, and cancellation against it. The
  other paths run under `make test` against an in-memory share.

### Credential storage

- A credential lives in its own table, under the scope rules of sources, with
  one credential per source. The table holds ciphertext only. #14 creates it.
- Each credential is encrypted with AES-256-GCM, from `crypto/aes` and
  `crypto/cipher` of the standard library, under a random nonce. The record
  keeps a format version, the identifier of its key, the nonce, and the
  ciphertext with its tag. The tenant, the organization, the source, and the
  format version are the additional authenticated data: a record moved to
  another source or tenant fails to decrypt.
- The operator supplies the key through `RAG_SOURCE_CREDENTIAL_KEY`, the
  current key with its identifier, and `RAG_SOURCE_CREDENTIAL_RETIRED_KEYS`,
  the retired keys that still decrypt during a rotation. A key is 32 random
  bytes. It never enters the database, Git, an image, or a log.
- Without a configured key, RAG starts and refuses to save or use a
  credential, with a clear error. A key that is set must be well formed, and
  key identifiers must be unique.
- Only the connector path decrypts a credential, for its own source, when it
  dials. The plaintext stays in memory for that call. RAG uses a credential
  only for a live tenant and organization: during the retention of a deleted
  owner, its credentials stay encrypted and unused until the purge.
- A credential is write-only. An administrator enters or replaces it, and it
  never comes back: not in a page, an HTTP response, an export, an audit
  fact, a change publication, ETag material, a log, or an error. Provider
  errors are classified before they reach a log or a response.
- Replacing a credential stores a new one for a source, advances the version
  of the source, and clears its last test result. Rotating the key
  re-encrypts every credential under the current key, through
  `rag source-credentials rotate`; the retired key is removed afterwards. Each record names its
  key, so an interrupted rotation resumes where it stopped.
- A lost key makes every credential unrecoverable: the administrators enter
  them again. A database backup is useless for credentials without the key,
  which the operator backs up separately.
- Webhook signing secrets keep their current storage: in clear, behind
  column grants (migration `000011`). This epic does not change them.

### Sources screens

Settled in #18.

- The Sources screens sit in a Knowledge group of the organization
  navigation, shown to holders of `manage_sources` only. Every route checks
  that permission, reads and confirmations included, and none takes the
  console write gate.
- Adding a source validates the location and the credential before any
  write, then declares the source and attaches the credential in two
  transactions, and tests the connection when the person asks for it.
  Testing saves the source first, since a test reads the stored source and
  its sealed credential. A credential that fails to attach leaves a saved
  source without one: its page says so and its credential form completes it,
  so a retry never declares the source twice.
- The source page edits the name and the location, replaces the credential,
  tests the connection, and disables or enables the source, each in its own
  form. The edit and credential forms carry the version they were rendered
  from; a stale one is a conflict, and a refused edit keeps that version
  with the values typed. Disabling, enabling, and removing carry none, as
  their use cases take none: they act on the source as stored, whatever its
  configuration. The provider of a source never changes. Removal goes
  through a confirmation page.
- Credential fields are always rendered empty, the routes accept
  URL-encoded forms only, and the screens show the classified outcome of the
  last test, never a provider message.
- A rule of the domain that refuses a value is shown as one translated error
  for its form; the fields the HTTP adapter parses itself, such as the SMB
  port, get their own error.
- A connection test runs within the request. `RAG_SOURCE_TEST_TIMEOUT`, 10
  seconds by default and at most 20, keeps it inside the 30-second write
  timeout of the server; `RAG_SOURCE_DIAL_TIMEOUT`, 5 seconds by default,
  bounds one dial and never exceeds the test timeout.

### Personal data

- The name of a source, its endpoint, bucket or share, its path prefix, and
  the account name of its credential can identify a person. They appear in
  the data inventory as source metadata.
- Logs and errors carry source identifiers and classified reasons only:
  never source metadata, a credential, or a provider message.
- Source metadata lives as long as its source, and leaves with it and with
  the purge of its organization or tenant.
- The storage service a source points at belongs to the customer or its
  processor. RAG authenticates to it with the credential the administrator
  provided.

## Deferred

| Topic | Decided in |
| --- | --- |
| Google Drive and other hosted drives | Post-MVP, #17 |
| An external key manager or KMS as the key provider. The key identifiers leave room for it. | A later review, when a deployment requires it |
| Export of sources, without their credentials | #59, with the epic 9 review |
| The removal of the catalog and index content of a removed source | Settled by the [epic 3 review](03-synchronization-and-catalog.md#source-removal): a durable cleanup |
| Suspension of a source owner: whether its sources keep synchronizing | Settled by the [epic 3 review](03-synchronization-and-catalog.md#scheduling): synchronization pauses |
| The database role and the process that run background connector work | Settled by the [epic 3 review](03-synchronization-and-catalog.md#run-identity): the worker, as `rag_app` |
| Inheriting native permissions from sources | A later extension |
| Kerberos authentication to SMB shares, and an operator setting that refuses an SMB share without encryption | A later review, when a deployment requires it |
| Reading the exact version an earlier discovery reported, which needs the port to name a version | Deferred by the [epic 3 review](03-synchronization-and-catalog.md#change-detection) to a later review |
| Endpoints behind a private certificate authority | A later review, when a deployment requires it |

## Exit criteria

- An organization administrator declares a source, tests its connection, and
  sees it listed; a member cannot (#13, #18).
- The raw credential column holds ciphertext only. Tests prove that a saved
  credential appears in no log line, response body, audit fact, change
  publication, or export (#14).
- Decryption fails with a wrong key, a tampered record, or a record moved to
  another source (#14).
- A fake connector satisfies the port, and a new provider is added as an
  adapter without changing the contract (#13).
- The S3-compatible and SMB adapters satisfy the port: connection test,
  paginated discovery, and streamed read, against a local server or a
  recorded fake (#15, #16).
- Sources of one tenant or organization are invisible to another, and a write
  for a deleted owner is refused (#13).
- The guarded dialer refuses link-local, unlisted private, and, in
  production, loopback addresses, after resolution and normalization, and
  connectors ignore environment proxies (#13).
- A tenant or organization purge removes its sources and credentials, the
  index cleanup still runs, and a rollback restores the previous hook (#13,
  #14).
- No route accepts a file as a source.
- `make verify` and `make docker-build` pass.
