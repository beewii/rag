-- Stop all servers and workers. A pending cleanup is the only record of the
-- catalog entries a removed source left: refuse to drop it. Run history and
-- the schedule of live sources are discarded.
DO $$ BEGIN IF EXISTS (SELECT 1 FROM source_schedules WHERE removed_at IS NOT NULL) THEN RAISE EXCEPTION 'source cleanups are pending; migration 000026 cannot be rolled back without a forward fix'; END IF; END $$;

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

DROP TABLE source_runs;
DROP TABLE source_schedules;
