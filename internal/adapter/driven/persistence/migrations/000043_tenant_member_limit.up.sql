-- The most active members a tenant may have; 0 is no limit. The application
-- checks it on every write that activates an account, under the tenant owner
-- lock that a limit change takes too.
ALTER TABLE tenants ADD COLUMN max_active_members bigint NOT NULL DEFAULT 0
    CHECK (max_active_members BETWEEN 0 AND 4294967295);

-- A limit is RAG's own setting: its fact stays in the platform audit, off the
-- change feed, and takes no feed sequence.
DROP TRIGGER sequence_platform_event ON platform_events;
CREATE TRIGGER sequence_platform_event BEFORE INSERT ON platform_events
    FOR EACH ROW WHEN (NEW.action <> 'tenant.limits_changed') EXECUTE FUNCTION sequence_change_event();
DROP TRIGGER publish_platform_event ON platform_events;
CREATE TRIGGER publish_platform_event AFTER INSERT ON platform_events
    FOR EACH ROW WHEN (NEW.action <> 'tenant.limits_changed') EXECUTE FUNCTION publish_change_event();
