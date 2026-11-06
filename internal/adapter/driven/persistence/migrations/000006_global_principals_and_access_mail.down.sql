-- This rollback invalidates every new-format browser session and discards the
-- platform audit and access-email delivery history. Identity links are copied
-- back to every tenant account currently attached to their principal.

-- The migration owner must see every tenant account while reconstructing the
-- tenant-scoped identity table. The FORCE boundary is restored below.
ALTER TABLE users NO FORCE ROW LEVEL SECURITY;

DROP FUNCTION resolve_active_principal_account(uuid, uuid);
DROP FUNCTION list_active_principal_tenants(uuid);
DROP FUNCTION attach_principal_accounts(uuid, text);
DROP FUNCTION delete_orphan_principals(timestamptz);

DROP TABLE access_email_outbox;
DROP TABLE platform_events;
ALTER TABLE tenants ALTER COLUMN id DROP DEFAULT;
DROP TABLE session_handoffs;
DROP TABLE auth_requests;
DROP TABLE sessions;

CREATE TABLE external_identities_tenant (
    id            uuid DEFAULT gen_random_uuid(),
    principal_id  uuid NOT NULL,
    tenant_id     uuid NOT NULL,
    user_id       uuid NOT NULL,
    issuer        text NOT NULL,
    subject       text NOT NULL,
    created_at    timestamptz NOT NULL DEFAULT now(),
    last_login_at timestamptz,
    CONSTRAINT external_identities_pkey PRIMARY KEY (id),
    CONSTRAINT external_identities_tenant_user_fkey
        FOREIGN KEY (tenant_id, user_id) REFERENCES users (tenant_id, id) ON DELETE CASCADE,
    CONSTRAINT external_identities_tenant_issuer_subject_key
        UNIQUE (tenant_id, issuer, subject)
);
INSERT INTO external_identities_tenant
    (principal_id, tenant_id, user_id, issuer, subject, created_at, last_login_at)
SELECT i.principal_id, u.tenant_id, u.id, i.issuer, i.subject, i.created_at, i.last_login_at
FROM external_identities i
JOIN users u ON u.principal_id = i.principal_id;

DROP TABLE external_identities;
ALTER TABLE external_identities_tenant DROP COLUMN principal_id;
ALTER TABLE external_identities_tenant RENAME TO external_identities;
CREATE INDEX external_identities_tenant_user_idx ON external_identities (tenant_id, user_id);

CREATE TABLE sessions (
    id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id     uuid NOT NULL,
    token_hash  bytea NOT NULL UNIQUE,
    created_at  timestamptz NOT NULL DEFAULT now(),
    expires_at  timestamptz NOT NULL,
    provider_id text NOT NULL,
    tenant_id   uuid NOT NULL,
    CONSTRAINT sessions_tenant_user_fkey
        FOREIGN KEY (tenant_id, user_id) REFERENCES users (tenant_id, id) ON DELETE CASCADE
);
CREATE INDEX sessions_tenant_user_idx ON sessions (tenant_id, user_id);
CREATE INDEX sessions_tenant_expires_at_idx ON sessions (tenant_id, expires_at);

CREATE TABLE auth_requests (
    id                   uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    start_token_hash     bytea NOT NULL UNIQUE,
    nonce                text,
    code_verifier        text,
    created_at           timestamptz NOT NULL DEFAULT now(),
    expires_at           timestamptz NOT NULL,
    provider_id          text NOT NULL,
    tenant_binding_hash  bytea NOT NULL,
    tenant_id            uuid NOT NULL REFERENCES tenants (id),
    tenant_hostname      text NOT NULL,
    state_hash           bytea UNIQUE,
    central_binding_hash bytea,
    continued_at         timestamptz
);
CREATE INDEX auth_requests_tenant_expires_at_idx ON auth_requests (tenant_id, expires_at);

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

ALTER TABLE users DROP COLUMN principal_id;
DROP TABLE principals;

ALTER TABLE external_identities ENABLE ROW LEVEL SECURITY;
ALTER TABLE external_identities FORCE ROW LEVEL SECURITY;
ALTER TABLE sessions ENABLE ROW LEVEL SECURITY;
ALTER TABLE sessions FORCE ROW LEVEL SECURITY;
ALTER TABLE auth_requests ENABLE ROW LEVEL SECURITY;
ALTER TABLE auth_requests FORCE ROW LEVEL SECURITY;
ALTER TABLE session_handoffs ENABLE ROW LEVEL SECURITY;
ALTER TABLE session_handoffs FORCE ROW LEVEL SECURITY;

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

GRANT SELECT, INSERT, UPDATE ON external_identities TO go_saas_app;
GRANT SELECT, INSERT, UPDATE, DELETE ON sessions, auth_requests, session_handoffs TO go_saas_app;
REVOKE SELECT, INSERT, UPDATE ON tenants, tenant_domains FROM go_saas_app;

ALTER TABLE users FORCE ROW LEVEL SECURITY;
