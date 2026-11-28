-- Collections are organization data, local to RAG: the control plane never
-- provisions them. See docs/implementation/06-collections-and-access.md.
CREATE TABLE collections (
    id              uuid NOT NULL DEFAULT gen_random_uuid(),
    tenant_id       uuid NOT NULL,
    organization_id uuid NOT NULL,
    name            text NOT NULL CHECK (char_length(name) BETWEEN 1 AND 100),
    description     text NOT NULL DEFAULT '' CHECK (char_length(description) <= 500),
    created_at      timestamptz NOT NULL DEFAULT now(),
    updated_at      timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (id),
    -- The target of the composite keys of document links and grants.
    UNIQUE (tenant_id, organization_id, id),
    -- No cascade: the purge hook removes collections first, and a foreign key
    -- the hook forgot makes the purge fail closed.
    CONSTRAINT collections_organization_fkey FOREIGN KEY (tenant_id, organization_id) REFERENCES organizations (tenant_id, id)
);
-- Names are unique within an organization without case; the index also
-- serves the list, which is ordered by name.
CREATE UNIQUE INDEX collections_tenant_organization_name_key ON collections (tenant_id, organization_id, lower(name));

ALTER TABLE collections ENABLE ROW LEVEL SECURITY;
ALTER TABLE collections FORCE ROW LEVEL SECURITY;
CREATE POLICY collections_tenant_policy ON collections
    USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);

REVOKE ALL ON collections FROM PUBLIC;
GRANT SELECT, INSERT, UPDATE, DELETE ON collections TO rag_app;

-- Pending deletion of the tenant or the organization freezes its collections.
-- Owner-run lifecycle functions bypass this guard.
CREATE FUNCTION protect_deleted_collection() RETURNS trigger
LANGUAGE plpgsql SET search_path = pg_catalog AS $$
DECLARE item record;
BEGIN
    IF TG_OP = 'DELETE' THEN item := OLD; ELSE item := NEW; END IF;
    IF current_user <> 'rag' THEN
        PERFORM public.require_live_resource('organization', item.tenant_id, item.organization_id);
    END IF;
    RETURN item;
END $$;
REVOKE ALL ON FUNCTION protect_deleted_collection() FROM PUBLIC;
CREATE TRIGGER protect_deleted_resource BEFORE INSERT OR UPDATE OR DELETE ON collections
    FOR EACH ROW EXECUTE FUNCTION protect_deleted_collection();

CREATE OR REPLACE FUNCTION purge_product_resources(kind text, scope uuid, target uuid) RETURNS void
LANGUAGE plpgsql SET search_path = pg_catalog AS $$
BEGIN
    IF kind = 'tenant' THEN
        DELETE FROM public.collections WHERE tenant_id = scope;
        DELETE FROM public.indexing_tasks WHERE tenant_id = scope;
        DELETE FROM public.organization_index_profiles WHERE tenant_id = scope;
        DELETE FROM public.source_runs WHERE tenant_id = scope;
        DELETE FROM public.source_schedules WHERE tenant_id = scope;
        DELETE FROM public.catalog_entries WHERE tenant_id = scope;
        DELETE FROM public.sources WHERE tenant_id = scope;
    ELSIF kind = 'organization' THEN
        DELETE FROM public.collections WHERE tenant_id = scope AND organization_id = target;
        DELETE FROM public.indexing_tasks WHERE tenant_id = scope AND organization_id = target;
        DELETE FROM public.organization_index_profiles WHERE tenant_id = scope AND organization_id = target;
        DELETE FROM public.source_runs WHERE tenant_id = scope AND organization_id = target;
        DELETE FROM public.source_schedules WHERE tenant_id = scope AND organization_id = target;
        DELETE FROM public.catalog_entries WHERE tenant_id = scope AND organization_id = target;
        DELETE FROM public.sources WHERE tenant_id = scope AND organization_id = target;
    END IF;
    PERFORM public.purge_index_resources(kind, scope, target);
END $$;
