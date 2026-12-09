-- Lock first: a check without the lock could miss a row a writer is about
-- to commit, which DROP TABLE would then discard.
LOCK TABLE plugin_role_grants IN ACCESS EXCLUSIVE MODE;
DO $$ BEGIN IF EXISTS(SELECT 1 FROM plugin_role_grants) THEN RAISE EXCEPTION 'plugin role grants exist; migration 000039 cannot be rolled back without a forward fix'; END IF; END $$;
DROP TABLE plugin_role_grants;
