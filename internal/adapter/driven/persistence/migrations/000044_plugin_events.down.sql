-- Stop the servers first. The cursors go: after migrating up again, every
-- plugin starts at the feed horizon and misses the events in between.
REVOKE EXECUTE ON FUNCTION refresh_change_horizon() FROM rag_app;
DROP FUNCTION next_plugin_event(bigint, text[]);
DROP TABLE plugin_event_failures;
DROP TABLE plugin_event_cursors;
