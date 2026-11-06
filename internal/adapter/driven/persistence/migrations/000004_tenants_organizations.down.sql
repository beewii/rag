-- The migration owner is deliberately NOBYPASSRLS. Temporarily let the table
-- owner inspect all rows while this transaction proves that collapse is safe.
-- A refused migration rolls these changes back together with the exception.
ALTER TABLE organizations NO FORCE ROW LEVEL SECURITY;
ALTER TABLE organization_memberships NO FORCE ROW LEVEL SECURITY;
ALTER TABLE users NO FORCE ROW LEVEL SECURITY;
ALTER TABLE external_identities NO FORCE ROW LEVEL SECURITY;
ALTER TABLE sessions NO FORCE ROW LEVEL SECURITY;
ALTER TABLE auth_requests NO FORCE ROW LEVEL SECURITY;
ALTER TABLE session_handoffs NO FORCE ROW LEVEL SECURITY;

DO $$
DECLARE
    incompatible boolean;
BEGIN
    SELECT
        EXISTS (SELECT 1 FROM tenants WHERE id <> '00000000-0000-0000-0000-000000000001') OR
        EXISTS (SELECT 1 FROM tenant_domains) OR
        EXISTS (SELECT 1 FROM organizations WHERE id <> '00000000-0000-0000-0000-000000000002') OR
        EXISTS (
            SELECT 1 FROM organization_memberships
            WHERE tenant_id <> '00000000-0000-0000-0000-000000000001'
               OR organization_id <> '00000000-0000-0000-0000-000000000002'
        )
    INTO incompatible;
    IF incompatible THEN
        RAISE EXCEPTION 'migration 000004 cannot be rolled back after tenant provisioning; deploy a forward fix';
    END IF;
END $$;

DELETE FROM auth_requests;
DELETE FROM session_handoffs;

-- The data-plane roles are created outside the migration, so a rollback must
-- not fail when an operator has already dropped them.
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'go_saas_app') THEN
        REVOKE ALL ON tenants, tenant_domains, organizations, organization_memberships,
            users, external_identities, sessions, auth_requests, session_handoffs FROM go_saas_app;
        REVOKE EXECUTE ON FUNCTION resolve_active_tenant_by_hostname(text) FROM go_saas_app;
    END IF;
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'go_saas_provisioner') THEN
        REVOKE ALL ON tenants, tenant_domains, organizations, organization_memberships,
            users, external_identities, sessions, auth_requests, session_handoffs FROM go_saas_provisioner;
    END IF;
END $$;

DROP FUNCTION resolve_active_tenant_by_hostname(text);

ALTER TABLE organizations DISABLE ROW LEVEL SECURITY;
ALTER TABLE organization_memberships DISABLE ROW LEVEL SECURITY;
ALTER TABLE users DISABLE ROW LEVEL SECURITY;
ALTER TABLE external_identities DISABLE ROW LEVEL SECURITY;
ALTER TABLE sessions DISABLE ROW LEVEL SECURITY;
ALTER TABLE auth_requests DISABLE ROW LEVEL SECURITY;
ALTER TABLE session_handoffs DISABLE ROW LEVEL SECURITY;

DROP POLICY users_tenant_policy ON users;
DROP POLICY external_identities_tenant_policy ON external_identities;
DROP POLICY sessions_tenant_policy ON sessions;
DROP POLICY auth_requests_tenant_policy ON auth_requests;

DROP TABLE session_handoffs;
DROP TABLE organization_memberships;
DROP TABLE organizations;
DROP TABLE tenant_domains;

ALTER TABLE auth_requests DROP CONSTRAINT auth_requests_tenant_id_fkey;
DROP INDEX auth_requests_tenant_expires_at_idx;
ALTER TABLE auth_requests DROP COLUMN continued_at;
ALTER TABLE auth_requests DROP COLUMN central_binding_hash;
ALTER TABLE auth_requests DROP COLUMN state_hash;
ALTER TABLE auth_requests DROP COLUMN tenant_hostname;
ALTER TABLE auth_requests DROP COLUMN tenant_id;
ALTER TABLE auth_requests RENAME COLUMN start_token_hash TO state_hash;
ALTER TABLE auth_requests RENAME COLUMN tenant_binding_hash TO browser_binding_hash;
ALTER TABLE auth_requests RENAME CONSTRAINT auth_requests_start_token_hash_key TO auth_requests_state_hash_key;
ALTER TABLE auth_requests ALTER COLUMN nonce SET NOT NULL;
ALTER TABLE auth_requests ALTER COLUMN code_verifier SET NOT NULL;
CREATE INDEX auth_requests_expires_at_idx ON auth_requests (expires_at);

ALTER TABLE sessions DROP CONSTRAINT sessions_tenant_user_fkey;
DROP INDEX sessions_tenant_user_idx;
DROP INDEX sessions_tenant_expires_at_idx;
ALTER TABLE sessions DROP COLUMN tenant_id;
ALTER TABLE sessions ADD CONSTRAINT sessions_user_id_fkey FOREIGN KEY (user_id) REFERENCES users (id) ON DELETE CASCADE;
CREATE INDEX sessions_user_id_idx ON sessions (user_id);
CREATE INDEX sessions_expires_at_idx ON sessions (expires_at);

ALTER TABLE external_identities DROP CONSTRAINT external_identities_tenant_user_fkey;
ALTER TABLE external_identities DROP CONSTRAINT external_identities_tenant_issuer_subject_key;
DROP INDEX external_identities_tenant_user_idx;
ALTER TABLE external_identities DROP COLUMN tenant_id;
ALTER TABLE external_identities ADD CONSTRAINT external_identities_user_id_fkey FOREIGN KEY (user_id) REFERENCES users (id) ON DELETE CASCADE;
ALTER TABLE external_identities ADD CONSTRAINT external_identities_issuer_subject_key UNIQUE (issuer, subject);
CREATE INDEX external_identities_user_id_idx ON external_identities (user_id);

ALTER TABLE users DROP CONSTRAINT users_tenant_id_email_key;
ALTER TABLE users DROP CONSTRAINT users_tenant_id_id_key;
ALTER TABLE users DROP CONSTRAINT users_tenant_id_fkey;
DROP INDEX users_tenant_id_disabled_at_idx;
ALTER TABLE users DROP COLUMN tenant_id;
ALTER TABLE users ADD CONSTRAINT users_email_key UNIQUE (email);

DROP TABLE tenants;
