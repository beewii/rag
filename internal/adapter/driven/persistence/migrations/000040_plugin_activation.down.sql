-- Lock first: a check without the lock could miss a row a writer is about
-- to commit, which DROP TABLE would then discard.
LOCK TABLE plugin_offers, plugin_offer_tenants, plugin_activations, plugin_activation_events IN ACCESS EXCLUSIVE MODE;
-- The migration owner is NOBYPASSRLS; let it see every tenant's rows while
-- proving that no activation would be silently discarded.
ALTER TABLE plugin_activations NO FORCE ROW LEVEL SECURITY;
ALTER TABLE plugin_activation_events NO FORCE ROW LEVEL SECURITY;
DO $$ BEGIN IF EXISTS(SELECT 1 FROM plugin_offers) OR EXISTS(SELECT 1 FROM plugin_activations) OR EXISTS(SELECT 1 FROM plugin_activation_events) THEN RAISE EXCEPTION 'plugin offers or activations exist; migration 000040 cannot be rolled back without a forward fix'; END IF; END $$;
DROP FUNCTION plugin_activated_tenants();
DROP FUNCTION plugin_enabled_tenants(text);
DROP TABLE plugin_activation_events;
DROP TABLE plugin_activations;
DROP TABLE plugin_offer_tenants;
DROP TABLE plugin_offers;
