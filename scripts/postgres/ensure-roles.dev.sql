-- DEVELOPMENT ONLY. This script sets well-known passwords that are published in
-- this repository, and it resets them on every run. Never run it against a
-- shared or production cluster: create runtime roles there yourself before
-- applying migrations 000004 and 000011. See the deployment section of README.md.
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'go_saas_app') THEN
        CREATE ROLE go_saas_app LOGIN PASSWORD 'go_saas_app' NOBYPASSRLS;
    ELSE
        ALTER ROLE go_saas_app LOGIN PASSWORD 'go_saas_app' NOBYPASSRLS;
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'go_saas_provisioner') THEN
        CREATE ROLE go_saas_provisioner LOGIN PASSWORD 'go_saas_provisioner' NOBYPASSRLS;
    ELSE
        ALTER ROLE go_saas_provisioner LOGIN PASSWORD 'go_saas_provisioner' NOBYPASSRLS;
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'go_saas_webhook') THEN
        CREATE ROLE go_saas_webhook LOGIN PASSWORD 'go_saas_webhook' NOBYPASSRLS;
    ELSE
        ALTER ROLE go_saas_webhook LOGIN PASSWORD 'go_saas_webhook' NOBYPASSRLS;
    END IF;
    ALTER ROLE go_saas NOBYPASSRLS;
END $$;

SELECT format('GRANT CONNECT ON DATABASE %I TO go_saas_app, go_saas_provisioner, go_saas_webhook', current_database()) \gexec
GRANT USAGE ON SCHEMA public TO go_saas_app, go_saas_provisioner, go_saas_webhook;
