-- Grants: each gives one collection, for reading, to one member or one team
-- of the organization of the collection. See
-- docs/implementation/06-collections-and-access.md#access-model.
CREATE TABLE collection_grants (
    tenant_id       uuid NOT NULL,
    organization_id uuid NOT NULL,
    collection_id   uuid NOT NULL,
    -- The subject: the account of an organization membership, or a team.
    user_id         uuid,
    team_id         uuid,
    created_at      timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT collection_grants_subject_check CHECK (num_nonnulls(user_id, team_id) = 1),
    -- No cascade: every removal of a collection, a membership or a team, and
    -- the purge hook, removes its grants first with their facts, and a path
    -- that forgot them fails closed.
    CONSTRAINT collection_grants_collection_fkey FOREIGN KEY (tenant_id, organization_id, collection_id) REFERENCES collections (tenant_id, organization_id, id),
    CONSTRAINT collection_grants_member_fkey FOREIGN KEY (tenant_id, organization_id, user_id) REFERENCES organization_memberships (tenant_id, organization_id, user_id),
    CONSTRAINT collection_grants_team_fkey FOREIGN KEY (tenant_id, organization_id, team_id) REFERENCES teams (tenant_id, organization_id, id)
);
CREATE UNIQUE INDEX collection_grants_member_key ON collection_grants (tenant_id, organization_id, collection_id, user_id) WHERE user_id IS NOT NULL;
CREATE UNIQUE INDEX collection_grants_team_key ON collection_grants (tenant_id, organization_id, collection_id, team_id) WHERE team_id IS NOT NULL;
-- Effective access, and the removal of a subject, find the grants of a
-- member or a team.
CREATE INDEX collection_grants_member_idx ON collection_grants (tenant_id, organization_id, user_id) WHERE user_id IS NOT NULL;
CREATE INDEX collection_grants_team_idx ON collection_grants (tenant_id, organization_id, team_id) WHERE team_id IS NOT NULL;

ALTER TABLE collection_grants ENABLE ROW LEVEL SECURITY;
ALTER TABLE collection_grants FORCE ROW LEVEL SECURITY;
CREATE POLICY collection_grants_tenant_policy ON collection_grants
    USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);

REVOKE ALL ON collection_grants FROM PUBLIC;
GRANT SELECT, INSERT, DELETE ON collection_grants TO rag_app;
-- Provisioning removes the grants of a membership or a team it removes.
GRANT SELECT, DELETE ON collection_grants TO rag_provisioner;

-- The guard of collections freezes the grants of a deleted owner too.
CREATE TRIGGER protect_deleted_resource BEFORE INSERT OR UPDATE OR DELETE ON collection_grants
    FOR EACH ROW EXECUTE FUNCTION protect_deleted_collection();

CREATE OR REPLACE FUNCTION purge_product_resources(kind text, scope uuid, target uuid) RETURNS void
LANGUAGE plpgsql SET search_path = pg_catalog AS $$
BEGIN
    IF kind = 'tenant' THEN
        DELETE FROM public.collection_grants WHERE tenant_id = scope;
        DELETE FROM public.collection_documents WHERE tenant_id = scope;
        DELETE FROM public.collections WHERE tenant_id = scope;
        DELETE FROM public.indexing_tasks WHERE tenant_id = scope;
        DELETE FROM public.organization_index_profiles WHERE tenant_id = scope;
        DELETE FROM public.source_runs WHERE tenant_id = scope;
        DELETE FROM public.source_schedules WHERE tenant_id = scope;
        DELETE FROM public.catalog_entries WHERE tenant_id = scope;
        DELETE FROM public.sources WHERE tenant_id = scope;
    ELSIF kind = 'organization' THEN
        DELETE FROM public.collection_grants WHERE tenant_id = scope AND organization_id = target;
        DELETE FROM public.collection_documents WHERE tenant_id = scope AND organization_id = target;
        DELETE FROM public.collections WHERE tenant_id = scope AND organization_id = target;
        DELETE FROM public.indexing_tasks WHERE tenant_id = scope AND organization_id = target;
        DELETE FROM public.organization_index_profiles WHERE tenant_id = scope AND organization_id = target;
        DELETE FROM public.source_runs WHERE tenant_id = scope AND organization_id = target;
        DELETE FROM public.source_schedules WHERE tenant_id = scope AND organization_id = target;
        DELETE FROM public.catalog_entries WHERE tenant_id = scope AND organization_id = target;
        DELETE FROM public.sources WHERE tenant_id = scope AND organization_id = target;
    ELSIF kind = 'member' THEN
        DELETE FROM public.collection_grants WHERE tenant_id = scope AND user_id = target;
    END IF;
    PERFORM public.purge_index_resources(kind, scope, target);
END $$;
