DO $$ BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname='go_saas_webhook' AND NOT rolbypassrls AND NOT rolsuper) THEN
        RAISE EXCEPTION 'create the NOBYPASSRLS non-superuser go_saas_webhook role before migration';
    END IF;
END $$;

CREATE TABLE webhook_subscriptions (
    id uuid PRIMARY KEY,
    url text NOT NULL,
    status text NOT NULL CHECK (status IN ('active','suspended')),
    secrets text[] NOT NULL CHECK (cardinality(secrets) BETWEEN 1 AND 2),
    updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    generation bigint NOT NULL DEFAULT 1,
    last_sequence bigint NOT NULL CHECK (last_sequence >= 0),
    history_lost_at timestamptz,
    last_delivered_at timestamptz
);
CREATE TABLE webhook_deliveries (
    subscription_id uuid NOT NULL REFERENCES webhook_subscriptions(id),
    event_id uuid NOT NULL,
    sequence bigint NOT NULL,
    body bytea NOT NULL,
    event_at timestamptz NOT NULL,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    available_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    status text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','processing','sent','failed')),
    attempts integer NOT NULL DEFAULT 0,
    lease_id uuid,
    lease_until timestamptz,
    generation bigint,
    last_error_code text,
    PRIMARY KEY(subscription_id,event_id)
);
-- Bound backlog per subscription; a slow receiver cannot grow an unbounded queue.
CREATE UNIQUE INDEX webhook_one_pending ON webhook_deliveries(subscription_id) WHERE status IN ('pending','processing');
CREATE INDEX webhook_ready ON webhook_deliveries(available_at) WHERE status IN ('pending','processing');
CREATE INDEX webhook_retention ON webhook_deliveries(updated_at) WHERE status IN ('sent','failed');
REVOKE ALL ON webhook_subscriptions, webhook_deliveries FROM PUBLIC, go_saas_app, go_saas_provisioner, go_saas_webhook;
GRANT SELECT, INSERT ON webhook_subscriptions TO go_saas_provisioner;
GRANT UPDATE(url,status,secrets,updated_at,generation) ON webhook_subscriptions TO go_saas_provisioner;
GRANT SELECT ON webhook_deliveries TO go_saas_provisioner;
GRANT SELECT ON webhook_subscriptions, change_publication, change_publication_state, change_feed_identity TO go_saas_webhook;
GRANT UPDATE(last_sequence,history_lost_at,last_delivered_at) ON webhook_subscriptions TO go_saas_webhook;
-- Row locking the horizon requires UPDATE privilege on at least one column.
GRANT UPDATE(singleton) ON change_publication_state TO go_saas_webhook;
GRANT SELECT, INSERT, UPDATE ON webhook_deliveries TO go_saas_webhook;
GRANT EXECUTE ON FUNCTION refresh_change_horizon() TO go_saas_webhook;

CREATE FUNCTION maintain_webhook_history(audit_before timestamptz, publication_before timestamptz, orphan_before timestamptz, delivery_before timestamptz) RETURNS void
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
BEGIN
    IF orphan_before IS NULL OR delivery_before IS NULL OR orphan_before > statement_timestamp() OR delivery_before > statement_timestamp() THEN
        RAISE EXCEPTION 'retention cutoffs must be non-null and in the past';
    END IF;
    PERFORM public.prune_change_history(audit_before,publication_before);
    PERFORM public.delete_orphan_principals(orphan_before);
    DELETE FROM public.webhook_deliveries WHERE status IN ('sent','failed') AND updated_at < delivery_before;
END $$;
REVOKE ALL ON FUNCTION maintain_webhook_history(timestamptz,timestamptz,timestamptz,timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION maintain_webhook_history(timestamptz,timestamptz,timestamptz,timestamptz) TO go_saas_webhook;
