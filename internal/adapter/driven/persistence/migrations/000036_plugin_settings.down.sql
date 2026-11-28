-- The migration owner is NOBYPASSRLS; let it see every tenant's rows while
-- proving that no plugin setting would be silently discarded.
ALTER TABLE plugin_configs NO FORCE ROW LEVEL SECURITY;
ALTER TABLE plugin_secrets NO FORCE ROW LEVEL SECURITY;
DO $$ BEGIN IF EXISTS(SELECT 1 FROM plugin_configs) OR EXISTS(SELECT 1 FROM plugin_secrets) THEN RAISE EXCEPTION 'plugin settings exist; migration 000036 cannot be rolled back without a forward fix'; END IF; END $$;
DROP TABLE plugin_secrets;
DROP TABLE plugin_configs;
DROP FUNCTION protect_deleted_plugin_settings();
