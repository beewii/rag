-- Stop all servers and workers. The migration owner is NOBYPASSRLS; let it see
-- every tenant's rows while proving that no credential would be silently
-- discarded.
ALTER TABLE source_credentials NO FORCE ROW LEVEL SECURITY;
DO $$ BEGIN IF EXISTS (SELECT 1 FROM source_credentials) THEN RAISE EXCEPTION 'source credentials exist; migration 000024 cannot be rolled back without a forward fix'; END IF; END $$;
DROP TABLE source_credentials;
