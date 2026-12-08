-- Lock first: a check without the lock could miss a row a writer is about
-- to commit, which DROP TABLE would then discard.
LOCK TABLE plugin_instance_configs, plugin_instance_secrets IN ACCESS EXCLUSIVE MODE;
DO $$ BEGIN IF EXISTS(SELECT 1 FROM plugin_instance_configs) OR EXISTS(SELECT 1 FROM plugin_instance_secrets) THEN RAISE EXCEPTION 'plugin instance settings exist; migration 000038 cannot be rolled back without a forward fix'; END IF; END $$;
DROP TABLE plugin_instance_secrets;
DROP TABLE plugin_instance_configs;
