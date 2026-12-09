-- Lock first: a check without the lock could miss a row a writer is about
-- to commit, which DROP TABLE would then discard.
LOCK TABLE plugin_offers, plugin_offer_tenants, plugin_activations, plugin_activation_events IN ACCESS EXCLUSIVE MODE;
-- The migration owner is NOBYPASSRLS; let it see every tenant's rows while
-- proving that no activation would be silently discarded.
ALTER TABLE plugin_activations NO FORCE ROW LEVEL SECURITY;
ALTER TABLE plugin_activation_events NO FORCE ROW LEVEL SECURITY;
DO $$ BEGIN IF EXISTS(SELECT 1 FROM plugin_offers) OR EXISTS(SELECT 1 FROM plugin_activations) OR EXISTS(SELECT 1 FROM plugin_activation_events) THEN RAISE EXCEPTION 'plugin offers or activations exist; migration 000040 cannot be rolled back without a forward fix'; END IF; END $$;
-- Restore the purge hook of migration 000034.
CREATE OR REPLACE FUNCTION purge_product_resources(kind text, scope uuid, target uuid) RETURNS void
LANGUAGE plpgsql SET search_path = pg_catalog AS $$
BEGIN
    IF kind = 'tenant' THEN
        DELETE FROM public.collection_grants WHERE tenant_id = scope;
        DELETE FROM public.collection_documents WHERE tenant_id = scope;
        DELETE FROM public.collections WHERE tenant_id = scope;
        DELETE FROM public.indexing_tasks WHERE tenant_id = scope;
        DELETE FROM public.organization_index_profiles WHERE tenant_id = scope;
        DELETE FROM public.source_runs WHERE tenant_id = scope;
        DELETE FROM public.source_schedules WHERE tenant_id = scope;
        DELETE FROM public.catalog_entries WHERE tenant_id = scope;
        DELETE FROM public.sources WHERE tenant_id = scope;
    ELSIF kind = 'organization' THEN
        DELETE FROM public.collection_grants WHERE tenant_id = scope AND organization_id = target;
        DELETE FROM public.collection_documents WHERE tenant_id = scope AND organization_id = target;
        DELETE FROM public.collections WHERE tenant_id = scope AND organization_id = target;
        DELETE FROM public.indexing_tasks WHERE tenant_id = scope AND organization_id = target;
        DELETE FROM public.organization_index_profiles WHERE tenant_id = scope AND organization_id = target;
        DELETE FROM public.source_runs WHERE tenant_id = scope AND organization_id = target;
        DELETE FROM public.source_schedules WHERE tenant_id = scope AND organization_id = target;
        DELETE FROM public.catalog_entries WHERE tenant_id = scope AND organization_id = target;
        DELETE FROM public.sources WHERE tenant_id = scope AND organization_id = target;
    ELSIF kind = 'member' THEN
        DELETE FROM public.collection_grants WHERE tenant_id = scope AND user_id = target;
    END IF;
    PERFORM public.purge_index_resources(kind, scope, target);
END $$;
DROP FUNCTION plugin_activated_tenants();
DROP FUNCTION plugin_enabled_tenants(text);
DROP TABLE plugin_activation_events;
DROP TABLE plugin_activations;
DROP TABLE plugin_offer_tenants;
DROP TABLE plugin_offers;
