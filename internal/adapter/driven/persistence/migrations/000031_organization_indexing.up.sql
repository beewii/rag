-- The indexing profile each organization serves, and the one being built for
-- it while a reindex runs; and the target profile of the deployment, which
-- the indexing worker records from RAG_INDEX_PROFILE. Both hold identifiers
-- only and, like the queue, have no row-level security, so that the worker
-- reconciles every organization. See
-- docs/implementation/05-indexing.md#active-profile-and-coexistence.
CREATE TABLE index_target (
    singleton      boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    storage_number integer NOT NULL REFERENCES index_profiles (storage_number),
    updated_at     timestamptz NOT NULL DEFAULT now()
);
INSERT INTO index_target (storage_number) VALUES (1);
REVOKE ALL ON index_target FROM PUBLIC;
GRANT SELECT, UPDATE ON index_target TO rag_app;

CREATE TABLE organization_index_profiles (
    tenant_id        uuid NOT NULL,
    organization_id  uuid NOT NULL,
    serving_storage  integer NOT NULL REFERENCES index_profiles (storage_number),
    building_storage integer REFERENCES index_profiles (storage_number),
    updated_at       timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, organization_id),
    CHECK (building_storage IS DISTINCT FROM serving_storage),
    -- No cascade: the purge hook removes the row first.
    CONSTRAINT organization_index_profiles_organization_fkey FOREIGN KEY (tenant_id, organization_id) REFERENCES organizations (tenant_id, id)
);
REVOKE ALL ON organization_index_profiles FROM PUBLIC;
GRANT SELECT, INSERT, UPDATE, DELETE ON organization_index_profiles TO rag_app;

-- Every organization that has a source, removed ones included, serves the
-- first profile: no release registered another one before this migration.
-- A deployment that registered one by hand reaches it through a build.
INSERT INTO organization_index_profiles (tenant_id, organization_id, serving_storage)
SELECT DISTINCT tenant_id, organization_id, 1 FROM source_schedules;

CREATE OR REPLACE FUNCTION purge_product_resources(kind text, scope uuid, target uuid) RETURNS void
LANGUAGE plpgsql SET search_path = pg_catalog AS $$
BEGIN
    IF kind = 'tenant' THEN
        DELETE FROM public.indexing_tasks WHERE tenant_id = scope;
        DELETE FROM public.organization_index_profiles WHERE tenant_id = scope;
        DELETE FROM public.source_runs WHERE tenant_id = scope;
        DELETE FROM public.source_schedules WHERE tenant_id = scope;
        DELETE FROM public.catalog_entries WHERE tenant_id = scope;
        DELETE FROM public.sources WHERE tenant_id = scope;
    ELSIF kind = 'organization' THEN
        DELETE FROM public.indexing_tasks WHERE tenant_id = scope AND organization_id = target;
        DELETE FROM public.organization_index_profiles WHERE tenant_id = scope AND organization_id = target;
        DELETE FROM public.source_runs WHERE tenant_id = scope AND organization_id = target;
        DELETE FROM public.source_schedules WHERE tenant_id = scope AND organization_id = target;
        DELETE FROM public.catalog_entries WHERE tenant_id = scope AND organization_id = target;
        DELETE FROM public.sources WHERE tenant_id = scope AND organization_id = target;
    END IF;
    PERFORM public.purge_index_resources(kind, scope, target);
END $$;
