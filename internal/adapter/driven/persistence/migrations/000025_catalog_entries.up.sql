-- The document catalog: the metadata of the documents of a source, never
-- their content. See docs/implementation/03-synchronization-and-catalog.md.
CREATE TABLE catalog_entries (
    id               uuid NOT NULL DEFAULT gen_random_uuid(),
    tenant_id        uuid NOT NULL,
    organization_id  uuid NOT NULL,
    -- No foreign key: a removed source leaves its entries to its cleanup.
    -- Every write locks the source row and refuses an absent source.
    source_id        uuid NOT NULL,
    -- Byte order keeps the uniqueness and the listing order independent of
    -- the database locale.
    provider_id      text COLLATE "C" NOT NULL CHECK (octet_length(provider_id) BETWEEN 1 AND 2048),
    name             text NOT NULL CHECK (octet_length(name) BETWEEN 1 AND 1024),
    path             text COLLATE "C" NOT NULL CHECK (octet_length(path) BETWEEN 1 AND 2048),
    size             bigint NOT NULL CHECK (size >= 0),
    content_type     text NOT NULL DEFAULT '' CHECK (octet_length(content_type) <= 255),
    modified_at      timestamptz NOT NULL,
    version          text NOT NULL DEFAULT '' CHECK (octet_length(version) <= 1024),
    fingerprint      text NOT NULL DEFAULT '' CHECK (octet_length(fingerprint) <= 512),
    content_state    text NOT NULL CHECK (content_state IN ('new', 'changed', 'unchanged', 'failed')),
    -- The run that last saw the entry; the run table comes with
    -- synchronization and is pruned sooner than entries live.
    last_seen_run_id uuid NOT NULL,
    missed           boolean NOT NULL DEFAULT false,
    created_at       timestamptz NOT NULL DEFAULT now(),
    updated_at       timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (id),
    UNIQUE (tenant_id, organization_id, id),
    CONSTRAINT catalog_entries_provider_key UNIQUE (tenant_id, organization_id, source_id, provider_id),
    -- No cascade: the purge hook removes entries first, and a foreign key the
    -- hook forgot makes the purge fail closed.
    CONSTRAINT catalog_entries_organization_fkey FOREIGN KEY (tenant_id, organization_id) REFERENCES organizations (tenant_id, id)
);
CREATE INDEX catalog_entries_listing_idx ON catalog_entries (tenant_id, organization_id, source_id, path, id);

ALTER TABLE catalog_entries ENABLE ROW LEVEL SECURITY;
ALTER TABLE catalog_entries FORCE ROW LEVEL SECURITY;
CREATE POLICY catalog_entries_tenant_policy ON catalog_entries
    USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);

REVOKE ALL ON catalog_entries FROM PUBLIC;
GRANT SELECT, INSERT, UPDATE, DELETE ON catalog_entries TO rag_app;

-- The guard of sources freezes the catalog of a deleted owner too.
CREATE TRIGGER protect_deleted_resource BEFORE INSERT OR UPDATE OR DELETE ON catalog_entries
    FOR EACH ROW EXECUTE FUNCTION protect_deleted_source();

CREATE OR REPLACE FUNCTION purge_product_resources(kind text, scope uuid, target uuid) RETURNS void
LANGUAGE plpgsql SET search_path = pg_catalog AS $$
BEGIN
    IF kind = 'tenant' THEN
        DELETE FROM public.catalog_entries WHERE tenant_id = scope;
        DELETE FROM public.sources WHERE tenant_id = scope;
    ELSIF kind = 'organization' THEN
        DELETE FROM public.catalog_entries WHERE tenant_id = scope AND organization_id = target;
        DELETE FROM public.sources WHERE tenant_id = scope AND organization_id = target;
    END IF;
    PERFORM public.purge_index_resources(kind, scope, target);
END $$;
