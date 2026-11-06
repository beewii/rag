-- Stop all servers and workers. Pending deletion cannot be rolled back into
-- an older binary that could reactivate frozen resources.
DO $$ BEGIN IF EXISTS(SELECT 1 FROM resource_deletions) THEN RAISE EXCEPTION 'pending deletions require a forward fix or completed purge'; END IF; END $$;
DROP TRIGGER protect_deleted_resource ON tenants;
DROP TRIGGER protect_deleted_resource ON organizations;
DROP TRIGGER protect_deleted_resource ON users;
DROP TRIGGER protect_deleted_resource ON tenant_domains;
DROP TRIGGER protect_deleted_resource ON organization_memberships;
DROP FUNCTION pending_resource_purges();
DROP FUNCTION purge_resource(text,uuid,uuid);
DROP FUNCTION purge_product_resources(text,uuid,uuid);
DROP FUNCTION confirm_resource_export(text,uuid,uuid,text,text,text);
DROP FUNCTION schedule_resource_deletion(text,uuid,uuid,text,text,bigint);
DROP FUNCTION protect_deleted_resource();
DROP FUNCTION require_live_resource(text,uuid,uuid);
DROP TABLE resource_purge_events;
DROP FUNCTION publish_purge_event();
DROP TABLE resource_deletions;
ALTER TABLE tenants DROP COLUMN deleted_at;
ALTER TABLE organizations DROP COLUMN deleted_at;
ALTER TABLE users DROP COLUMN deleted_at;
CREATE OR REPLACE FUNCTION prune_change_history(audit_before timestamptz, publication_before timestamptz) RETURNS void
LANGUAGE plpgsql SET search_path = pg_catalog AS $$
DECLARE
    safe bigint;
    floor bigint;
    scope uuid;
    previous_scope text := current_setting('app.tenant_id', true);
BEGIN
    IF audit_before IS NULL OR publication_before IS NULL
       OR audit_before > statement_timestamp() OR publication_before > statement_timestamp() THEN
        RAISE EXCEPTION 'retention cutoffs must be non-null and in the past';
    END IF;
    safe := public.refresh_change_horizon();
    SELECT LEAST(safe, COALESCE(min(sequence) - 1, safe)) INTO floor
        FROM public.change_publication WHERE occurred_at >= publication_before;
    UPDATE public.change_publication_state SET retention_floor = GREATEST(retention_floor, floor) WHERE singleton;
    DELETE FROM public.change_publication WHERE sequence <= floor;
    FOR scope IN SELECT id FROM public.tenants LOOP
        PERFORM set_config('app.tenant_id', scope::text, true);
        DELETE FROM public.tenancy_events WHERE tenant_id = scope AND occurred_at < audit_before
            AND (sequence IS NULL OR sequence <= safe);
    END LOOP;
    PERFORM set_config('app.tenant_id', COALESCE(previous_scope, ''), true);
    DELETE FROM public.platform_events WHERE occurred_at < audit_before AND (sequence IS NULL OR sequence <= safe);
END
$$;
