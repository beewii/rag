-- Coordinated rollout: stop all writers before enabling lifecycle operations.
ALTER TABLE tenants ADD COLUMN deleted_at timestamptz;
ALTER TABLE organizations ADD COLUMN deleted_at timestamptz;
ALTER TABLE users ADD COLUMN deleted_at timestamptz;
ALTER TABLE tenants ADD CHECK (deleted_at IS NULL OR disabled_at IS NOT NULL);
ALTER TABLE organizations ADD CHECK (deleted_at IS NULL OR disabled_at IS NOT NULL);
ALTER TABLE users ADD CHECK (deleted_at IS NULL OR disabled_at IS NOT NULL);

CREATE TABLE resource_deletions (
    resource_type text NOT NULL CHECK (resource_type IN ('tenant','organization','member')),
    tenant_id uuid NOT NULL,
    resource_id uuid NOT NULL,
    deleted_at timestamptz NOT NULL,
    purge_after timestamptz NOT NULL CHECK (purge_after >= deleted_at),
    export_sha256 text CHECK (export_sha256 ~ '^[0-9a-f]{64}$'),
    confirmed_at timestamptz,
    actor_uri text NOT NULL,
    request_id text NOT NULL CHECK (request_id ~ '^[0-9a-f]{32}$'),
    PRIMARY KEY (resource_type,tenant_id,resource_id),
    CHECK ((confirmed_at IS NULL) = (export_sha256 IS NULL))
);
CREATE INDEX resource_deletions_due ON resource_deletions(purge_after) WHERE confirmed_at IS NOT NULL;
REVOKE ALL ON resource_deletions FROM PUBLIC, go_saas_app, go_saas_provisioner, go_saas_webhook;
GRANT SELECT ON resource_deletions TO go_saas_provisioner;

-- A global, infrequent exclusive lifecycle operation fences normal shared writers.
-- Use this guard before row locks; product adapters participate through the same API.
CREATE FUNCTION require_live_resource(kind text, scope uuid, target uuid) RETURNS void
LANGUAGE plpgsql SET search_path=pg_catalog AS $$
BEGIN
    IF EXISTS(SELECT 1 FROM public.tenants WHERE id=scope AND deleted_at IS NOT NULL)
       OR (kind='organization' AND EXISTS(SELECT 1 FROM public.organizations WHERE tenant_id=scope AND id=target AND deleted_at IS NOT NULL))
       OR (kind='member' AND EXISTS(SELECT 1 FROM public.users WHERE tenant_id=scope AND id=target AND deleted_at IS NOT NULL)) THEN
        RAISE EXCEPTION 'resource deleted' USING ERRCODE='P7501';
    END IF;
END $$;
REVOKE ALL ON FUNCTION require_live_resource(text,uuid,uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION require_live_resource(text,uuid,uuid) TO go_saas_app,go_saas_provisioner;

CREATE FUNCTION protect_deleted_resource() RETURNS trigger
LANGUAGE plpgsql SET search_path=pg_catalog AS $$
DECLARE scope uuid; target uuid; kind text;
BEGIN
    -- Only owner-run lifecycle functions may change or purge frozen state.
    IF current_user = 'go_saas' THEN
        IF TG_OP='DELETE' THEN RETURN OLD; END IF;
        RETURN NEW;
    END IF;
    IF TG_OP='DELETE' THEN scope:=OLD.tenant_id; ELSE
        IF TG_TABLE_NAME='tenants' THEN scope:=NEW.id; ELSE scope:=NEW.tenant_id; END IF;
    END IF;
    IF TG_TABLE_NAME IN ('tenants','organizations','users') AND TG_OP='INSERT' THEN
        IF NEW.deleted_at IS NOT NULL THEN RAISE EXCEPTION 'lifecycle state is privileged' USING ERRCODE='42501'; END IF;
    END IF;
    IF TG_TABLE_NAME IN ('tenants','organizations','users') AND TG_OP='UPDATE' THEN
        IF OLD.deleted_at IS DISTINCT FROM NEW.deleted_at THEN
            RAISE EXCEPTION 'lifecycle state is privileged' USING ERRCODE='42501';
        END IF;
    END IF;
    kind:=CASE TG_TABLE_NAME WHEN 'organizations' THEN 'organization' WHEN 'users' THEN 'member' ELSE 'tenant' END;
    IF TG_OP <> 'DELETE' AND TG_TABLE_NAME IN ('tenants','organizations','users') THEN target:=NEW.id; ELSE target:=scope; END IF;
    PERFORM public.require_live_resource(kind,scope,target);
    IF TG_TABLE_NAME='organization_memberships' THEN
        IF TG_OP='DELETE' THEN
            PERFORM public.require_live_resource('organization',scope,OLD.organization_id);
            PERFORM public.require_live_resource('member',scope,OLD.user_id);
        ELSE
            PERFORM public.require_live_resource('organization',scope,NEW.organization_id);
            PERFORM public.require_live_resource('member',scope,NEW.user_id);
        END IF;
    END IF;
    IF TG_OP='DELETE' THEN RETURN OLD; END IF;
    RETURN NEW;
END $$;
REVOKE ALL ON FUNCTION protect_deleted_resource() FROM PUBLIC;
CREATE TRIGGER protect_deleted_resource BEFORE INSERT OR UPDATE OR DELETE ON tenants FOR EACH ROW EXECUTE FUNCTION protect_deleted_resource();
CREATE TRIGGER protect_deleted_resource BEFORE INSERT OR UPDATE OR DELETE ON organizations FOR EACH ROW EXECUTE FUNCTION protect_deleted_resource();
CREATE TRIGGER protect_deleted_resource BEFORE INSERT OR UPDATE OR DELETE ON users FOR EACH ROW EXECUTE FUNCTION protect_deleted_resource();
CREATE TRIGGER protect_deleted_resource BEFORE INSERT OR UPDATE OR DELETE ON tenant_domains FOR EACH ROW EXECUTE FUNCTION protect_deleted_resource();
CREATE TRIGGER protect_deleted_resource BEFORE INSERT OR UPDATE OR DELETE ON organization_memberships FOR EACH ROW EXECUTE FUNCTION protect_deleted_resource();

CREATE FUNCTION schedule_resource_deletion(kind text, scope uuid, target uuid, actor text, request text, retention_seconds bigint)
RETURNS void LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
DECLARE stamp timestamptz; table_name text; is_owner boolean; subject text;
BEGIN
    IF kind NOT IN ('tenant','organization','member') OR (kind='tenant' AND target<>scope)
       OR retention_seconds NOT BETWEEN 1 AND 315360000 OR actor IS NULL OR length(actor) NOT BETWEEN 1 AND 2048
       OR request IS NULL OR request !~ '^[0-9a-f]{32}$' THEN RAISE EXCEPTION 'invalid deletion' USING ERRCODE='22023'; END IF;
    PERFORM pg_advisory_xact_lock(1935761755,2);
    PERFORM set_config('app.tenant_id',scope::text,true);
    IF EXISTS(SELECT 1 FROM public.resource_deletions WHERE resource_type=kind AND tenant_id=scope AND resource_id=target) THEN RETURN; END IF;
    PERFORM public.require_live_resource('tenant',scope,scope);
    table_name:=CASE kind WHEN 'tenant' THEN 'tenants' WHEN 'organization' THEN 'organizations' ELSE 'users' END;
    IF kind='tenant' THEN
        PERFORM 1 FROM public.tenants WHERE id=scope FOR UPDATE;
    ELSE
        EXECUTE format('SELECT id FROM public.%I WHERE tenant_id=$1 AND id=$2 FOR UPDATE',table_name) USING scope,target;
    END IF;
    -- Dynamic EXECUTE does not set FOUND; test existence explicitly below.
    EXECUTE format('SELECT updated_at FROM public.%I WHERE id=$1',table_name) INTO stamp USING target;
    IF stamp IS NULL THEN RAISE EXCEPTION 'resource not found' USING ERRCODE='P7504'; END IF;
    IF kind <> 'tenant' THEN
        EXECUTE format('SELECT updated_at FROM public.%I WHERE tenant_id=$1 AND id=$2',table_name) INTO stamp USING scope,target;
        IF stamp IS NULL THEN RAISE EXCEPTION 'resource not found' USING ERRCODE='P7504'; END IF;
    END IF;
    IF kind='member' THEN
        SELECT tenant_role='owner' AND disabled_at IS NULL INTO is_owner FROM public.users WHERE tenant_id=scope AND id=target;
        IF is_owner AND NOT EXISTS(SELECT 1 FROM public.users WHERE tenant_id=scope AND id<>target AND tenant_role='owner' AND disabled_at IS NULL) THEN
            RAISE EXCEPTION 'last owner' USING ERRCODE='P7509';
        END IF;
        -- A deleted member cannot be the last usable owner of a live organization.
        IF EXISTS(SELECT 1 FROM public.organization_memberships m JOIN public.organizations o ON o.tenant_id=m.tenant_id AND o.id=m.organization_id
            WHERE m.tenant_id=scope AND m.user_id=target AND m.role='owner' AND m.disabled_at IS NULL AND o.deleted_at IS NULL
            AND NOT EXISTS(SELECT 1 FROM public.organization_memberships other JOIN public.users u ON u.tenant_id=other.tenant_id AND u.id=other.user_id
                WHERE other.tenant_id=scope AND other.organization_id=m.organization_id AND other.user_id<>target
                AND other.role='owner' AND other.disabled_at IS NULL AND u.deleted_at IS NULL)) THEN
            RAISE EXCEPTION 'last owner' USING ERRCODE='P7509';
        END IF;
    END IF;
    stamp:=clock_timestamp();
    EXECUTE format('UPDATE public.%I SET deleted_at=$2,disabled_at=COALESCE(disabled_at,$2),updated_at=$2 WHERE id=$1',table_name) USING target,stamp;
    INSERT INTO public.resource_deletions VALUES(kind,scope,target,stamp,stamp+retention_seconds*interval '1 second',NULL,NULL,actor,request);
    subject:=CASE kind WHEN 'member' THEN 'account' ELSE kind END;
    INSERT INTO public.tenancy_events(tenant_id,actor_uri,request_id,action,subject_type,subject_id)
        VALUES(scope,actor,request,subject||'.deleted',subject,target::text);
END $$;
REVOKE ALL ON FUNCTION schedule_resource_deletion(text,uuid,uuid,text,text,bigint) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION schedule_resource_deletion(text,uuid,uuid,text,text,bigint) TO go_saas_provisioner;

CREATE FUNCTION confirm_resource_export(kind text, scope uuid, target uuid, digest text, actor text, request text)
RETURNS void LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
DECLARE existing text; subject text;
BEGIN
    PERFORM pg_advisory_xact_lock(1935761755,2);
    PERFORM set_config('app.tenant_id',scope::text,true);
    IF digest IS NULL OR digest !~ '^[0-9a-f]{64}$' THEN RAISE EXCEPTION 'invalid export digest' USING ERRCODE='22023'; END IF;
    SELECT export_sha256 INTO existing FROM public.resource_deletions WHERE resource_type=kind AND tenant_id=scope AND resource_id=target FOR UPDATE;
    IF NOT FOUND THEN RAISE EXCEPTION 'resource not deleted' USING ERRCODE='P7510'; END IF;
    IF existing IS NOT NULL THEN
        IF existing<>digest THEN RAISE EXCEPTION 'export already confirmed' USING ERRCODE='P7510'; END IF;
        RETURN;
    END IF;
    UPDATE public.resource_deletions SET export_sha256=digest,confirmed_at=clock_timestamp()
        WHERE resource_type=kind AND tenant_id=scope AND resource_id=target;
    subject:=CASE kind WHEN 'member' THEN 'account' ELSE kind END;
    INSERT INTO public.tenancy_events(tenant_id,actor_uri,request_id,action,subject_type,subject_id)
        VALUES(scope,actor,request,subject||'.export_confirmed',subject,target::text);
END $$;
REVOKE ALL ON FUNCTION confirm_resource_export(text,uuid,uuid,text,text,text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION confirm_resource_export(text,uuid,uuid,text,text,text) TO go_saas_provisioner;

-- Terminal facts live outside the tenant being removed. No contact data or actor
-- account reference survives here; the digest refers to the acknowledged export.
CREATE TABLE resource_purge_events (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(), sequence bigint UNIQUE,
    tenant_id uuid NOT NULL, resource_type text NOT NULL, resource_key jsonb NOT NULL,
    etag text NOT NULL, export_sha256 text NOT NULL,
    request_id text NOT NULL DEFAULT replace(gen_random_uuid()::text,'-',''),
    occurred_at timestamptz NOT NULL DEFAULT clock_timestamp()
);
REVOKE ALL ON resource_purge_events FROM PUBLIC,go_saas_app,go_saas_provisioner,go_saas_webhook;
CREATE TRIGGER sequence_purge_event BEFORE INSERT ON resource_purge_events FOR EACH ROW EXECUTE FUNCTION sequence_change_event();
CREATE FUNCTION publish_purge_event() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
BEGIN
    INSERT INTO public.change_publication(sequence,id,tenant_id,event_type,resource_type,resource_key,etag,request_id,occurred_at)
        VALUES(NEW.sequence,NEW.id,NEW.tenant_id,NEW.resource_type||'.purged.v1',NEW.resource_type,NEW.resource_key,NEW.etag,NEW.request_id,NEW.occurred_at);
    RETURN NEW;
END $$;
REVOKE ALL ON FUNCTION publish_purge_event() FROM PUBLIC;
CREATE TRIGGER publish_purge_event AFTER INSERT ON resource_purge_events FOR EACH ROW EXECUTE FUNCTION publish_purge_event();

-- Product migrations replace this transaction-local hook to remove their own
-- descendants. A hook error or remaining foreign key aborts the entire purge.
CREATE FUNCTION purge_product_resources(kind text, scope uuid, target uuid) RETURNS void
LANGUAGE plpgsql SET search_path=pg_catalog AS $$ BEGIN RETURN; END $$;
REVOKE ALL ON FUNCTION purge_product_resources(text,uuid,uuid) FROM PUBLIC;

CREATE FUNCTION purge_resource(kind text, scope uuid, target uuid) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
DECLARE job public.resource_deletions; key jsonb; removed_max bigint; previous_scope text:=current_setting('app.tenant_id',true);
BEGIN
    PERFORM pg_advisory_xact_lock(1935761755,2);
    PERFORM set_config('app.tenant_id',scope::text,true);
    SELECT * INTO job FROM public.resource_deletions WHERE resource_type=kind AND tenant_id=scope AND resource_id=target FOR UPDATE;
    IF NOT FOUND OR job.confirmed_at IS NULL OR job.purge_after>clock_timestamp() THEN RETURN false; END IF;
    -- A pending parent owns its entire frozen subtree and its export receipt.
    IF kind<>'tenant' AND EXISTS(SELECT 1 FROM public.tenants WHERE id=scope AND deleted_at IS NOT NULL) THEN RETURN false; END IF;
    PERFORM pg_advisory_xact_lock_shared(1935761755,1);
    PERFORM public.purge_product_resources(kind,scope,target);
    -- Fence enqueue while removing both publication and materialized deliveries.
    PERFORM 1 FROM public.change_publication_state WHERE singleton FOR UPDATE;
    key:=jsonb_build_object('tenant_id',scope);
    IF kind='organization' THEN key:=key||jsonb_build_object('organization_id',target);
    ELSIF kind='member' THEN key:=key||jsonb_build_object('member_id',target); END IF;
    SELECT max(sequence) INTO removed_max FROM public.change_publication WHERE resource_key @> key;
    UPDATE public.webhook_subscriptions SET history_lost_at=clock_timestamp() WHERE last_sequence<removed_max;
    DELETE FROM public.webhook_deliveries WHERE (convert_from(body,'UTF8')::jsonb->'data'->'key') @> key;
    DELETE FROM public.change_publication WHERE resource_key @> key;
    DELETE FROM public.resource_purge_events WHERE resource_key @> key;
    IF kind='tenant' THEN
        DELETE FROM public.sessions WHERE hostname IN (SELECT hostname FROM public.tenant_domains WHERE tenant_id=scope);
        DELETE FROM public.session_handoffs WHERE active_tenant_id=scope OR target_hostname IN (SELECT hostname FROM public.tenant_domains WHERE tenant_id=scope);
        DELETE FROM public.auth_requests WHERE target_tenant_id=scope OR target_hostname IN (SELECT hostname FROM public.tenant_domains WHERE tenant_id=scope);
        UPDATE public.sessions SET active_tenant_id=NULL WHERE active_tenant_id=scope;
        DELETE FROM public.tenancy_events WHERE tenant_id=scope;
        DELETE FROM public.platform_events WHERE (subject_type='tenant' AND subject_id=scope::text)
            OR (subject_type='tenant_domain' AND split_part(subject_id,':',1)=scope::text);
        DELETE FROM public.organization_memberships WHERE tenant_id=scope;
        DELETE FROM public.users WHERE tenant_id=scope;
        DELETE FROM public.organizations WHERE tenant_id=scope;
        DELETE FROM public.tenant_domains WHERE tenant_id=scope;
        DELETE FROM public.tenants WHERE id=scope;
        DELETE FROM public.resource_deletions WHERE tenant_id=scope;
    ELSIF kind='organization' THEN
        DELETE FROM public.tenancy_events WHERE tenant_id=scope AND ((subject_type='organization' AND subject_id=target::text)
            OR (subject_type='organization_membership' AND split_part(subject_id,':',1)=target::text) OR resource_key @> key);
        DELETE FROM public.organization_memberships WHERE tenant_id=scope AND organization_id=target;
        DELETE FROM public.organizations WHERE tenant_id=scope AND id=target;
    ELSIF kind='member' THEN
        UPDATE public.tenancy_events SET actor_user_id=NULL,actor_uri='urn:go-saas:actor:erased' WHERE tenant_id=scope AND actor_user_id=target;
        DELETE FROM public.tenancy_events WHERE tenant_id=scope AND ((subject_type='account' AND subject_id=target::text)
            OR (subject_type='organization_membership' AND split_part(subject_id,':',2)=target::text) OR resource_key @> key);
        DELETE FROM public.organization_memberships WHERE tenant_id=scope AND user_id=target;
        DELETE FROM public.users WHERE tenant_id=scope AND id=target;
    END IF;
    DELETE FROM public.resource_deletions WHERE resource_type=kind AND tenant_id=scope AND resource_id=target;
    INSERT INTO public.resource_purge_events(tenant_id,resource_type,resource_key,etag,export_sha256)
        VALUES(scope,kind,key,'W/"u-'||(extract(epoch FROM job.deleted_at)*1000000)::bigint::text||'"',job.export_sha256);
    PERFORM set_config('app.tenant_id',COALESCE(previous_scope,''),true);
    RETURN true;
END $$;
REVOKE ALL ON FUNCTION purge_resource(text,uuid,uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION purge_resource(text,uuid,uuid) TO go_saas_webhook;

CREATE FUNCTION pending_resource_purges() RETURNS TABLE(resource_type text,tenant_id uuid,resource_id uuid)
LANGUAGE sql SECURITY DEFINER SET search_path=pg_catalog AS $$
    SELECT d.resource_type,d.tenant_id,d.resource_id FROM public.resource_deletions d
    WHERE d.confirmed_at IS NOT NULL AND d.purge_after<=clock_timestamp()
    AND (d.resource_type='tenant' OR NOT EXISTS(SELECT 1 FROM public.tenants t WHERE t.id=d.tenant_id AND t.deleted_at IS NOT NULL))
    ORDER BY d.purge_after,d.tenant_id,d.resource_type,d.resource_id LIMIT 100
$$;
REVOKE ALL ON FUNCTION pending_resource_purges() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION pending_resource_purges() TO go_saas_webhook;

CREATE OR REPLACE FUNCTION prune_change_history(audit_before timestamptz, publication_before timestamptz) RETURNS void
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
    DELETE FROM public.resource_purge_events WHERE occurred_at < audit_before;
    DELETE FROM public.platform_events WHERE occurred_at < audit_before AND (sequence IS NULL OR sequence <= safe);
END
$$;
