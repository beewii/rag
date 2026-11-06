-- Destructive: discards publication history/cursors and URI-attributed facts.
-- Stop all writers and restore the previous binary together with this rollback.
DROP TRIGGER publish_tenancy_event ON tenancy_events;
DROP TRIGGER publish_platform_event ON platform_events;
DROP TRIGGER sequence_tenancy_event ON tenancy_events;
DROP TRIGGER sequence_platform_event ON platform_events;
DROP FUNCTION prune_change_history(timestamptz, timestamptz);
DROP FUNCTION refresh_change_horizon();
DROP FUNCTION publish_change_event();
DROP FUNCTION sequence_change_event();
DROP TABLE change_publication, change_publication_state;
DROP SEQUENCE change_event_sequence;
DO $$
DECLARE scope uuid;
BEGIN
    FOR scope IN SELECT id FROM tenants LOOP
        PERFORM set_config('app.tenant_id', scope::text, true);
        DELETE FROM tenancy_events WHERE tenant_id = scope AND actor_user_id IS NULL;
    END LOOP;
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'go_saas_provisioner') THEN
        REVOKE INSERT (tenant_id, actor_uri, request_id, action, subject_type, subject_id) ON tenancy_events FROM go_saas_provisioner;
    END IF;
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'go_saas_app') THEN
        REVOKE INSERT (tenant_id, actor_user_id, action, subject_type, subject_id, request_id) ON tenancy_events FROM go_saas_app;
        GRANT INSERT ON tenancy_events TO go_saas_app;
    END IF;
END $$;
ALTER TABLE tenancy_events DROP CONSTRAINT tenancy_events_actor_check,
    DROP COLUMN actor_uri, DROP COLUMN request_id, DROP COLUMN sequence;
ALTER TABLE tenancy_events ALTER COLUMN actor_user_id SET NOT NULL;
ALTER TABLE platform_events DROP COLUMN request_id, DROP COLUMN sequence;
