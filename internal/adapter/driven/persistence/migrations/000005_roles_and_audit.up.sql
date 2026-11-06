-- Roles are stored bare. The scoped forms tenant:owner and org:owner exist only
-- in the API and the interface; the column already names the scope.
ALTER TABLE users ADD COLUMN tenant_role text NOT NULL DEFAULT 'member'
    CONSTRAINT users_tenant_role_check CHECK (tenant_role IN ('owner', 'member'));

ALTER TABLE organization_memberships ADD COLUMN role text NOT NULL DEFAULT 'member'
    CONSTRAINT organization_memberships_role_check CHECK (role IN ('owner', 'admin', 'member'));

-- Existing accounts stay members. Nobody is promoted silently: the first tenant
-- owner comes from the provisioning API or the CLI, and until one exists the
-- tenant console has no reachable route.
CREATE INDEX users_tenant_id_tenant_role_idx ON users (tenant_id, tenant_role);

-- The control plane still supplies organization identifiers. The default only
-- serves the tenant console, which has no identifier to supply.
ALTER TABLE organizations ALTER COLUMN id SET DEFAULT gen_random_uuid();

-- The audit trail is what makes the tenant role's data-minimization posture
-- verifiable rather than conventional: a tenant owner reaching organization
-- content has to create a membership first, and that write lands here.
CREATE TABLE tenancy_events (
    id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id     uuid NOT NULL REFERENCES tenants (id),
    actor_user_id uuid NOT NULL,
    action        text NOT NULL,
    subject_type  text NOT NULL,
    subject_id    text NOT NULL,
    occurred_at   timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT tenancy_events_tenant_actor_fkey
        FOREIGN KEY (tenant_id, actor_user_id) REFERENCES users (tenant_id, id)
);

CREATE INDEX tenancy_events_tenant_occurred_at_idx ON tenancy_events (tenant_id, occurred_at DESC, id);

ALTER TABLE tenancy_events ENABLE ROW LEVEL SECURITY;
ALTER TABLE tenancy_events FORCE ROW LEVEL SECURITY;

CREATE POLICY tenancy_events_tenant_policy ON tenancy_events
    USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);

REVOKE ALL ON tenancy_events FROM PUBLIC;

-- Append-only at the grant level: no UPDATE and no DELETE for either role.
GRANT SELECT, INSERT ON tenancy_events TO go_saas_app;
GRANT SELECT ON tenancy_events TO go_saas_provisioner;

-- The tenant console runs in the data plane, so go_saas_app stops being
-- read-only on tenancy state. Row security on tenant_id, the service-layer
-- permission check, and the absence of any DELETE grant are what remain.
GRANT INSERT, UPDATE ON organizations, organization_memberships TO go_saas_app;
