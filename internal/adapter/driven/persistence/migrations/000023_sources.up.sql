-- Sources are organization data, local to RAG: the control plane never
-- provisions them. See docs/implementation/02-sources-and-connectors.md.
CREATE TABLE sources (
    id                uuid NOT NULL DEFAULT gen_random_uuid(),
    tenant_id         uuid NOT NULL,
    organization_id   uuid NOT NULL,
    provider          text NOT NULL CHECK (provider IN ('s3', 'smb')),
    name              text NOT NULL CHECK (char_length(name) BETWEEN 1 AND 100),
    -- The provider location, without any credential. The persistence adapter
    -- writes it; the domain validates every field.
    location          jsonb NOT NULL CHECK (jsonb_typeof(location) = 'object' AND octet_length(location::text) <= 4096),
    disabled_at       timestamptz,
    last_test_outcome text CHECK (last_test_outcome IN ('succeeded', 'unreachable', 'address_refused', 'credential_refused', 'permission_missing', 'location_missing', 'failed')),
    last_tested_at    timestamptz,
    created_at        timestamptz NOT NULL DEFAULT now(),
    updated_at        timestamptz NOT NULL DEFAULT now(),
    CHECK ((last_test_outcome IS NULL) = (last_tested_at IS NULL)),
    PRIMARY KEY (id),
    UNIQUE (tenant_id, organization_id, id),
    -- No cascade: the purge hook removes sources first, and a foreign key the
    -- hook forgot makes the purge fail closed.
    CONSTRAINT sources_organization_fkey FOREIGN KEY (tenant_id, organization_id) REFERENCES organizations (tenant_id, id)
);
CREATE UNIQUE INDEX sources_tenant_organization_name_key ON sources (tenant_id, organization_id, lower(name));

ALTER TABLE sources ENABLE ROW LEVEL SECURITY;
ALTER TABLE sources FORCE ROW LEVEL SECURITY;
CREATE POLICY sources_tenant_policy ON sources
    USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);

REVOKE ALL ON sources FROM PUBLIC;
GRANT SELECT, INSERT, UPDATE, DELETE ON sources TO rag_app;

-- Pending deletion of the tenant or the organization freezes its sources.
-- Owner-run lifecycle functions bypass this guard.
CREATE FUNCTION protect_deleted_source() RETURNS trigger
LANGUAGE plpgsql SET search_path = pg_catalog AS $$
DECLARE item record;
BEGIN
    IF TG_OP = 'DELETE' THEN item := OLD; ELSE item := NEW; END IF;
    IF current_user <> 'rag' THEN
        PERFORM public.require_live_resource('organization', item.tenant_id, item.organization_id);
    END IF;
    RETURN item;
END $$;
REVOKE ALL ON FUNCTION protect_deleted_source() FROM PUBLIC;
CREATE TRIGGER protect_deleted_resource BEFORE INSERT OR UPDATE OR DELETE ON sources
    FOR EACH ROW EXECUTE FUNCTION protect_deleted_source();

-- The purge runs as rag inside the tenant context purge_resource sets, so the
-- tenant policy admits these deletions. A later product migration adds its
-- own cleanup beside them.
CREATE OR REPLACE FUNCTION purge_product_resources(kind text, scope uuid, target uuid) RETURNS void
LANGUAGE plpgsql SET search_path = pg_catalog AS $$
BEGIN
    IF kind = 'tenant' THEN
        DELETE FROM public.sources WHERE tenant_id = scope;
    ELSIF kind = 'organization' THEN
        DELETE FROM public.sources WHERE tenant_id = scope AND organization_id = target;
    END IF;
    PERFORM public.purge_index_resources(kind, scope, target);
END $$;
