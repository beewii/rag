# Security and GDPR checklist

This checklist helps design a feature. It does not make RAG automatically
compliant, and it replaces neither legal analysis nor security
and accessibility testing appropriate to the context.

Official sources checked on September 10, 2026:

- [EDPB - Guidelines 4/2019 on Article 25, data protection by design and by default](https://www.edpb.europa.eu/documents/guideline/guidelines-42019-on-article-25-data-protection-by-design-and-by-default_en);
- [CNIL - Guidance on respecting individual rights](https://www.cnil.fr/fr/respecter-les-droits-des-personnes);
- [CNIL - Guidance on data retention periods](https://www.cnil.fr/fr/passer-laction/les-durees-de-conservation-des-donnees).

The global-principal and access-email design was rechecked against those
official sources on September 10, 2026.

## Global identity and access-email decision

The global principal intentionally creates an inter-tenant correlation: the
same `(issuer, subject)` and normalized verified email connect a person to all
matching tenant accounts. This is necessary for one authentication and tenant
selection, but it is broader than isolated per-tenant identities. Before
production, the controller must record this purpose and legal basis, describe
the correlation in the privacy notice, include it in rights-request searches,
and confirm that tenant administrators never receive the cross-tenant view.

Explicit identity provisioning adds a second correlation authority: the mTLS
control plane may assert the exact `(issuer, subject)` for a tenant account.
It is trusted to associate the intended person with that account. Contact email
does not prove identity or merge global principals; a newly provisioned principal
has no verified email until its provider supplies one. One principal may have
only one account per tenant. Include this control-plane purpose, authorization
and correction procedure in the deployment's existing correlation decision.
Declared identities are visible through authorized provisioning reads, not in
public responses, audit publication, webhooks or logs. Ordinary audit keeps
the actor and account identifiers, without copying issuer/subject values.

Back-channel logout retains issuer/jti SHA-256 digests and token expiry only
in its replay table, without a subject, principal reference or raw token. Both
workers delete expired entries at startup and hourly. The principal retains
its latest logout timestamp to reject authentication already in flight; that
single value is overwritten by subsequent logout and deleted with the principal.
Include this security purpose and worker availability in the data inventory.
Logout tokens, provider subjects and raw jti values must not enter logs.

The `access_email_outbox` is transient personal data even though it contains
only `tenant_id` and `user_id`: those identifiers resolve to a recipient. The
email address and body are loaded only during delivery, never copied into the
outbox or logs, and the email carries no token. Delivery is retried at most
`RAG_WORKER_MAX_ATTEMPTS` times. Sent and permanently failed rows are
deleted after `RAG_ACCESS_EMAIL_RETENTION` (30 days by default).

Principals are retained while they are linked to a tenant account or hold the
platform role. Once neither condition remains, the worker deletes them after
`RAG_ORPHAN_PRINCIPAL_RETENTION` (30 days by default), cascading identity,
session, and handoff data. Platform audit rows keep no email and make their
actor nullable when that deletion occurs. The managed webhook worker runs the
same `delete_orphan_principals` maintenance function at startup and hourly. The product owner must validate or
override both defaults against the actual purposes, disputes, statutory duties,
backup schedule, and privacy notice; the defaults are engineering choices, not
legal safe harbors.

This implements the minimization and lifecycle controls recommended by the
[EDPB Guidelines 4/2019 on Article 25](https://www.edpb.europa.eu/documents/guideline/guidelines-42019-on-article-25-data-protection-by-design-and-by-default_en).
The [CNIL retention guidance](https://www.cnil.fr/fr/passer-laction/les-durees-de-conservation-des-donnees)
requires the controller to select and document periods according to each
purpose rather than retaining personal data indefinitely.

The points below are engineering recommendations to evaluate against the actual
purposes, data, people, and jurisdictions.

## Plugin settings

Plugin configuration and secrets (`plugin_configs`, `plugin_secrets`) are not
part of the provisioning export or of any data subject request tooling. They
must never hold personal data: a plugin stores only its own technical
settings, such as a greeting text or an API token. A secret is write-only in
the plugin pages: they show whether one is stored, never its value, and leave
the input blank. Secrets are sealed with
`RAG_PLUGINS_SECRET_KEY`; keep that key out of Git and images, and plan
for its loss, since rotation is not supported and a new key makes every
stored secret unreadable.

## Plugin data

A plugin reads the core only through the views of `plugin_api_v1`, which
carry identifiers, names, slugs, roles and statuses. Never add an email,
display name, locale or contact to a view, nor a view of a source, document,
collection, grant or index table; a column change is a new `plugin_api_v2`.
A plugin's own schema sits outside the core RLS, the provisioning export and
the data subject request tooling: the plugin scopes its rows by tenant, keeps
source credentials and tokens in its Host secrets, never in its schema, and
deletes a tenant's rows in `OnTenantPurge` and its schema in `OnUninstall`.
Review a plugin that stores personal data in its schema as its own processing.

## Provisioning export data

`provision export --output <new-file>` is an explicit operator export of account
email, optional display name, optional interface locale and declared issuer/subject, plus resource keys
and roles. It writes only to a new private file (0600), never personal data on
stdout. It excludes principal IDs, browser sessions, tokens and webhook secrets.
Include these files and any control-plane copies in the deployment's existing
data inventory and deletion procedure. Store them in an access-controlled
directory, transfer through an authenticated encrypted channel, and remove them
when reconciliation is complete. The checksum detects incomplete/corrupt output;
it is not an authenticity signature. See [adoption](../operations/provisioning-adoption.md).

## Before building

- [ ] The user purpose and every secondary purpose are written down.
- [ ] Every collected data item is necessary for an identified purpose.
- [ ] Derived data, exports, attachments, and logs are included in the inventory.
- [ ] The controller, processors, and their roles are identified.
- [ ] The legal basis, information provided to individuals, and required evidence
      are validated with appropriate legal expertise.
- [ ] Default settings are the least intrusive ones compatible with the service.

## Access and security

- [ ] Every access is limited by need, role, and scope; denial is the default.
- [ ] Tenant context comes from a normalized provisioned hostname, organization
      access is checked separately, and every tenant-scoped database operation
      runs with transaction-local RLS context.
- [ ] Operator, support, and administrative access is logged and reviewed. The
      tenant console writes every change to the append-only `tenancy_events`
      table, readable at `/admin/audit`; decide who reviews it and how often.
- [ ] A `tenant:owner` supervises its tenant without reading any organization's
      contents. Reaching contents requires granting itself a membership, which
      is recorded. Treat that record as the control, and give the table a
      retention period below.
- [ ] Secrets never enter Git, images, or logs.
- [ ] Inputs, sizes, formats, and uploads are bounded on the server.
- [ ] State-changing requests have cross-origin protection and explicit
      authorization.
- [ ] Encryption in transit, backups, restoration, rotation, and incident
      response are defined according to the actual risk.
- [ ] Dependencies and images are locked, scanned, and updated through a known
      process.
- [ ] Production uses an HTTPS public URL, an HTTPS OIDC issuer, PostgreSQL
      `sslmode=verify-full`, and HSTS at the reverse proxy.
- [ ] Authentication rate limits identify real clients at the trusted edge;
      forwarding headers are accepted only from explicitly trusted proxies.
- [ ] Identity provider tokens stay out of the database. RAG stores
      only the derived `external_identities` row; anything that persists an access
      or ID token adds a new category of secret to protect and to delete.
- [ ] The identity provider appears in the processor inventory: it holds the
      credentials and usually more profile data than the application does.
- [ ] Provisioning mTLS identities, certificate authorities, control-plane
      operators, and privileged database roles have documented owners and
      auditable access paths.

## Document-derived data

RAG processes documents it does not own. See
[Product vision](../concepts/product-vision.md) for the document handling constraint.

- [ ] Source documents are assumed to contain personal data of any category,
      including special categories.
- [ ] File names, paths, extracted text, chunks, embeddings, and search index
      entries appear in the inventory as derived personal data.
- [ ] Original files are never stored durably; any temporary file has a
      bounded lifetime and a cleanup path that also runs after a failure.
- [ ] Retention of extracted text and chunks is decided per purpose rather
      than inherited from a library default. Extracted text is never
      persisted: it lives in the memory of one processing, from extraction to
      indexing, and never reaches a log, a response, a run or a file; the
      index keeps the text of indexed passages only. OCR runs inside RAG, so
      it is no processor.
- [ ] A deletion in the source propagates to the catalog, chunks, embeddings,
      and search indexes.
- [ ] Embedding calls send passage text to indecis-serve, which the
      operator runs; a third party running it is a processor. Vectors are
      derived personal data, protected like passage text. Passages returned
      to Chat reach Xolo and its model providers. Those providers, and any
      external embedding, extraction or OCR provider, appear in the processor
      inventory, including any transfer outside the EEA.
- [ ] Access tokens received from Chat are verified, never stored, and never
      logged.
- [ ] Search queries and retrieved passages stay out of logs.
- [ ] Source credentials are secrets with a documented owner and rotation, and
      never appear in logs or responses. They are stored encrypted with
      AES-256-GCM under an operator key held outside the database, bound to
      their tenant, organization, and source, write-only, and removed with
      their source and its owner. Losing the key loses every credential; its
      custody, backup, and rotation have a named owner.
- [ ] Source metadata (name, endpoint, bucket or share, path prefix, account
      name of the credential) appears in the inventory, lives as long as its
      source, and stays out of logs, which carry source identifiers only.
- [ ] The document catalog (names, paths or keys, size, type, modification
      time, version) appears in the inventory as document-derived data. An
      entry lives while its document is in the source, until two complete
      discoveries omit it, the change listing of its connector reports its
      removal, its source is removed, or its owner is purged. Run
      records hold identifiers, counters and classified reasons, and leave
      under `RAG_SYNC_RUN_RETENTION`; the schedule of a source holds
      identifiers and times only; the cursor of a run, which can hold a
      path, is cleared when the run ends. The change token of a connector
      that lists changes stays on the run for the next one to start from,
      and leaves with it: a connector issues an opaque position, never a
      name, a path or a secret. Logs never carry a name, a path, a cursor or
      a change token.
- [ ] Connectors dial only addresses the operator allows: link-local and
      metadata endpoints are always refused, loopback in production, and
      private networks unless listed.
- [ ] Cross-tenant and cross-collection leakage through search results and
      the API has explicit tests. Collection grants are organization
      personal data, removed with their subject; the index filters by the
      readable entries before ranking.
- [ ] Search leaks nothing outside the readable set: no result, count,
      filter choice or snippet, and no log line carries a query or a
      snippet.
- [ ] Retrieval returns passages of one readable collection only, never
      caches them, and no log line or error carries a query, a passage or a
      token. Query text reaches indecis-serve for its embedding. Chat keeps
      the references of cited passages, never their text, under its own
      retention.

## Retention and deletion

- [ ] A retention period or criterion is defined for each category and purpose;
      no arbitrary period is copied from another product.
- [ ] Expiration, deletion, or anonymization can be automated and tested.
- [ ] Backups, caches, indexes, exports, and logs follow a consistent rule.
- [ ] Separate retention obligations are documented with restricted access.

The change journal records URI actors and validated request IDs in tenant audit.
`change_publication` contains resource identifiers (including hostnames), ETags,
event IDs/types, timestamps and request IDs, without actor identity, email or
names. Record separate audit and publication retention periods and schedule
owner-only `prune_change_history` in standalone mode. Managed webhook maintenance
defaults to 90 days of audit and 7 days of publication; validate these engineering
defaults against the deployment before first startup.
Historical audit has no replayable publication record. Retention deletes audit
under tenant RLS and publication only through a settled prefix. Webhook delivery
rows copy identifier-only CloudEvents and retain terminal attempts for 7 days
by default. Signing secrets are recoverable HMAC keys, distinct from identity
provider tokens: only the control plane, dedicated worker and owner can read
them in PostgreSQL, and HTTP responses never expose them. Protect backups and
document rotation, destination ownership and operational access.

## Individual rights

- [ ] Teams know how to locate an individual's data.
- [ ] Discovery covers separate accounts for the same person in multiple
      tenants without granting the data plane a global person search.
- [ ] Access, rectification, erasure, objection, restriction, and portability are
      evaluated for the relevant processing activities.
- [ ] Requester identity, deadlines, exceptions, and responses are handled
      without collecting more data than necessary.
- [ ] Deletions and corrections propagate to the relevant systems and processors.

## Logs, metrics, and support

- [ ] Logs exclude passwords, tokens, sensitive bodies, and unnecessary personal
      data.
- [ ] Technical identifiers do not enable unintended secondary tracking.
- [ ] Cardinality, access, and retention for logs and traces are bounded.
- [ ] Analytics, error reporting, support, and observability tools appear in the
      processor inventory.
- [ ] Hosting and transfers outside the EEA are identified before activation.

## Pre-release review

- [ ] Notices, the record of processing activities, processor contracts, and the
      retention schedule are updated when necessary.
- [ ] A DPIA is assessed when processing may present a high risk.
- [ ] Abuse, cross-tenant access, log leakage, and incomplete deletion scenarios
      have explicit tests or controls.
- [ ] Compatibility-tenant upgrades, tenant suspension, organization suspension,
      account suspension, and the non-reversible provisioning boundary have
      release and incident procedures.
- [ ] Open legal questions have an owner and block release when they materially
      change the risk.

## Scheduled resource lifecycle inventory

The lifecycle queue stores resource keys, deletion/deadline timestamps and an
authenticated export receipt digest. Pending records remain until acknowledged
and purged. Global terminal audit stores resource keys and that digest under the
existing audit retention policy; publication contains identifier-only facts.
Deleted accounts retain contact and declared identity data during the configured
retention interval. Purged audit actors become `urn:rag:actor:erased`; shared
principals follow existing orphan retention. Exports, logs and backups remain
separate copies with separately configured expiry. These are implementation
behaviors, not a claim of compliance. See [Resource lifecycle](../operations/resource-lifecycle.md).
