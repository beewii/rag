-- Requires PostgreSQL 18 for OLD/NEW in provisioning UPSERT RETURNING.
-- Stop old writers before rollout: their provisioning PUTs do not audit.
-- Historical facts remain readable but have no sequence or publication record.
ALTER TABLE tenancy_events ALTER COLUMN actor_user_id DROP NOT NULL;
ALTER TABLE tenancy_events
    ADD COLUMN actor_uri text,
    ADD COLUMN request_id text NOT NULL DEFAULT replace(gen_random_uuid()::text, '-', ''),
    ADD COLUMN sequence bigint UNIQUE,
    ADD CONSTRAINT tenancy_events_actor_check CHECK (
        (actor_user_id IS NOT NULL)::integer + (actor_uri IS NOT NULL)::integer = 1
        AND (actor_uri IS NULL OR length(actor_uri) BETWEEN 1 AND 2048)),
    ADD CONSTRAINT tenancy_events_request_id_check CHECK (request_id ~ '^[0-9a-f]{32}$');
ALTER TABLE platform_events
    ADD COLUMN request_id text NOT NULL DEFAULT replace(gen_random_uuid()::text, '-', ''),
    ADD COLUMN sequence bigint UNIQUE,
    ADD CONSTRAINT platform_events_request_id_check CHECK (request_id ~ '^[0-9a-f]{32}$');
REVOKE INSERT ON tenancy_events FROM go_saas_app;
GRANT INSERT (tenant_id, actor_user_id, action, subject_type, subject_id, request_id)
    ON tenancy_events TO go_saas_app;
GRANT INSERT (tenant_id, actor_uri, request_id, action, subject_type, subject_id)
    ON tenancy_events TO go_saas_provisioner;

-- CACHE 1 is essential: a backend must never allocate a cached lower value
-- after the publisher has advanced past it. Neither application role owns it.
CREATE SEQUENCE change_event_sequence AS bigint CACHE 1;
CREATE TABLE change_publication (
    sequence bigint PRIMARY KEY,
    id uuid NOT NULL UNIQUE,
    tenant_id uuid NOT NULL,
    event_type text NOT NULL,
    resource_type text NOT NULL,
    resource_key jsonb NOT NULL,
    etag text NOT NULL,
    request_id text NOT NULL CHECK (request_id ~ '^[0-9a-f]{32}$'),
    occurred_at timestamptz NOT NULL
);
CREATE TABLE change_publication_state (
    singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    horizon bigint NOT NULL DEFAULT 0 CHECK (horizon >= 0),
    retention_floor bigint NOT NULL DEFAULT 0 CHECK (retention_floor BETWEEN 0 AND horizon)
);
INSERT INTO change_publication_state DEFAULT VALUES;
REVOKE ALL ON change_publication, change_publication_state, change_event_sequence
    FROM PUBLIC, go_saas_app, go_saas_provisioner;
GRANT SELECT ON change_publication, change_publication_state TO go_saas_provisioner;

CREATE FUNCTION sequence_change_event() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog AS $$
BEGIN
    PERFORM pg_advisory_xact_lock_shared(1935761755, 1);
    NEW.sequence := nextval('public.change_event_sequence');
    RETURN NEW;
END
$$;
REVOKE ALL ON FUNCTION sequence_change_event() FROM PUBLIC;
CREATE TRIGGER sequence_tenancy_event BEFORE INSERT ON tenancy_events
    FOR EACH ROW EXECUTE FUNCTION sequence_change_event();
CREATE TRIGGER sequence_platform_event BEFORE INSERT ON platform_events
    FOR EACH ROW EXECUTE FUNCTION sequence_change_event();

CREATE FUNCTION publish_change_event() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog AS $$
DECLARE
    scope uuid;
    resource text := NEW.subject_type;
    key jsonb;
    version timestamptz;
    action text := NEW.action;
BEGIN
    IF TG_TABLE_NAME = 'tenancy_events' THEN
        scope := NEW.tenant_id;
    ELSIF resource = 'tenant' THEN
        scope := NEW.subject_id::uuid;
    ELSIF resource = 'tenant_domain' THEN
        scope := split_part(NEW.subject_id, ':', 1)::uuid;
    ELSE
        RAISE EXCEPTION 'unsupported platform event subject';
    END IF;
    key := jsonb_build_object('tenant_id', scope);
    CASE resource
    WHEN 'tenant' THEN
        SELECT updated_at INTO STRICT version FROM public.tenants WHERE id = scope AND id::text = NEW.subject_id;
    WHEN 'tenant_domain' THEN
        IF TG_TABLE_NAME = 'platform_events' THEN
            key := key || jsonb_build_object('hostname', split_part(NEW.subject_id, ':', 2));
        ELSE
            key := key || jsonb_build_object('hostname', NEW.subject_id);
        END IF;
        SELECT updated_at INTO STRICT version FROM public.tenant_domains
            WHERE tenant_id = scope AND hostname = key->>'hostname';
    WHEN 'organization' THEN
        key := key || jsonb_build_object('organization_id', NEW.subject_id);
        SELECT updated_at INTO STRICT version FROM public.organizations
            WHERE tenant_id = scope AND id = NEW.subject_id::uuid;
    WHEN 'account' THEN
        resource := 'member';
        action := 'member.' || split_part(action, '.', 2);
        key := key || jsonb_build_object('member_id', NEW.subject_id);
        SELECT updated_at INTO STRICT version FROM public.users
            WHERE tenant_id = scope AND id = NEW.subject_id::uuid;
    WHEN 'organization_membership' THEN
        key := key || jsonb_build_object('organization_id', split_part(NEW.subject_id, ':', 1), 'member_id', split_part(NEW.subject_id, ':', 2));
        SELECT updated_at INTO STRICT version FROM public.organization_memberships
            WHERE tenant_id = scope AND organization_id = (key->>'organization_id')::uuid AND user_id = (key->>'member_id')::uuid;
    ELSE
        RAISE EXCEPTION 'unsupported tenancy event subject';
    END CASE;
    INSERT INTO public.change_publication
        (sequence, id, tenant_id, event_type, resource_type, resource_key, etag, request_id, occurred_at)
    VALUES (NEW.sequence, NEW.id, scope, action || '.v1', resource, key,
        'W/"u-' || (extract(epoch FROM version) * 1000000)::bigint::text || '"', NEW.request_id, NEW.occurred_at);
    RETURN NEW;
END
$$;
REVOKE ALL ON FUNCTION publish_change_event() FROM PUBLIC;
CREATE TRIGGER publish_tenancy_event AFTER INSERT ON tenancy_events
    FOR EACH ROW EXECUTE FUNCTION publish_change_event();
CREATE TRIGGER publish_platform_event AFTER INSERT ON platform_events
    FOR EACH ROW EXECUTE FUNCTION publish_change_event();

-- Use in a short, separate read-committed transaction before reading a feed.
-- A waiting exclusive lock would hold up new writers, so keep the old horizon
-- whenever an event transaction is still in flight. Gaps from rollback settle.
CREATE FUNCTION refresh_change_horizon() RETURNS bigint
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog AS $$
DECLARE result bigint;
BEGIN
    IF current_setting('transaction_isolation') <> 'read committed' THEN
        RAISE EXCEPTION 'change horizon requires read committed isolation';
    END IF;
    IF pg_try_advisory_xact_lock(1935761755, 1) THEN
        UPDATE public.change_publication_state
        SET horizon = (SELECT CASE WHEN is_called THEN last_value ELSE 0 END FROM public.change_event_sequence)
        WHERE singleton;
    END IF;
    SELECT horizon INTO result FROM public.change_publication_state WHERE singleton;
    RETURN result;
END
$$;
REVOKE ALL ON FUNCTION refresh_change_horizon() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION refresh_change_horizon() TO go_saas_provisioner;

-- Operator-only retention until the managed worker is introduced. Cutoffs are
-- deployment policy, not hard-coded durations. Never prune through an in-flight
-- sequence or create holes inside the retained publication suffix.
CREATE FUNCTION prune_change_history(audit_before timestamptz, publication_before timestamptz) RETURNS void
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
REVOKE ALL ON FUNCTION prune_change_history(timestamptz, timestamptz) FROM PUBLIC, go_saas_app, go_saas_provisioner;
