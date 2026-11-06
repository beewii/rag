-- Product facts reuse the tenant audit, sequence, safe horizon and retention.
-- The application owns its resource keys; only identifiers belong in this field.
ALTER TABLE tenancy_events
    ADD COLUMN resource_key jsonb,
    ADD COLUMN resource_etag text,
    ADD CONSTRAINT tenancy_events_resource_check CHECK (
        (resource_key IS NULL AND resource_etag IS NULL)
        OR (resource_key IS NOT NULL AND resource_etag IS NOT NULL
            AND jsonb_typeof(resource_key) = 'object'
            AND resource_key ? 'tenant_id'
            AND (resource_key->>'tenant_id' = tenant_id::text) IS TRUE
            AND NOT jsonb_path_exists(resource_key, '$.* ? (@.type() != "string")')
            AND octet_length(resource_key::text) <= 4096
            AND resource_etag ~ '^W/"u--?[0-9]+"$'
            AND subject_type ~ '^[a-z][a-z0-9_]{0,63}$'
            AND subject_type NOT IN ('tenant', 'tenant_domain', 'organization', 'account', 'member', 'organization_membership', 'webhook_subscription')
            AND action ~ ('^' || subject_type || '\.[a-z][a-z0-9_]{0,63}$')));
GRANT INSERT (resource_key, resource_etag) ON tenancy_events TO go_saas_app, go_saas_provisioner;

CREATE OR REPLACE FUNCTION publish_change_event() RETURNS trigger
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
    IF TG_TABLE_NAME = 'tenancy_events' THEN
        IF NEW.resource_key IS NOT NULL THEN
            INSERT INTO public.change_publication
                (sequence, id, tenant_id, event_type, resource_type, resource_key, etag, request_id, occurred_at)
            VALUES (NEW.sequence, NEW.id, scope, action || '.v1', resource, NEW.resource_key,
                NEW.resource_etag, NEW.request_id, NEW.occurred_at);
            RETURN NEW;
        END IF;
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
