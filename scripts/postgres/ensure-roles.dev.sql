-- DEVELOPMENT ONLY. This script sets well-known passwords that are published in
-- this repository, and it resets them on every run. Never run it against a
-- shared or production cluster: create runtime roles there yourself before
-- applying migrations 000004 and 000011. See the deployment section of README.md.
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'corpus_app') THEN
        CREATE ROLE corpus_app LOGIN PASSWORD 'corpus_app' NOBYPASSRLS;
    ELSE
        ALTER ROLE corpus_app LOGIN PASSWORD 'corpus_app' NOBYPASSRLS;
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'corpus_provisioner') THEN
        CREATE ROLE corpus_provisioner LOGIN PASSWORD 'corpus_provisioner' NOBYPASSRLS;
    ELSE
        ALTER ROLE corpus_provisioner LOGIN PASSWORD 'corpus_provisioner' NOBYPASSRLS;
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'corpus_webhook') THEN
        CREATE ROLE corpus_webhook LOGIN PASSWORD 'corpus_webhook' NOBYPASSRLS;
    ELSE
        ALTER ROLE corpus_webhook LOGIN PASSWORD 'corpus_webhook' NOBYPASSRLS;
    END IF;
    ALTER ROLE corpus NOBYPASSRLS;
END $$;

SELECT format('GRANT CONNECT ON DATABASE %I TO corpus_app, corpus_provisioner, corpus_webhook', current_database()) \gexec
GRANT USAGE ON SCHEMA public TO corpus_app, corpus_provisioner, corpus_webhook;
