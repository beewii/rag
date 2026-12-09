-- Stop the servers first. A configured limit would be lost silently.
DO $$ BEGIN IF EXISTS(SELECT 1 FROM tenants WHERE max_active_members <> 0) THEN
    RAISE EXCEPTION 'tenant member limits exist; migration 000043 cannot be rolled back'; END IF; END $$;
DROP TRIGGER publish_platform_event ON platform_events;
CREATE TRIGGER publish_platform_event AFTER INSERT ON platform_events
    FOR EACH ROW EXECUTE FUNCTION publish_change_event();
DROP TRIGGER sequence_platform_event ON platform_events;
CREATE TRIGGER sequence_platform_event BEFORE INSERT ON platform_events
    FOR EACH ROW EXECUTE FUNCTION sequence_change_event();
ALTER TABLE tenants DROP COLUMN max_active_members;
