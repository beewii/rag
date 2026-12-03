# Add a vertical slice

A vertical slice delivers a small user outcome through a driving adapter, the
product core, and any required driven adapter. It does not begin by creating
an empty abstraction layer.

## 1. Name the behavior

Describe these points first:

- the user involved;
- the action they perform;
- the visible outcome;
- the expected errors;
- the strictly necessary data.

Check the behavior against the product invariants in
[Product vision](../concepts/product-vision.md).

If the behavior introduces personal data, complete the
[security and GDPR checklist](security-privacy-checklist.md) before fixing the
schema.

## 2. Model the minimum core

Create a bounded context below `internal/core` only when the feature introduces
actual product behavior. For a `collections` context, add only the packages the
slice needs:

```text
internal/core/collections/
  domain/          invariants, entities, and value objects, when they exist
  service/         use-case orchestration
  port/driven/     dependencies required by the service
  port/driving/    shared entry contracts, only when a consumer needs one
```

A simple use case may need only one or two of these packages. Do not create an
empty `domain`, forwarding service, or generic repository to complete the
diagram. Keep transport DTOs and PostgreSQL records outside the core.

Extract a port or interface only when a real consumer needs to substitute the
implementation. Define it in the consuming core context, keep it narrow, and
pass `context.Context` through blocking operations. Core packages may import
only the standard library and other packages in the same bounded context.

## 3. Evolve the database

Add a versioned pair under
`internal/adapter/driven/persistence/migrations`:

```text
000020_create_collections.up.sql
000020_create_collections.down.sql
```

Review the down migration deliberately for data-loss risk. Test both migration
directions against a local database before shipping. Put concrete PostgreSQL
queries and port implementations under `internal/adapter/driven/persistence`;
do not expose pgx or database records to the core.

Business tables carry `tenant_id`; organization-owned tables also carry
`organization_id` and composite foreign keys that prove both resources belong
to the same tenant. Enable and force RLS, add tenant-leading indexes, and use the
shared transaction-local tenant helper for every query. A direct pool read is
not an acceptable shortcut.

## 4. Connect HTTP, HTML, and persistence

Add a method-aware route to the tenant `ServeMux` in
`internal/adapter/driving/http`. Global or base-origin routes are exceptional
and should remain narrowly scoped. Then:

1. parse and bound the input;
2. validate presentation rules and translate the input to the use case;
3. call the core with the request context;
4. render a templ component.

On a tenant domain, resolve the tenant from the provisioned host before
authentication. On the shared base origin, resolve the hostname-bound session
first and use its validated active tenant. Resolve the organization from the
route and verify membership after session resolution.
Never store one global active organization in the session, and never construct
a redirect from raw `Host`.

Keep product invariants in the core rather than repeating them in the handler.
Keep presentation-only rules, such as form shape and field messages, in the
HTTP adapter. Application-owned templ components belong in
`internal/adapter/driving/http/components`; compose shadcn-templ primitives
imported from `github.com/axadrn/shadcn-templ/v2/components/...` rather than
copying their `.templ` sources.

Prefer native HTML controls, explicit labels, errors associated with their
fields, and announced status messages.

Wire the use case and concrete adapters in `internal/cli` through `cli.Options`.
Do not construct persistence or HTTP dependencies from a core package.

## Provision a product resource

For a resource controlled by the managed console, follow
[Provisioning discovery and resource extensions](provisioning-resources.md).
Register its typed transport operations and descriptor from `internal/cli`.
Use the shared PUT/GET/list transport and publish effective changes through
`persistence.RecordResourceEvent` in the same transaction as the product write.
The core owns its own use case, port and fact vocabulary; it never imports the
provisioning adapter or another core context. Keep examples in tests, not in
production code. Participate in the shared lifecycle write barrier and
reject writes to deleted owners through `persistence.RequireLiveResource`.
Provide product export coverage and the migration-owned transactional purge hook
as described in [Resource lifecycle](../operations/resource-lifecycle.md).

## 5. Verify the slice

Add at least:

- a test for the main rule and its boundaries;
- a test for the relevant PostgreSQL failure;
- a test that the driven adapter satisfies the consumer-owned port;
- a handler test for the full document;
- a test for the HTMX fragment;
- targeted keyboard, mobile reflow, and screen-reader checks.

Run `make architecture` while shaping package boundaries. Finish with
`make verify` and `make docker-build`.
