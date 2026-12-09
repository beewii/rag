-- A platform plugin administers tenants through Host commands. Its facts name
-- it by URI, urn:rag:actor:plugin:<name>, never by a principal. The
-- application role inserts platform facts itself: the check keeps any other
-- URI, such as the provisioner's, out of the platform audit.
ALTER TABLE platform_events
    ADD COLUMN actor_uri text,
    ADD CONSTRAINT platform_events_actor_uri_check CHECK (
        actor_uri IS NULL OR (actor_principal_id IS NULL AND actor_uri ~ '^urn:rag:actor:plugin:[a-z](-?[a-z0-9]){0,62}$'));

-- The application role writes no URI actor of its own into the tenant audit,
-- so it cannot pose as the provisioner: every function below it may call
-- takes plugin URIs only.
CREATE FUNCTION require_plugin_actor(actor text) RETURNS void
LANGUAGE plpgsql IMMUTABLE SET search_path=pg_catalog AS $$
BEGIN
    IF actor IS NULL OR actor !~ '^urn:rag:actor:plugin:[a-z](-?[a-z0-9]){0,62}$' THEN
        RAISE EXCEPTION 'invalid plugin actor' USING ERRCODE='22023';
    END IF;
END $$;
REVOKE ALL ON FUNCTION require_plugin_actor(text) FROM PUBLIC;

-- Records the facts of a plugin's Host command in the tenant audit.
CREATE FUNCTION record_plugin_tenancy_event(scope uuid, actor text, request text, action text, subject_type text, subject_id text)
RETURNS void LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
BEGIN
    PERFORM public.require_plugin_actor(actor);
    INSERT INTO public.tenancy_events(tenant_id,actor_uri,request_id,action,subject_type,subject_id)
        VALUES(scope,actor,request,action,subject_type,subject_id);
END $$;
REVOKE ALL ON FUNCTION record_plugin_tenancy_event(uuid,text,text,text,text,text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION record_plugin_tenancy_event(uuid,text,text,text,text,text) TO rag_app;

-- Takes back a scheduled deletion until its purge is due, under the exclusive
-- lifecycle lock: the resource keeps disabled_at, so it stays suspended, its
-- export confirmation goes with the deletion record, and one status_changed
-- fact publishes the change. Once the export is confirmed and the retention
-- over, the worker may already be calling the purge hooks, which erase plugin
-- data: the cancellation is refused. A child of a tenant pending deletion
-- stays frozen with it. Nothing pending on a live resource is a no-op.
CREATE FUNCTION cancel_resource_deletion(kind text, scope uuid, target uuid, actor text, request text)
RETURNS void LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
DECLARE stamp timestamptz; table_name text; subject text;
BEGIN
    IF kind NOT IN ('tenant','organization','member') OR (kind='tenant' AND target<>scope)
       OR actor IS NULL OR length(actor) NOT BETWEEN 1 AND 2048
       OR request IS NULL OR request !~ '^[0-9a-f]{32}$' THEN RAISE EXCEPTION 'invalid deletion' USING ERRCODE='22023'; END IF;
    PERFORM pg_advisory_xact_lock(1935761755,2);
    PERFORM set_config('app.tenant_id',scope::text,true);
    table_name:=CASE kind WHEN 'tenant' THEN 'tenants' WHEN 'organization' THEN 'organizations' ELSE 'users' END;
    IF kind='tenant' THEN
        SELECT updated_at INTO stamp FROM public.tenants WHERE id=scope FOR UPDATE;
    ELSE
        EXECUTE format('SELECT updated_at FROM public.%I WHERE tenant_id=$1 AND id=$2 FOR UPDATE',table_name) INTO stamp USING scope,target;
    END IF;
    IF stamp IS NULL THEN RAISE EXCEPTION 'resource not found' USING ERRCODE='P7504'; END IF;
    IF NOT EXISTS(SELECT 1 FROM public.resource_deletions WHERE resource_type=kind AND tenant_id=scope AND resource_id=target) THEN RETURN; END IF;
    IF EXISTS(SELECT 1 FROM public.resource_deletions WHERE resource_type=kind AND tenant_id=scope AND resource_id=target
        AND confirmed_at IS NOT NULL AND purge_after<=clock_timestamp()) THEN
        RAISE EXCEPTION 'purge due' USING ERRCODE='P7510';
    END IF;
    IF kind<>'tenant' THEN PERFORM public.require_live_resource('tenant',scope,scope); END IF;
    stamp:=clock_timestamp();
    EXECUTE format('UPDATE public.%I SET deleted_at=NULL,updated_at=$2 WHERE id=$1',table_name) USING target,stamp;
    DELETE FROM public.resource_deletions WHERE resource_type=kind AND tenant_id=scope AND resource_id=target;
    subject:=CASE kind WHEN 'member' THEN 'account' ELSE kind END;
    INSERT INTO public.tenancy_events(tenant_id,actor_uri,request_id,action,subject_type,subject_id)
        VALUES(scope,actor,request,subject||'.status_changed',subject,target::text);
END $$;
REVOKE ALL ON FUNCTION cancel_resource_deletion(text,uuid,uuid,text,text) FROM PUBLIC;

-- The application role schedules and cancels the deletion of a whole tenant
-- only, for the Host commands; organization and member deletion stay with the
-- provisioning role.
CREATE FUNCTION schedule_tenant_deletion(scope uuid, actor text, request text, retention_seconds bigint)
RETURNS void LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
BEGIN
    PERFORM public.require_plugin_actor(actor);
    PERFORM public.schedule_resource_deletion('tenant',scope,scope,actor,request,retention_seconds);
END $$;
REVOKE ALL ON FUNCTION schedule_tenant_deletion(uuid,text,text,bigint) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION schedule_tenant_deletion(uuid,text,text,bigint) TO rag_app;

CREATE FUNCTION cancel_tenant_deletion(scope uuid, actor text, request text)
RETURNS void LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
BEGIN
    PERFORM public.require_plugin_actor(actor);
    PERFORM public.cancel_resource_deletion('tenant',scope,scope,actor,request);
END $$;
REVOKE ALL ON FUNCTION cancel_tenant_deletion(uuid,text,text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION cancel_tenant_deletion(uuid,text,text) TO rag_app;
