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
    are change indicators, not a fingerprint. Whether a checksum an object
    carries counts as a reliable fingerprint is settled in #15.
  - SMB: the path is the identifier unless #16 finds a file identifier that
    survives a rename. The modification time and the size are the change
    indicators. SMB offers no fingerprint, no incremental changes, and no
    change events; the adapter does not invent them.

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
  SMB starts at version 2; #16 settles signing and encryption.
- A connection test runs within the request, under a bounded timeout.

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
| The removal of the catalog and index content of a removed source | Epic 3 review (#20) |
| Suspension of a source owner: whether its sources keep synchronizing | Epic 3 review (#20) |
| The database role and the process that run background connector work | Epic 3 review (#20) |
| Inheriting native permissions from sources | A later extension |
| Client libraries and local test servers. MinIO no longer publishes community images; Garage, SeaweedFS, versitygw, and Samba are candidates. | #15 and #16 |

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
