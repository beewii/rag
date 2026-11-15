-- The documents of a collection: explicit links between catalog entries and
-- collections of the same organization. See
-- docs/implementation/06-collections-and-access.md#collection-content.
CREATE TABLE collection_documents (
    tenant_id       uuid NOT NULL,
    organization_id uuid NOT NULL,
    collection_id   uuid NOT NULL,
    entry_id        uuid NOT NULL,
    created_at      timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, organization_id, collection_id, entry_id),
    -- No cascade: every removal of a collection or a catalog entry, and the
    -- purge hook, removes its links first with their facts, and a path that
    -- forgot them fails closed.
    CONSTRAINT collection_documents_collection_fkey FOREIGN KEY (tenant_id, organization_id, collection_id) REFERENCES collections (tenant_id, organization_id, id),
    CONSTRAINT collection_documents_entry_fkey FOREIGN KEY (tenant_id, organization_id, entry_id) REFERENCES catalog_entries (tenant_id, organization_id, id)
);
-- The removal of an entry, or of the entries of a source, finds its links.
CREATE INDEX collection_documents_entry_idx ON collection_documents (tenant_id, organization_id, entry_id);

ALTER TABLE collection_documents ENABLE ROW LEVEL SECURITY;
ALTER TABLE collection_documents FORCE ROW LEVEL SECURITY;
CREATE POLICY collection_documents_tenant_policy ON collection_documents
    USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);

REVOKE ALL ON collection_documents FROM PUBLIC;
GRANT SELECT, INSERT, DELETE ON collection_documents TO rag_app;

-- The guard of collections freezes the links of a deleted owner too.
CREATE TRIGGER protect_deleted_resource BEFORE INSERT OR UPDATE OR DELETE ON collection_documents
    FOR EACH ROW EXECUTE FUNCTION protect_deleted_collection();

CREATE OR REPLACE FUNCTION purge_product_resources(kind text, scope uuid, target uuid) RETURNS void
LANGUAGE plpgsql SET search_path = pg_catalog AS $$
BEGIN
    IF kind = 'tenant' THEN
        DELETE FROM public.collection_documents WHERE tenant_id = scope;
        DELETE FROM public.collections WHERE tenant_id = scope;
        DELETE FROM public.indexing_tasks WHERE tenant_id = scope;
        DELETE FROM public.organization_index_profiles WHERE tenant_id = scope;
        DELETE FROM public.source_runs WHERE tenant_id = scope;
        DELETE FROM public.source_schedules WHERE tenant_id = scope;
        DELETE FROM public.catalog_entries WHERE tenant_id = scope;
        DELETE FROM public.sources WHERE tenant_id = scope;
    ELSIF kind = 'organization' THEN
        DELETE FROM public.collection_documents WHERE tenant_id = scope AND organization_id = target;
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
