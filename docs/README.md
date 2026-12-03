# Documentation

Read [Product vision](concepts/product-vision.md),
[Security maintenance](operations/security-maintenance.md), the
[security and GDPR checklist](development/security-privacy-checklist.md) and
[Add a vertical slice](development/adding-a-vertical-slice.md) before adding
product behavior.

## Concepts

- [Product vision](concepts/product-vision.md): purpose, place in the BeeWii
  ecosystem, capabilities, document handling constraint and scope.
- [Architecture](concepts/architecture.md): source layout, the document
  pipeline, document data, tenants, organizations, identities, row-level
  security and deployment ownership.
- [Public host routing](concepts/host-routing.md): how a hostname selects the
  shared origin or a tenant, the tenant routes, sources, collections and the
  interface.
- [Localization](concepts/localization.md): language resolution, the account
  locale and adding a language.

## Operations

For people who deploy and run RAG.

- [Deployment](operations/deployment.md): container image, database roles,
  extensions, index storage, embeddings, OCR models, source connectors,
  certificates and personal data.
- [Configuration](operations/configuration.md): the `RAG_*` variables,
  extraction memory and production rules.
- [Upgrading](operations/upgrading.md): upgrade procedure, indexing profile
  changes, rollback and the source URL requirement.
- [Security maintenance](operations/security-maintenance.md): release gates,
  incident response, source credential keys, journal and webhook maintenance.
- [Resource lifecycle](operations/resource-lifecycle.md): scheduled deletion,
  export receipts and purge.
- [Adopting and detaching an instance](operations/provisioning-adoption.md):
  moving between standalone and managed ownership.

## Reference

- [Command line](reference/cli.md)
- [Retrieval API](reference/retrieval-api.md): the `/api/v1` routes Chat
  calls, delegated access tokens, errors and limits.
- [Provisioning API](reference/provisioning-api.md): the mTLS control plane,
  resources, lists, ETags and change feed.
- [Managed webhooks](reference/webhooks.md): subscriptions, signed delivery and
  status.
- [Authentication](reference/authentication.md): providers, sessions,
  provisioned identities, back-channel logout and delegated access tokens.

## Development

- [Getting started](development/getting-started.md): local stack, development
  sources, embeddings and OCR, Make targets, plugin builds and interface
  components.
- [Testing and continuous integration](development/testing.md)
- [Releasing](development/releasing.md)
- [Add a vertical slice](development/adding-a-vertical-slice.md)
- [Provisioning discovery and resource extensions](development/provisioning-resources.md)
- [Compose background jobs](development/background-jobs.md)
- [Plugins](development/plugins.md) and the
  [plugin SDK](../pkg/pluginsdk/README.md)
- [Extension recipes](development/recipes.md)
- [Security and GDPR checklist](development/security-privacy-checklist.md)

See also [CONTRIBUTING.md](../CONTRIBUTING.md) and [SECURITY.md](../SECURITY.md).
