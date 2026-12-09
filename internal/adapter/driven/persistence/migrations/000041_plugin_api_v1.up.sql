-- The read contract of plugins: views of the core in schema plugin_api_v1,
-- whose columns are frozen; an incompatible change goes to plugin_api_v2.
-- Each plugin logs in as its own role rag_plugin_<name>, a member of
-- rag_plugin (tenant plugins) or rag_plugin_platform (platform plugins), and
-- owns its schema plugin_<name>; the operator creates them. No view exposes
-- an email, display name, locale or contact, nor a source, document,
-- collection or index table.
DO $$
BEGIN
    IF EXISTS (
        SELECT 1 FROM (VALUES ('rag_plugin'), ('rag_plugin_platform')) AS required(name)
        LEFT JOIN pg_roles r ON r.rolname = required.name
        WHERE r.oid IS NULL OR r.rolcanlogin OR r.rolsuper OR r.rolbypassrls
    ) THEN
        RAISE EXCEPTION 'roles rag_plugin and rag_plugin_platform must exist as NOLOGIN NOSUPERUSER NOBYPASSRLS before migration 000041';
    END IF;
END $$;

CREATE SCHEMA plugin_api_v1;
REVOKE ALL ON SCHEMA plugin_api_v1 FROM PUBLIC;
GRANT USAGE ON SCHEMA plugin_api_v1 TO rag_plugin, rag_plugin_platform;

-- A view calls its functions with the rights of its reader: tenant plugins
-- run the one that lists the tenants they serve, which tells them no more
-- than the tenants view.
GRANT EXECUTE ON FUNCTION plugin_activated_tenants() TO rag_plugin;

-- The views run with the rights of their owner, rag, under the forced RLS of
-- the core tables. These policies let it read, outside any tenant context,
-- the rows of the tenants plugin_activated_tenants() returns: nothing unless
-- the session role is a plugin role, so no host session reads more. users
-- already has an unscoped owner policy.
CREATE POLICY organizations_plugin_api_select_policy ON organizations
    FOR SELECT TO rag
    USING (tenant_id IN (SELECT public.plugin_activated_tenants()));
CREATE POLICY organization_memberships_plugin_api_select_policy ON organization_memberships
    FOR SELECT TO rag
    USING (tenant_id IN (SELECT public.plugin_activated_tenants()));
CREATE POLICY teams_plugin_api_select_policy ON teams
    FOR SELECT TO rag
    USING (tenant_id IN (SELECT public.plugin_activated_tenants()));
CREATE POLICY team_memberships_plugin_api_select_policy ON team_memberships
    FOR SELECT TO rag
    USING (tenant_id IN (SELECT public.plugin_activated_tenants()));

-- Tenant views: the rows of the tenants that enabled the plugin of the
-- session role and are offered it. security_barrier evaluates that filter
-- before any condition of the plugin's query.
CREATE VIEW plugin_api_v1.tenants WITH (security_barrier) AS
    SELECT t.id, t.slug, t.name,
        CASE WHEN t.deleted_at IS NOT NULL THEN 'deleted' WHEN t.disabled_at IS NULL THEN 'active' ELSE 'suspended' END AS status
    FROM public.tenants t
    WHERE t.id IN (SELECT public.plugin_activated_tenants());

CREATE VIEW plugin_api_v1.domains WITH (security_barrier) AS
    SELECT d.tenant_id, d.hostname,
        CASE WHEN d.disabled_at IS NULL THEN 'active' ELSE 'suspended' END AS status
    FROM public.tenant_domains d
    WHERE d.tenant_id IN (SELECT public.plugin_activated_tenants());

CREATE VIEW plugin_api_v1.organizations WITH (security_barrier) AS
    SELECT o.tenant_id, o.id, o.slug, o.name,
        CASE WHEN o.deleted_at IS NOT NULL THEN 'deleted' WHEN o.disabled_at IS NULL THEN 'active' ELSE 'suspended' END AS status
    FROM public.organizations o
    WHERE o.tenant_id IN (SELECT public.plugin_activated_tenants());

CREATE VIEW plugin_api_v1.members WITH (security_barrier) AS
    SELECT u.tenant_id, u.id, u.tenant_role AS role,
        CASE WHEN u.deleted_at IS NOT NULL THEN 'deleted' WHEN u.disabled_at IS NULL THEN 'active' ELSE 'suspended' END AS status
    FROM public.users u
    WHERE u.tenant_id IN (SELECT public.plugin_activated_tenants());

CREATE VIEW plugin_api_v1.memberships WITH (security_barrier) AS
    SELECT m.tenant_id, m.organization_id, m.user_id AS member_id, m.role,
        CASE WHEN m.disabled_at IS NULL THEN 'active' ELSE 'suspended' END AS status
    FROM public.organization_memberships m
    WHERE m.tenant_id IN (SELECT public.plugin_activated_tenants());

CREATE VIEW plugin_api_v1.teams WITH (security_barrier) AS
    SELECT t.tenant_id, t.organization_id, t.id, t.slug, t.name,
        CASE WHEN t.disabled_at IS NULL THEN 'active' ELSE 'suspended' END AS status
    FROM public.teams t
    WHERE t.tenant_id IN (SELECT public.plugin_activated_tenants());

CREATE VIEW plugin_api_v1.team_memberships WITH (security_barrier) AS
    SELECT m.tenant_id, m.organization_id, m.team_id, m.user_id AS member_id,
        CASE WHEN m.disabled_at IS NULL THEN 'active' ELSE 'suspended' END AS status
    FROM public.team_memberships m
    WHERE m.tenant_id IN (SELECT public.plugin_activated_tenants());

-- Platform views: every tenant, for platform plugins.
CREATE VIEW plugin_api_v1.platform_tenants WITH (security_barrier) AS
    SELECT t.id, t.slug, t.name,
        CASE WHEN t.deleted_at IS NOT NULL THEN 'deleted' WHEN t.disabled_at IS NULL THEN 'active' ELSE 'suspended' END AS status
    FROM public.tenants t;

CREATE VIEW plugin_api_v1.platform_domains WITH (security_barrier) AS
    SELECT d.tenant_id, d.hostname,
        CASE WHEN d.disabled_at IS NULL THEN 'active' ELSE 'suspended' END AS status
    FROM public.tenant_domains d;

REVOKE ALL ON ALL TABLES IN SCHEMA plugin_api_v1 FROM PUBLIC;
GRANT SELECT ON plugin_api_v1.tenants, plugin_api_v1.domains, plugin_api_v1.organizations,
    plugin_api_v1.members, plugin_api_v1.memberships, plugin_api_v1.teams,
    plugin_api_v1.team_memberships TO rag_plugin;
GRANT SELECT ON plugin_api_v1.platform_tenants, plugin_api_v1.platform_domains TO rag_plugin_platform;
