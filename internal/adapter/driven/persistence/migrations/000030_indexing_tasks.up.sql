-- The indexing queue: one task per catalog entry and indexing profile. It
-- holds identifiers, revisions, states, classified reasons, attempts, times
-- and the lease, never text, a vector or a provider message. Like the
-- schedule of sources it has no row-level security, so that rag_app finds the
-- due tasks of every tenant; the worker then reads and writes the catalog
-- under the tenant context. See docs/implementation/05-indexing.md#work-queue.
CREATE TABLE indexing_tasks (
    id               uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id        uuid NOT NULL,
    organization_id  uuid NOT NULL,
    source_id        uuid NOT NULL,
    entry_id         uuid NOT NULL,
    storage_number   integer NOT NULL REFERENCES index_profiles (storage_number),
    -- The content revision of the entry the task indexes.
    revision         bigint NOT NULL CHECK (revision >= 1),
    -- A pending task is being indexed while it holds an unexpired lease.
    state            text NOT NULL DEFAULT 'pending' CHECK (state IN ('pending', 'indexed', 'failed')),
    reason           text CHECK (reason IN ('unsupported_format', 'too_large', 'too_many_pages', 'timeout', 'corrupted', 'ocr_unavailable',
        'unreachable', 'address_refused', 'credential_refused', 'permission_missing', 'location_missing',
        'credential_missing', 'failed', 'too_many_passages', 'embedding_refused')),
    -- 0 for a content change, 1 for a reindex: changes come first.
    priority         smallint NOT NULL DEFAULT 0 CHECK (priority IN (0, 1)),
    attempts         integer NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    due_at           timestamptz NOT NULL DEFAULT now(),
    lease_token      uuid,
    lease_expires_at timestamptz,
    passages         integer CHECK (passages >= 0),
    updated_at       timestamptz NOT NULL DEFAULT now(),
    UNIQUE (entry_id, storage_number),
    CHECK ((lease_token IS NULL) = (lease_expires_at IS NULL)),
    CHECK (lease_token IS NULL OR state = 'pending'),
    -- A failed task, and only one, has a reason; the last failure of a
    -- pending task waiting for its retry is kept too.
    CHECK (state <> 'failed' OR reason IS NOT NULL),
    CHECK (state <> 'indexed' OR (reason IS NULL AND passages IS NOT NULL)),
    -- No cascade: every deletion of an entry, and the purge hook, removes
    -- its tasks first, and a path that forgot them fails closed.
    CONSTRAINT indexing_tasks_entry_fkey FOREIGN KEY (tenant_id, organization_id, entry_id) REFERENCES catalog_entries (tenant_id, organization_id, id)
);
CREATE INDEX indexing_tasks_due_idx ON indexing_tasks (priority, due_at) WHERE state = 'pending';
CREATE INDEX indexing_tasks_lease_idx ON indexing_tasks (tenant_id, lease_expires_at);
CREATE INDEX indexing_tasks_scope_idx ON indexing_tasks (tenant_id, organization_id, source_id);

REVOKE ALL ON indexing_tasks FROM PUBLIC;
GRANT SELECT, INSERT, UPDATE, DELETE ON indexing_tasks TO rag_app;

CREATE OR REPLACE FUNCTION purge_product_resources(kind text, scope uuid, target uuid) RETURNS void
LANGUAGE plpgsql SET search_path = pg_catalog AS $$
BEGIN
    IF kind = 'tenant' THEN
        DELETE FROM public.indexing_tasks WHERE tenant_id = scope;
        DELETE FROM public.source_runs WHERE tenant_id = scope;
        DELETE FROM public.source_schedules WHERE tenant_id = scope;
        DELETE FROM public.catalog_entries WHERE tenant_id = scope;
        DELETE FROM public.sources WHERE tenant_id = scope;
    ELSIF kind = 'organization' THEN
        DELETE FROM public.indexing_tasks WHERE tenant_id = scope AND organization_id = target;
        DELETE FROM public.source_runs WHERE tenant_id = scope AND organization_id = target;
        DELETE FROM public.source_schedules WHERE tenant_id = scope AND organization_id = target;
        DELETE FROM public.catalog_entries WHERE tenant_id = scope AND organization_id = target;
        DELETE FROM public.sources WHERE tenant_id = scope AND organization_id = target;
    END IF;
    PERFORM public.purge_index_resources(kind, scope, target);
END $$;
