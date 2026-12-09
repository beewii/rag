-- Stop the servers first. A fact attributed to a plugin would lose its actor.
DO $$ BEGIN IF EXISTS(SELECT 1 FROM platform_events WHERE actor_uri IS NOT NULL) THEN
    RAISE EXCEPTION 'platform events of plugins exist; migration 000042 cannot be rolled back'; END IF; END $$;
DROP FUNCTION cancel_tenant_deletion(uuid,text,text);
DROP FUNCTION schedule_tenant_deletion(uuid,text,text,bigint);
DROP FUNCTION cancel_resource_deletion(text,uuid,uuid,text,text);
DROP FUNCTION record_plugin_tenancy_event(uuid,text,text,text,text,text);
DROP FUNCTION require_plugin_actor(text);
ALTER TABLE platform_events DROP COLUMN actor_uri;
