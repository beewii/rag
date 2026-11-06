-- Stops delivery and destroys subscription secrets, checkpoints and attempts.
-- The publication feed and its identity remain intact.
DROP FUNCTION maintain_webhook_history(timestamptz,timestamptz,timestamptz,timestamptz);
DROP TABLE webhook_deliveries, webhook_subscriptions;
REVOKE EXECUTE ON FUNCTION refresh_change_horizon() FROM go_saas_webhook;
REVOKE ALL ON change_publication, change_publication_state, change_feed_identity FROM go_saas_webhook;
REVOKE UPDATE(singleton) ON change_publication_state FROM go_saas_webhook;
