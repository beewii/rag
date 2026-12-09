-- Where each plugin that subscribes to events stands in the change feed:
-- sequence is the last event it was given or moved past. The next event it
-- subscribes to is delivered in order, one at a time: pending_sequence names
-- it once a delivery failed, with its failed attempts and the time of the
-- next one. lease_id fences a delivery in progress, so one replica delivers
-- an event at a time and a replica whose lease expired cannot acknowledge
-- it. Platform data, like plugin_role_grants: no tenant reads it.
CREATE TABLE plugin_event_cursors (
    plugin_name       text PRIMARY KEY CHECK (plugin_name ~ '^[a-z][a-z0-9-]{0,62}$'),
    sequence          bigint NOT NULL CHECK (sequence >= 0),
    pending_sequence  bigint,
    attempts          integer NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    available_at      timestamptz NOT NULL DEFAULT now(),
    lease_id          uuid,
    lease_until       timestamptz,
    last_error        text CHECK (last_error IN ('failed', 'timeout', 'unavailable')),
    last_delivered_at timestamptz,
    history_lost_at   timestamptz,
    updated_at        timestamptz NOT NULL DEFAULT now(),
    CHECK (pending_sequence IS NULL OR pending_sequence > sequence),
    CHECK ((lease_id IS NULL) = (lease_until IS NULL))
);

-- The events a plugin failed every attempt of, identifiers only: no tenant,
-- resource or plugin error. The host keeps the last 100 of each plugin.
CREATE TABLE plugin_event_failures (
    plugin_name text NOT NULL REFERENCES plugin_event_cursors (plugin_name) ON DELETE CASCADE,
    sequence    bigint NOT NULL,
    event_id    uuid NOT NULL,
    event_type  text NOT NULL,
    attempts    integer NOT NULL CHECK (attempts > 0),
    reason      text NOT NULL CHECK (reason IN ('failed', 'timeout', 'unavailable')),
    failed_at   timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (plugin_name, sequence)
);

REVOKE ALL ON plugin_event_cursors, plugin_event_failures FROM PUBLIC;
GRANT SELECT, INSERT, UPDATE ON plugin_event_cursors TO rag_app;
GRANT SELECT, INSERT, DELETE ON plugin_event_failures TO rag_app;

-- The application role reads no publication row itself: this function
-- returns the safe horizon and the first event after after_sequence up to
-- it, among event_types, in one snapshot. sequence is NULL when none is
-- left. A collection grant never reaches a plugin, whatever it declares.
CREATE FUNCTION next_plugin_event(after_sequence bigint, event_types text[])
RETURNS TABLE (horizon bigint, sequence bigint, id uuid, tenant_id uuid, event_type text,
    resource_type text, resource_key jsonb, etag text, occurred_at timestamptz)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog AS $$
    SELECT s.horizon, p.sequence, p.id, p.tenant_id, p.event_type, p.resource_type, p.resource_key, p.etag, p.occurred_at
    FROM public.change_publication_state s
    LEFT JOIN LATERAL (
        SELECT c.sequence, c.id, c.tenant_id, c.event_type, c.resource_type, c.resource_key, c.etag, c.occurred_at
        FROM public.change_publication c
        WHERE c.sequence > after_sequence AND c.sequence <= s.horizon AND c.event_type = ANY (event_types)
            AND c.resource_type <> 'collection_grant'
        ORDER BY c.sequence
        LIMIT 1
    ) p ON true
    WHERE s.singleton
$$;
REVOKE ALL ON FUNCTION next_plugin_event(bigint, text[]) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION next_plugin_event(bigint, text[]) TO rag_app;
-- Settles the horizon before a read, as the webhook worker does.
GRANT EXECUTE ON FUNCTION refresh_change_horizon() TO rag_app;

-- Retention and a resource purge delete publication rows. A plugin whose
-- position is behind a deleted row may have lost history it had not
-- received: the cursor does not keep its types, so the mark says possibly.
-- It is set once, by the deletion, as purge_resource marks webhooks.
CREATE FUNCTION mark_plugin_event_loss() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog AS $$
BEGIN
    UPDATE public.plugin_event_cursors SET history_lost_at = clock_timestamp(), updated_at = clock_timestamp()
    WHERE sequence < (SELECT max(r.sequence) FROM removed r WHERE r.resource_type <> 'collection_grant');
    RETURN NULL;
END
$$;
REVOKE ALL ON FUNCTION mark_plugin_event_loss() FROM PUBLIC;
CREATE TRIGGER mark_plugin_event_loss AFTER DELETE ON change_publication
    REFERENCING OLD TABLE AS removed FOR EACH STATEMENT EXECUTE FUNCTION mark_plugin_event_loss();
