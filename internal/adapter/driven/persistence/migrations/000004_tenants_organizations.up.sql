DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'go_saas') OR
       NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'go_saas_app') OR
       NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'go_saas_provisioner') THEN
        RAISE EXCEPTION 'roles go_saas, go_saas_app, and go_saas_provisioner must exist before migration 000004';
    END IF;
END $$;

CREATE TABLE tenants (
    id          uuid PRIMARY KEY,
    slug        text NOT NULL UNIQUE,
    name        text NOT NULL,
    disabled_at timestamptz,
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE tenant_domains (
    hostname    text PRIMARY KEY,
    tenant_id   uuid NOT NULL REFERENCES tenants (id),
    disabled_at timestamptz,
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX tenant_domains_tenant_id_idx ON tenant_domains (tenant_id);

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM users) THEN
        INSERT INTO tenants (id, slug, name)
        VALUES ('00000000-0000-0000-0000-000000000001', 'legacy', 'Legacy tenant');
    END IF;
END $$;

ALTER TABLE users ADD COLUMN tenant_id uuid;
UPDATE users SET tenant_id = '00000000-0000-0000-0000-000000000001' WHERE tenant_id IS NULL;
ALTER TABLE users ALTER COLUMN tenant_id SET NOT NULL;
ALTER TABLE users ADD CONSTRAINT users_tenant_id_fkey FOREIGN KEY (tenant_id) REFERENCES tenants (id);
ALTER TABLE users DROP CONSTRAINT users_email_key;
ALTER TABLE users ADD CONSTRAINT users_tenant_id_id_key UNIQUE (tenant_id, id);
ALTER TABLE users ADD CONSTRAINT users_tenant_id_email_key UNIQUE (tenant_id, email);
CREATE INDEX users_tenant_id_disabled_at_idx ON users (tenant_id, disabled_at);

CREATE TABLE organizations (
    id          uuid NOT NULL,
    tenant_id   uuid NOT NULL REFERENCES tenants (id),
    slug        text NOT NULL,
    name        text NOT NULL,
    disabled_at timestamptz,
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (id),
    UNIQUE (tenant_id, id),
    UNIQUE (tenant_id, slug)
);

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM users) THEN
        INSERT INTO organizations (id, tenant_id, slug, name)
        VALUES (
            '00000000-0000-0000-0000-000000000002',
            '00000000-0000-0000-0000-000000000001',
            'legacy',
            'Legacy organization'
        );
    END IF;
END $$;

ALTER TABLE external_identities ADD COLUMN tenant_id uuid;
UPDATE external_identities i SET tenant_id = u.tenant_id FROM users u WHERE u.id = i.user_id;
ALTER TABLE external_identities ALTER COLUMN tenant_id SET NOT NULL;
ALTER TABLE external_identities DROP CONSTRAINT external_identities_user_id_fkey;
ALTER TABLE external_identities DROP CONSTRAINT external_identities_issuer_subject_key;
ALTER TABLE external_identities ADD CONSTRAINT external_identities_tenant_user_fkey
    FOREIGN KEY (tenant_id, user_id) REFERENCES users (tenant_id, id) ON DELETE CASCADE;
ALTER TABLE external_identities ADD CONSTRAINT external_identities_tenant_issuer_subject_key
    UNIQUE (tenant_id, issuer, subject);
DROP INDEX external_identities_user_id_idx;
CREATE INDEX external_identities_tenant_user_idx ON external_identities (tenant_id, user_id);

ALTER TABLE sessions ADD COLUMN tenant_id uuid;
UPDATE sessions s SET tenant_id = u.tenant_id FROM users u WHERE u.id = s.user_id;
ALTER TABLE sessions ALTER COLUMN tenant_id SET NOT NULL;
ALTER TABLE sessions DROP CONSTRAINT sessions_user_id_fkey;
ALTER TABLE sessions ADD CONSTRAINT sessions_tenant_user_fkey
    FOREIGN KEY (tenant_id, user_id) REFERENCES users (tenant_id, id) ON DELETE CASCADE;
DROP INDEX sessions_user_id_idx;
DROP INDEX sessions_expires_at_idx;
CREATE INDEX sessions_tenant_user_idx ON sessions (tenant_id, user_id);
CREATE INDEX sessions_tenant_expires_at_idx ON sessions (tenant_id, expires_at);

DELETE FROM auth_requests;
-- Renaming a column does not rename its constraint. Free the
-- auth_requests_state_hash_key name before the new state_hash column claims an
-- implicit unique constraint, otherwise PostgreSQL silently disambiguates the
-- new one to auth_requests_state_hash_key1.
ALTER TABLE auth_requests RENAME COLUMN state_hash TO start_token_hash;
ALTER TABLE auth_requests RENAME CONSTRAINT auth_requests_state_hash_key TO auth_requests_start_token_hash_key;
ALTER TABLE auth_requests RENAME COLUMN browser_binding_hash TO tenant_binding_hash;
ALTER TABLE auth_requests ADD COLUMN tenant_id uuid NOT NULL REFERENCES tenants (id);
ALTER TABLE auth_requests ADD COLUMN tenant_hostname text NOT NULL;
ALTER TABLE auth_requests ADD COLUMN state_hash bytea UNIQUE;
ALTER TABLE auth_requests ADD COLUMN central_binding_hash bytea;
ALTER TABLE auth_requests ADD COLUMN continued_at timestamptz;
ALTER TABLE auth_requests ALTER COLUMN nonce DROP NOT NULL;
ALTER TABLE auth_requests ALTER COLUMN code_verifier DROP NOT NULL;
DROP INDEX auth_requests_expires_at_idx;
CREATE INDEX auth_requests_tenant_expires_at_idx ON auth_requests (tenant_id, expires_at);

CREATE TABLE organization_memberships (
    tenant_id      uuid NOT NULL,
    organization_id uuid NOT NULL,
    user_id        uuid NOT NULL,
    disabled_at    timestamptz,
    created_at     timestamptz NOT NULL DEFAULT now(),
    updated_at     timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, organization_id, user_id),
    FOREIGN KEY (tenant_id, organization_id) REFERENCES organizations (tenant_id, id),
    FOREIGN KEY (tenant_id, user_id) REFERENCES users (tenant_id, id) ON DELETE CASCADE
);
CREATE INDEX organization_memberships_tenant_user_idx
    ON organization_memberships (tenant_id, user_id, disabled_at, organization_id);

INSERT INTO organization_memberships (tenant_id, organization_id, user_id)
SELECT
    '00000000-0000-0000-0000-000000000001',
    '00000000-0000-0000-0000-000000000002',
    id
FROM users;

CREATE TABLE session_handoffs (
    id                  uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id           uuid NOT NULL REFERENCES tenants (id),
    tenant_hostname     text NOT NULL,
    user_id             uuid NOT NULL,
    provider_id         text NOT NULL,
    token_hash          bytea NOT NULL UNIQUE,
    tenant_binding_hash bytea NOT NULL,
    expires_at          timestamptz NOT NULL,
    created_at          timestamptz NOT NULL DEFAULT now(),
    FOREIGN KEY (tenant_id, user_id) REFERENCES users (tenant_id, id) ON DELETE CASCADE
);
CREATE INDEX session_handoffs_tenant_expires_at_idx ON session_handoffs (tenant_id, expires_at);

CREATE OR REPLACE FUNCTION resolve_active_tenant_by_hostname(requested_hostname text)
RETURNS TABLE (id uuid, slug text, name text)
LANGUAGE sql
SECURITY DEFINER
STABLE
SET search_path = pg_catalog
AS $$
    SELECT t.id, t.slug, t.name
    FROM public.tenant_domains d
    JOIN public.tenants t ON t.id = d.tenant_id
    WHERE d.hostname = requested_hostname
      AND d.disabled_at IS NULL
      AND t.disabled_at IS NULL
$$;
ALTER FUNCTION resolve_active_tenant_by_hostname(text) OWNER TO go_saas;
REVOKE ALL ON FUNCTION resolve_active_tenant_by_hostname(text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION resolve_active_tenant_by_hostname(text) TO go_saas_app;

ALTER TABLE organizations ENABLE ROW LEVEL SECURITY;
ALTER TABLE organizations FORCE ROW LEVEL SECURITY;
ALTER TABLE organization_memberships ENABLE ROW LEVEL SECURITY;
ALTER TABLE organization_memberships FORCE ROW LEVEL SECURITY;
ALTER TABLE users ENABLE ROW LEVEL SECURITY;
ALTER TABLE users FORCE ROW LEVEL SECURITY;
ALTER TABLE external_identities ENABLE ROW LEVEL SECURITY;
ALTER TABLE external_identities FORCE ROW LEVEL SECURITY;
ALTER TABLE sessions ENABLE ROW LEVEL SECURITY;
ALTER TABLE sessions FORCE ROW LEVEL SECURITY;
ALTER TABLE auth_requests ENABLE ROW LEVEL SECURITY;
ALTER TABLE auth_requests FORCE ROW LEVEL SECURITY;
ALTER TABLE session_handoffs ENABLE ROW LEVEL SECURITY;
ALTER TABLE session_handoffs FORCE ROW LEVEL SECURITY;

CREATE POLICY organizations_tenant_policy ON organizations
    USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);
CREATE POLICY organization_memberships_tenant_policy ON organization_memberships
    USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);
CREATE POLICY users_tenant_policy ON users
    USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);
CREATE POLICY external_identities_tenant_policy ON external_identities
    USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);
CREATE POLICY sessions_tenant_policy ON sessions
    USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);
CREATE POLICY auth_requests_tenant_policy ON auth_requests
    USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);
CREATE POLICY session_handoffs_tenant_policy ON session_handoffs
    USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);

REVOKE ALL ON tenants, tenant_domains, organizations, organization_memberships,
    users, external_identities, sessions, auth_requests, session_handoffs FROM PUBLIC;

GRANT SELECT ON organizations, organization_memberships TO go_saas_app;
GRANT SELECT, INSERT, UPDATE ON users, external_identities TO go_saas_app;
GRANT SELECT, INSERT, UPDATE, DELETE ON sessions, auth_requests, session_handoffs TO go_saas_app;

GRANT SELECT, INSERT, UPDATE ON tenants, tenant_domains TO go_saas_provisioner;
GRANT SELECT, INSERT, UPDATE ON organizations, organization_memberships, users TO go_saas_provisioner;
