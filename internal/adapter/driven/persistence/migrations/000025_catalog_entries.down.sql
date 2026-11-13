-- Stop all servers and workers. The migration owner is NOBYPASSRLS; let it see
-- every tenant's rows while proving that no catalog entry would be silently
-- discarded.
ALTER TABLE catalog_entries NO FORCE ROW LEVEL SECURITY;
DO $$ BEGIN IF EXISTS (SELECT 1 FROM catalog_entries) THEN RAISE EXCEPTION 'catalog entries exist; migration 000025 cannot be rolled back without a forward fix'; END IF; END $$;

CREATE OR REPLACE FUNCTION purge_product_resources(kind text, scope uuid, target uuid) RETURNS void
LANGUAGE plpgsql SET search_path = pg_catalog AS $$
BEGIN
    IF kind = 'tenant' THEN
        DELETE FROM public.sources WHERE tenant_id = scope;
    ELSIF kind = 'organization' THEN
        DELETE FROM public.sources WHERE tenant_id = scope AND organization_id = target;
    END IF;
    PERFORM public.purge_index_resources(kind, scope, target);
END $$;

DROP TABLE catalog_entries;
