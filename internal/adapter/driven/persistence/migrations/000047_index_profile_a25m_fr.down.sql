-- Stop all servers and workers. Refuse while the profile is the target, is
-- served or built by an organization, or holds an index.
DO $$
DECLARE schema_name text;
BEGIN
    IF EXISTS (SELECT 1 FROM index_target WHERE storage_number = 2)
        OR EXISTS (SELECT 1 FROM organization_index_profiles WHERE serving_storage = 2 OR building_storage = 2) THEN
        RAISE EXCEPTION 'the index profile bekko-a25m-fr-384-v1 is in use; migration 000047 cannot be rolled back without a forward fix'
            USING HINT = 'Set RAG_INDEX_PROFILE to another profile and wait for every organization to leave this one.';
    END IF;
    IF EXISTS (
        SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
        WHERE n.nspname ~ '^idx_[0-9a-f]{32}_p2$'
    ) THEN
        RAISE EXCEPTION 'index schemas of the profile bekko-a25m-fr-384-v1 hold data; migration 000047 cannot be rolled back without a forward fix'
            USING HINT = 'Run rag index retire-profile bekko-a25m-fr-384-v1 first.';
    END IF;
    -- RESTRICT keeps a schema that holds anything else than a table.
    FOR schema_name IN SELECT nspname FROM pg_namespace WHERE nspname ~ '^idx_[0-9a-f]{32}_p2$' LOOP
        EXECUTE format('DROP SCHEMA %I RESTRICT', schema_name);
    END LOOP;
END $$;

DELETE FROM indexing_tasks WHERE storage_number = 2;
DELETE FROM index_profiles WHERE storage_number = 2;
