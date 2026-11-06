-- Move provider identities and browser authentication state out of tenant
-- scope. Durable tenant accounts remain in users and keep their RLS policy.
-- Existing browser flows are deliberately invalidated because they cannot be
-- upgraded to hostname-bound global sessions safely.

-- The production migration owner is deliberately NOBYPASSRLS. Temporarily
-- let the table owner inspect all tenant rows while this transaction checks
-- and consolidates identities, then restore the user-table boundary below.
ALTER TABLE users NO FORCE ROW LEVEL SECURITY;
ALTER TABLE external_identities NO FORCE ROW LEVEL SECURITY;

DO $$
BEGIN
    IF EXISTS (
        SELECT 1
        FROM external_identities a
        JOIN users ua ON ua.tenant_id = a.tenant_id AND ua.id = a.user_id
        JOIN external_identities b ON b.issuer = a.issuer AND b.subject = a.subject
        JOIN users ub ON ub.tenant_id = b.tenant_id AND ub.id = b.user_id
        WHERE lower(btrim(ua.email)) <> lower(btrim(ub.email))
    ) THEN
        RAISE EXCEPTION 'migration 000006: one external identity is linked to contradictory normalized emails';
    END IF;
END $$;

CREATE TABLE principals (
    id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    email         text NOT NULL UNIQUE,
    platform_role text,
    created_at    timestamptz NOT NULL DEFAULT now(),
    updated_at    timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT principals_platform_role_check
        CHECK (platform_role IS NULL OR platform_role = 'admin:platform')
);

INSERT INTO principals (email, created_at, updated_at)
SELECT lower(btrim(u.email)), min(u.created_at), max(u.updated_at)
FROM users u
WHERE EXISTS (
    SELECT 1 FROM external_identities i
    WHERE i.tenant_id = u.tenant_id AND i.user_id = u.id
)
GROUP BY lower(btrim(u.email));

ALTER TABLE users ADD COLUMN principal_id uuid REFERENCES principals (id) ON DELETE SET NULL;
UPDATE users u
SET principal_id = p.id
FROM principals p
WHERE p.email = lower(btrim(u.email))
  AND EXISTS (
      SELECT 1 FROM external_identities i
      WHERE i.tenant_id = u.tenant_id AND i.user_id = u.id
  );
CREATE INDEX users_principal_id_idx ON users (principal_id) WHERE principal_id IS NOT NULL;

CREATE TABLE external_identities_global (
    id            uuid PRIMARY KEY,
    principal_id  uuid NOT NULL REFERENCES principals (id) ON DELETE CASCADE,
    issuer        text NOT NULL,
    subject       text NOT NULL,
    created_at    timestamptz NOT NULL,
    last_login_at timestamptz,
    UNIQUE (issuer, subject)
);

INSERT INTO external_identities_global (id, principal_id, issuer, subject, created_at, last_login_at)
SELECT
    min(i.id::text)::uuid,
    min(u.principal_id::text)::uuid,
    i.issuer,
    i.subject,
    min(i.created_at),
    max(i.last_login_at)
FROM external_identities i
JOIN users u ON u.tenant_id = i.tenant_id AND u.id = i.user_id
GROUP BY i.issuer, i.subject;

DROP TABLE external_identities;
ALTER TABLE external_identities_global RENAME TO external_identities;
CREATE INDEX external_identities_principal_id_idx ON external_identities (principal_id);

DROP TABLE sessions;
CREATE TABLE sessions (
    id               uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    principal_id     uuid NOT NULL REFERENCES principals (id) ON DELETE CASCADE,
    hostname         text NOT NULL,
    active_tenant_id uuid REFERENCES tenants (id),
    provider_id      text NOT NULL,
    token_hash       bytea NOT NULL UNIQUE,
    created_at       timestamptz NOT NULL DEFAULT now(),
    expires_at       timestamptz NOT NULL
);
CREATE INDEX sessions_principal_id_idx ON sessions (principal_id);
CREATE INDEX sessions_expires_at_idx ON sessions (expires_at);
CREATE INDEX sessions_hostname_token_idx ON sessions (hostname, token_hash);

DROP TABLE auth_requests;
CREATE TABLE auth_requests (
    id                   uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    target_hostname      text NOT NULL,
    target_tenant_id     uuid REFERENCES tenants (id),
    provider_id          text NOT NULL,
    start_token_hash     bytea NOT NULL UNIQUE,
    browser_binding_hash bytea NOT NULL,
    state_hash           bytea UNIQUE,
    oidc_binding_hash    bytea,
    nonce                text,
    code_verifier        text,
    continued_at         timestamptz,
    created_at           timestamptz NOT NULL DEFAULT now(),
    expires_at           timestamptz NOT NULL
);
CREATE INDEX auth_requests_expires_at_idx ON auth_requests (expires_at);

DROP TABLE session_handoffs;
CREATE TABLE session_handoffs (
    id                   uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    principal_id         uuid NOT NULL REFERENCES principals (id) ON DELETE CASCADE,
    target_hostname      text NOT NULL,
    active_tenant_id     uuid REFERENCES tenants (id),
    provider_id          text NOT NULL,
    token_hash           bytea NOT NULL UNIQUE,
    browser_binding_hash bytea NOT NULL,
    expires_at           timestamptz NOT NULL,
    created_at           timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX session_handoffs_expires_at_idx ON session_handoffs (expires_at);

-- This audit is global and append-only. subject_id is deliberately opaque so
-- email addresses never enter the audit trail.
CREATE TABLE platform_events (
    id                 uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    actor_principal_id uuid REFERENCES principals (id) ON DELETE SET NULL,
    action             text NOT NULL,
    subject_type       text NOT NULL,
    subject_id         text NOT NULL,
    occurred_at        timestamptz NOT NULL DEFAULT now()
);
ALTER TABLE tenants ALTER COLUMN id SET DEFAULT gen_random_uuid();
CREATE INDEX platform_events_occurred_at_idx ON platform_events (occurred_at DESC, id);

-- Payloads contain identifiers only. Recipient and content are resolved just
-- before delivery and are never copied into this operational queue.
CREATE TABLE access_email_outbox (
    id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    message_type    text NOT NULL CHECK (message_type = 'access_email.send.v1'),
    tenant_id       uuid NOT NULL,
    user_id         uuid NOT NULL,
    status          text NOT NULL DEFAULT 'pending'
                    CHECK (status IN ('pending', 'processing', 'sent', 'failed')),
    attempts        integer NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    available_at    timestamptz NOT NULL DEFAULT now(),
    lease_expires_at timestamptz,
    last_error_code text,
    sent_at         timestamptz,
    created_at      timestamptz NOT NULL DEFAULT now(),
    updated_at      timestamptz NOT NULL DEFAULT now(),
    FOREIGN KEY (tenant_id, user_id) REFERENCES users (tenant_id, id) ON DELETE CASCADE,
    UNIQUE (message_type, tenant_id, user_id)
);
CREATE INDEX access_email_outbox_claim_idx
    ON access_email_outbox (available_at, created_at)
    WHERE status IN ('pending', 'processing');

-- Narrow SECURITY DEFINER reads allow the data plane to resolve the accounts
-- of one authenticated principal without granting catalog-wide access to the
-- tenant-scoped users table.
CREATE OR REPLACE FUNCTION list_active_principal_tenants(requested_principal_id uuid)
RETURNS TABLE (
    tenant_id uuid,
    tenant_slug text,
    tenant_name text,
    user_id uuid,
    tenant_role text
)
LANGUAGE sql
SECURITY DEFINER
STABLE
SET search_path = pg_catalog
AS $$
    SELECT t.id, t.slug, t.name, u.id, u.tenant_role
    FROM public.users u
    JOIN public.tenants t ON t.id = u.tenant_id
    WHERE u.principal_id = requested_principal_id
      AND u.disabled_at IS NULL
      AND t.disabled_at IS NULL
    ORDER BY t.name, t.id
$$;
ALTER FUNCTION list_active_principal_tenants(uuid) OWNER TO go_saas;
REVOKE ALL ON FUNCTION list_active_principal_tenants(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION list_active_principal_tenants(uuid) TO go_saas_app;

CREATE OR REPLACE FUNCTION resolve_active_principal_account(
    requested_principal_id uuid,
    requested_tenant_id uuid
)
RETURNS TABLE (tenant_id uuid, user_id uuid, email text, display_name text, tenant_role text)
LANGUAGE sql
SECURITY DEFINER
STABLE
SET search_path = pg_catalog
AS $$
    SELECT u.tenant_id, u.id, u.email, COALESCE(u.display_name, ''), u.tenant_role
    FROM public.users u
    JOIN public.tenants t ON t.id = u.tenant_id
    WHERE u.principal_id = requested_principal_id
      AND u.tenant_id = requested_tenant_id
      AND u.disabled_at IS NULL
      AND t.disabled_at IS NULL
$$;
ALTER FUNCTION resolve_active_principal_account(uuid, uuid) OWNER TO go_saas;
REVOKE ALL ON FUNCTION resolve_active_principal_account(uuid, uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION resolve_active_principal_account(uuid, uuid) TO go_saas_app;

CREATE OR REPLACE FUNCTION attach_principal_accounts(
    requested_principal_id uuid,
    requested_email text
)
RETURNS integer
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = pg_catalog
AS $$
DECLARE
    attached integer;
BEGIN
    UPDATE public.users
    SET principal_id = requested_principal_id,
        updated_at = now()
    WHERE lower(btrim(email)) = requested_email
      AND (principal_id IS NULL OR principal_id = requested_principal_id);
    GET DIAGNOSTICS attached = ROW_COUNT;
    RETURN attached;
END
$$;
ALTER FUNCTION attach_principal_accounts(uuid, text) OWNER TO go_saas;
REVOKE ALL ON FUNCTION attach_principal_accounts(uuid, text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION attach_principal_accounts(uuid, text) TO go_saas_app;

CREATE OR REPLACE FUNCTION delete_orphan_principals(older_than timestamptz)
RETURNS bigint
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = pg_catalog
AS $$
DECLARE
    removed bigint;
BEGIN
    DELETE FROM public.principals p
    WHERE p.platform_role IS NULL
      AND p.updated_at < older_than
      AND NOT EXISTS (SELECT 1 FROM public.users u WHERE u.principal_id = p.id);
    GET DIAGNOSTICS removed = ROW_COUNT;
    RETURN removed;
END
$$;
ALTER FUNCTION delete_orphan_principals(timestamptz) OWNER TO go_saas;
REVOKE ALL ON FUNCTION delete_orphan_principals(timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION delete_orphan_principals(timestamptz) TO go_saas_app;

REVOKE ALL ON principals, external_identities, sessions, auth_requests,
    session_handoffs, platform_events, access_email_outbox FROM PUBLIC;

GRANT SELECT, INSERT, UPDATE ON principals, external_identities TO go_saas_app;
GRANT SELECT, INSERT, UPDATE, DELETE ON sessions, auth_requests, session_handoffs TO go_saas_app;
GRANT SELECT, INSERT ON platform_events TO go_saas_app;
GRANT SELECT, INSERT, UPDATE ON access_email_outbox TO go_saas_app;
GRANT SELECT, INSERT, UPDATE ON tenants, tenant_domains TO go_saas_app;
GRANT INSERT ON users TO go_saas_app;

GRANT SELECT ON principals, external_identities TO go_saas_provisioner;
GRANT SELECT ON platform_events, access_email_outbox TO go_saas_provisioner;

ALTER TABLE users FORCE ROW LEVEL SECURITY;
