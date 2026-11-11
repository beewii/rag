-- Stop all servers and workers. Index storage no longer follows a purge: a
-- purged tenant leaves its schema and a purged organization its passages.
CREATE OR REPLACE FUNCTION purge_product_resources(kind text, scope uuid, target uuid) RETURNS void
LANGUAGE plpgsql SET search_path = pg_catalog AS $$ BEGIN RETURN; END $$;
DROP FUNCTION purge_index_resources(text, uuid, uuid);
