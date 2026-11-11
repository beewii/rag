-- Stop all servers and workers. The migration owner is NOBYPASSRLS; let it see
-- every tenant's rows while proving that no source would be silently
-- discarded.
ALTER TABLE sources NO FORCE ROW LEVEL SECURITY;
DO $$ BEGIN IF EXISTS (SELECT 1 FROM sources) THEN RAISE EXCEPTION 'sources exist; migration 000023 cannot be rolled back without a forward fix'; END IF; END $$;

CREATE OR REPLACE FUNCTION purge_product_resources(kind text, scope uuid, target uuid) RETURNS void
LANGUAGE plpgsql SET search_path = pg_catalog AS $$
BEGIN
    PERFORM public.purge_index_resources(kind, scope, target);
END $$;

DROP TABLE sources;
DROP FUNCTION protect_deleted_source();
