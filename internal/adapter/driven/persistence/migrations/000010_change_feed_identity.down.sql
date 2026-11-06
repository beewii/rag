-- Discards the feed identity: old event cursors cannot be resumed on re-upgrade.
-- Consumers must rebuild after rollback. Audit and publication rows remain.
DROP TABLE change_feed_identity;
