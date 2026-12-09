-- The roles each declared plugin permission is granted to, for the whole
-- instance. The host seeds the default roles of a manifest when the plugin
-- starts and never removes a row: a grant outlives a manifest that stops
-- declaring it, and counts again only while the live plugin declares the
-- permission. A grant never opens a collection.
CREATE TABLE plugin_role_grants (
    plugin_name    text NOT NULL CHECK (plugin_name ~ '^[a-z][a-z0-9-]{0,62}$'),
    permission_key text NOT NULL CHECK (permission_key ~ '^[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*)*$' AND length(permission_key) <= 200),
    role           text NOT NULL CHECK (role IN ('tenant:owner', 'tenant:member', 'organization:owner', 'organization:admin', 'organization:member', 'admin:platform')),
    created_at     timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (plugin_name, permission_key, role)
);

REVOKE ALL ON plugin_role_grants FROM PUBLIC;
-- No UPDATE or DELETE: the application only adds grants.
GRANT SELECT, INSERT ON plugin_role_grants TO rag_app;
