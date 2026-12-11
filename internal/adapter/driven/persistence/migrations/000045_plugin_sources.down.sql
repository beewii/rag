-- Stop all servers and workers. The migration owner is NOBYPASSRLS; let it see
-- every tenant's rows while proving that no plugin source would be left with
-- a provider the previous release refuses.
ALTER TABLE sources NO FORCE ROW LEVEL SECURITY;
DO $$ BEGIN IF EXISTS (SELECT 1 FROM sources WHERE provider = 'plugin') THEN RAISE EXCEPTION 'plugin sources exist; remove them before rolling back migration 000045'; END IF; END $$;
ALTER TABLE sources FORCE ROW LEVEL SECURITY;

ALTER TABLE sources DROP CONSTRAINT sources_provider_check;
ALTER TABLE sources ADD CONSTRAINT sources_provider_check CHECK (provider IN ('s3', 'smb'));
