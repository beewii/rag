-- DEVELOPMENT ONLY. This script sets well-known passwords that are published in
-- this repository, and it resets them on every run. Never run it against a
-- shared or production cluster: create runtime roles there yourself before
-- applying migrations 000004, 000011 and 000041. See the deployment section of README.md.
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'rag_app') THEN
        CREATE ROLE rag_app LOGIN PASSWORD 'rag_app' NOBYPASSRLS;
    ELSE
        ALTER ROLE rag_app LOGIN PASSWORD 'rag_app' NOBYPASSRLS;
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'rag_provisioner') THEN
        CREATE ROLE rag_provisioner LOGIN PASSWORD 'rag_provisioner' NOBYPASSRLS;
    ELSE
        ALTER ROLE rag_provisioner LOGIN PASSWORD 'rag_provisioner' NOBYPASSRLS;
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'rag_webhook') THEN
        CREATE ROLE rag_webhook LOGIN PASSWORD 'rag_webhook' NOBYPASSRLS;
    ELSE
        ALTER ROLE rag_webhook LOGIN PASSWORD 'rag_webhook' NOBYPASSRLS;
    END IF;
    -- Plugin groups: each plugin logs in as its own member role, which
    -- ensure-plugin-role.dev.sql creates. Migration 000041 checks them.
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'rag_plugin') THEN
        CREATE ROLE rag_plugin NOLOGIN NOSUPERUSER NOBYPASSRLS;
    ELSE
        ALTER ROLE rag_plugin NOLOGIN NOSUPERUSER NOBYPASSRLS;
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'rag_plugin_platform') THEN
        CREATE ROLE rag_plugin_platform NOLOGIN NOSUPERUSER NOBYPASSRLS;
    ELSE
        ALTER ROLE rag_plugin_platform NOLOGIN NOSUPERUSER NOBYPASSRLS;
    END IF;
    ALTER ROLE rag NOBYPASSRLS;
END $$;

-- The owner purges index tables that rag_app owns. Migration 000021 checks
-- this membership; it grants rag_app nothing.
GRANT rag_app TO rag WITH INHERIT TRUE, SET FALSE;

SELECT format('GRANT CONNECT ON DATABASE %I TO rag_app, rag_provisioner, rag_webhook, rag_plugin, rag_plugin_platform', current_database()) \gexec
GRANT USAGE ON SCHEMA public TO rag_app, rag_provisioner, rag_webhook;
