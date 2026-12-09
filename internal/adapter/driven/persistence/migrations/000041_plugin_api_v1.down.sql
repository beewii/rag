-- Plugin roles and their own schemas stay: they hold plugin data the host
-- cannot rebuild.
DROP VIEW plugin_api_v1.platform_domains;
DROP VIEW plugin_api_v1.platform_tenants;
DROP VIEW plugin_api_v1.team_memberships;
DROP VIEW plugin_api_v1.teams;
DROP VIEW plugin_api_v1.memberships;
DROP VIEW plugin_api_v1.members;
DROP VIEW plugin_api_v1.organizations;
DROP VIEW plugin_api_v1.domains;
DROP VIEW plugin_api_v1.tenants;
DROP SCHEMA plugin_api_v1;
REVOKE EXECUTE ON FUNCTION plugin_activated_tenants() FROM rag_plugin;
DROP POLICY team_memberships_plugin_api_select_policy ON team_memberships;
DROP POLICY teams_plugin_api_select_policy ON teams;
DROP POLICY organization_memberships_plugin_api_select_policy ON organization_memberships;
DROP POLICY organizations_plugin_api_select_policy ON organizations;
