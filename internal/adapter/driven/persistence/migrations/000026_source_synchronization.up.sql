-- Synchronization of sources: the schedule the worker claims and the runs it
-- records. See docs/implementation/03-synchronization-and-catalog.md.

-- The schedule holds identifiers and times only, without row-level security,
-- so that rag_app finds the due sources of every tenant; the worker then reads
-- and writes the source, its runs and its catalog under the tenant context.
-- A row outlives its source while removed_at is set: it is then the cleanup
-- of the entries the source left.
CREATE TABLE source_schedules (
    source_id        uuid PRIMARY KEY,
    tenant_id        uuid NOT NULL,
    organization_id  uuid NOT NULL,
    next_due_at      timestamptz NOT NULL DEFAULT now(),
    -- A manual trigger waiting for the next run.
    manual           boolean NOT NULL DEFAULT false,
    failures         integer NOT NULL DEFAULT 0 CHECK (failures >= 0),
    lease_token      uuid,
    lease_expires_at timestamptz,
    removed_at       timestamptz,
    CHECK ((lease_token IS NULL) = (lease_expires_at IS NULL)),
    -- No cascade: the purge hook removes schedules first.
    CONSTRAINT source_schedules_organization_fkey FOREIGN KEY (tenant_id, organization_id) REFERENCES organizations (tenant_id, id)
);
CREATE INDEX source_schedules_due_idx ON source_schedules (next_due_at);
CREATE INDEX source_schedules_lease_idx ON source_schedules (tenant_id, lease_expires_at);

REVOKE ALL ON source_schedules FROM PUBLIC;
GRANT SELECT, INSERT, UPDATE, DELETE ON source_schedules TO rag_app;

-- A run is one synchronization of one source. It keeps its cursor while it
-- runs only: the cursor can hold a path.
CREATE TABLE source_runs (
    id                 uuid NOT NULL DEFAULT gen_random_uuid(),
    tenant_id          uuid NOT NULL,
    organization_id    uuid NOT NULL,
    -- No foreign key: a removed source deletes its runs itself.
    source_id          uuid NOT NULL,
    trigger            text NOT NULL CHECK (trigger IN ('scheduled', 'manual')),
    state              text NOT NULL CHECK (state IN ('running', 'succeeded', 'failed', 'cancelled')),
    reason             text CHECK (reason IN ('unreachable', 'address_refused', 'credential_refused', 'permission_missing', 'location_missing', 'credential_missing', 'credential_unavailable', 'failed')),
    -- The version of the source the discovery walks; a change restarts it.
    source_version     timestamptz NOT NULL,
    cursor             text CHECK (octet_length(cursor) BETWEEN 1 AND 8192),
    items_seen         bigint NOT NULL DEFAULT 0 CHECK (items_seen >= 0),
    items_new          bigint NOT NULL DEFAULT 0 CHECK (items_new >= 0),
    items_changed      bigint NOT NULL DEFAULT 0 CHECK (items_changed >= 0),
    items_unchanged    bigint NOT NULL DEFAULT 0 CHECK (items_unchanged >= 0),
    items_newly_missed bigint NOT NULL DEFAULT 0 CHECK (items_newly_missed >= 0),
    items_removed      bigint NOT NULL DEFAULT 0 CHECK (items_removed >= 0),
    started_at         timestamptz NOT NULL DEFAULT now(),
    heartbeat_at       timestamptz NOT NULL DEFAULT now(),
    ended_at           timestamptz,
    CHECK ((state = 'running') = (ended_at IS NULL)),
    CHECK (state = 'running' OR cursor IS NULL),
    CHECK ((state = 'failed') = (reason IS NOT NULL)),
    PRIMARY KEY (id),
    UNIQUE (tenant_id, organization_id, id),
    -- No cascade: the purge hook removes runs first.
    CONSTRAINT source_runs_organization_fkey FOREIGN KEY (tenant_id, organization_id) REFERENCES organizations (tenant_id, id)
);
CREATE UNIQUE INDEX source_runs_running_key ON source_runs (tenant_id, organization_id, source_id) WHERE state = 'running';
CREATE INDEX source_runs_source_idx ON source_runs (tenant_id, organization_id, source_id, started_at);
CREATE INDEX source_runs_ended_idx ON source_runs (tenant_id, ended_at) WHERE ended_at IS NOT NULL;

ALTER TABLE source_runs ENABLE ROW LEVEL SECURITY;
ALTER TABLE source_runs FORCE ROW LEVEL SECURITY;
CREATE POLICY source_runs_tenant_policy ON source_runs
    USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);

REVOKE ALL ON source_runs FROM PUBLIC;
GRANT SELECT, INSERT, UPDATE, DELETE ON source_runs TO rag_app;

-- Every existing source is due at once. The migration owner is NOBYPASSRLS:
-- let it see the sources of every tenant for the copy. The runner sends this
-- file as one statement, which PostgreSQL runs as one transaction: no other
-- session ever sees sources without forced row-level security, and a failure
-- rolls back to it.
ALTER TABLE sources NO FORCE ROW LEVEL SECURITY;
INSERT INTO source_schedules (source_id, tenant_id, organization_id)
    SELECT id, tenant_id, organization_id FROM sources;
ALTER TABLE sources FORCE ROW LEVEL SECURITY;

CREATE OR REPLACE FUNCTION purge_product_resources(kind text, scope uuid, target uuid) RETURNS void
LANGUAGE plpgsql SET search_path = pg_catalog AS $$
BEGIN
    IF kind = 'tenant' THEN
        DELETE FROM public.source_runs WHERE tenant_id = scope;
        DELETE FROM public.source_schedules WHERE tenant_id = scope;
        DELETE FROM public.catalog_entries WHERE tenant_id = scope;
        DELETE FROM public.sources WHERE tenant_id = scope;
    ELSIF kind = 'organization' THEN
        DELETE FROM public.source_runs WHERE tenant_id = scope AND organization_id = target;
        DELETE FROM public.source_schedules WHERE tenant_id = scope AND organization_id = target;
        DELETE FROM public.catalog_entries WHERE tenant_id = scope AND organization_id = target;
        DELETE FROM public.sources WHERE tenant_id = scope AND organization_id = target;
    END IF;
    PERFORM public.purge_index_resources(kind, scope, target);
END $$;
