-- DEVELOPMENT ONLY. This script sets well-known passwords that are published in
-- this repository, and it resets them on every run. Never run it against a
-- shared or production cluster: create runtime roles there yourself before
-- applying migrations 000004 and 000011. See the deployment section of README.md.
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
    ALTER ROLE rag NOBYPASSRLS;
END $$;

-- The owner purges index tables that rag_app owns. Migration 000021 checks
-- this membership; it grants rag_app nothing.
GRANT rag_app TO rag WITH INHERIT TRUE, SET FALSE;

SELECT format('GRANT CONNECT ON DATABASE %I TO rag_app, rag_provisioner, rag_webhook', current_database()) \gexec
GRANT USAGE ON SCHEMA public TO rag_app, rag_provisioner, rag_webhook;
