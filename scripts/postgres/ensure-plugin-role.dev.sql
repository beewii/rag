-- DEVELOPMENT ONLY. Creates the login role rag_plugin_<name> of one plugin,
-- with the role name as a well-known password, in the group of its scope,
-- and the schema plugin_<name> it owns and migrates. Run again, it resets the
-- password and keeps the schema and its data. Never run it against a shared
-- or production cluster. make roles runs it for every plugin of PLUGINS:
--   psql -v plugin=example -v scope=tenant -f ensure-plugin-role.dev.sql
-- with scope tenant (group rag_plugin) or platform (rag_plugin_platform).
SELECT set_config('rag_dev.plugin', :'plugin', false) AS rag_dev_plugin, set_config('rag_dev.scope', :'scope', false) AS rag_dev_scope \gset

DO $$
DECLARE
    plugin text := current_setting('rag_dev.plugin');
    scope text := current_setting('rag_dev.scope');
    login text := 'rag_plugin_' || current_setting('rag_dev.plugin');
    own_schema text := 'plugin_' || current_setting('rag_dev.plugin');
    plugin_group text;
    owner_name text;
BEGIN
    -- The role name must stay within the 63 bytes of an identifier, and
    -- rag_plugin_platform is a group.
    IF plugin !~ '^[a-z](-?[a-z0-9])*$' OR octet_length(login) > 63 OR plugin = 'platform' THEN
        RAISE EXCEPTION 'plugin name % cannot have a database role: at most 52 characters, not platform', plugin;
    END IF;
    CASE scope
        WHEN 'tenant' THEN plugin_group := 'rag_plugin';
        WHEN 'platform' THEN plugin_group := 'rag_plugin_platform';
        ELSE RAISE EXCEPTION 'scope % is neither tenant nor platform', scope;
    END CASE;
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = login) THEN
        EXECUTE format('CREATE ROLE %I LOGIN PASSWORD %L NOSUPERUSER NOBYPASSRLS NOCREATEDB NOCREATEROLE', login, login);
    ELSE
        EXECUTE format('ALTER ROLE %I LOGIN PASSWORD %L NOSUPERUSER NOBYPASSRLS NOCREATEDB NOCREATEROLE', login, login);
    END IF;
    IF EXISTS (
        SELECT 1 FROM pg_auth_members m
        JOIN pg_roles r ON r.oid = m.roleid
        WHERE m.member = (SELECT oid FROM pg_roles WHERE rolname = login) AND r.rolname <> plugin_group
    ) THEN
        RAISE EXCEPTION 'role % belongs to another role than %', login, plugin_group;
    END IF;
    IF NOT pg_has_role(login, plugin_group, 'MEMBER') THEN
        EXECUTE format('GRANT %I TO %I', plugin_group, login);
    END IF;
    SELECT pg_get_userbyid(nspowner) INTO owner_name FROM pg_namespace WHERE nspname = own_schema;
    IF owner_name IS NULL THEN
        EXECUTE format('CREATE SCHEMA %I AUTHORIZATION %I', own_schema, login);
    ELSIF owner_name <> login THEN
        RAISE EXCEPTION 'schema % belongs to %, not %', own_schema, owner_name, login;
    END IF;
END $$;
