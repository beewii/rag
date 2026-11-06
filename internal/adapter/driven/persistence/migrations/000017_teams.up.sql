-- Flat teams inside one organization. Team UUIDs are instance-unique so a key
-- can never move to another tenant or organization. Team facts use the keyed
-- product publication path; parents' purges remove these rows by cascade.
CREATE TABLE teams (
    id              uuid NOT NULL DEFAULT gen_random_uuid(),
    tenant_id       uuid NOT NULL,
    organization_id uuid NOT NULL,
    slug            text NOT NULL,
    name            text NOT NULL,
    disabled_at     timestamptz,
    created_at      timestamptz NOT NULL DEFAULT now(),
    updated_at      timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (id),
    UNIQUE (tenant_id, organization_id, id),
    UNIQUE (tenant_id, organization_id, slug),
    FOREIGN KEY (tenant_id, organization_id) REFERENCES organizations (tenant_id, id) ON DELETE CASCADE
);

-- A team membership needs the member's organization membership in the same
-- organization. Removing that membership removes the member from its teams.
CREATE TABLE team_memberships (
    tenant_id       uuid NOT NULL,
    organization_id uuid NOT NULL,
    team_id         uuid NOT NULL,
    user_id         uuid NOT NULL,
    disabled_at     timestamptz,
    created_at      timestamptz NOT NULL DEFAULT now(),
    updated_at      timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, organization_id, team_id, user_id),
    FOREIGN KEY (tenant_id, organization_id, team_id) REFERENCES teams (tenant_id, organization_id, id) ON DELETE CASCADE,
    FOREIGN KEY (tenant_id, organization_id, user_id)
        REFERENCES organization_memberships (tenant_id, organization_id, user_id) ON DELETE CASCADE
);
CREATE INDEX team_memberships_tenant_member_idx ON team_memberships (tenant_id, organization_id, user_id);

ALTER TABLE teams ENABLE ROW LEVEL SECURITY;
ALTER TABLE teams FORCE ROW LEVEL SECURITY;
ALTER TABLE team_memberships ENABLE ROW LEVEL SECURITY;
ALTER TABLE team_memberships FORCE ROW LEVEL SECURITY;
CREATE POLICY teams_tenant_policy ON teams
    USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);
CREATE POLICY team_memberships_tenant_policy ON team_memberships
    USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);

REVOKE ALL ON teams, team_memberships FROM PUBLIC;
GRANT SELECT, INSERT, UPDATE, DELETE ON teams, team_memberships TO go_saas_app, go_saas_provisioner;

-- Pending deletion of the tenant, organization or member freezes team rows.
-- Owner-run lifecycle functions and cascades bypass this guard.
CREATE FUNCTION protect_deleted_team_resource() RETURNS trigger
LANGUAGE plpgsql SET search_path=pg_catalog AS $$
DECLARE item record;
BEGIN
    IF TG_OP='DELETE' THEN item:=OLD; ELSE item:=NEW; END IF;
    IF current_user <> 'go_saas' THEN
        PERFORM public.require_live_resource('organization',item.tenant_id,item.organization_id);
        IF TG_TABLE_NAME='team_memberships' THEN
            PERFORM public.require_live_resource('member',item.tenant_id,item.user_id);
        END IF;
    END IF;
    RETURN item;
END $$;
REVOKE ALL ON FUNCTION protect_deleted_team_resource() FROM PUBLIC;
CREATE TRIGGER protect_deleted_resource BEFORE INSERT OR UPDATE OR DELETE ON teams FOR EACH ROW EXECUTE FUNCTION protect_deleted_team_resource();
CREATE TRIGGER protect_deleted_resource BEFORE INSERT OR UPDATE OR DELETE ON team_memberships FOR EACH ROW EXECUTE FUNCTION protect_deleted_team_resource();
