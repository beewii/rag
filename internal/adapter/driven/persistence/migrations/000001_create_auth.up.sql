-- Creates the authentication schema: accounts, their links to an OpenID
-- Connect subject, database sessions, and the short-lived authorization
-- requests held between the redirect to the provider and the callback.
-- No credential is stored: the identity provider owns them.
CREATE TABLE users (
    id             uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    email          text NOT NULL UNIQUE,
    display_name   text,
    first_login_at timestamptz,
    last_login_at  timestamptz,
    created_at     timestamptz NOT NULL DEFAULT now(),
    updated_at     timestamptz NOT NULL DEFAULT now()
);

-- One row per (identity provider, subject) pair. The pair is the stable
-- account key: an email change at the provider must not create a second
-- account.
CREATE TABLE oidc_identities (
    id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id       uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    issuer        text NOT NULL,
    subject       text NOT NULL,
    created_at    timestamptz NOT NULL DEFAULT now(),
    last_login_at timestamptz,
    UNIQUE (issuer, subject)
);

CREATE INDEX oidc_identities_user_id_idx ON oidc_identities (user_id);

CREATE TABLE sessions (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id    uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    token_hash bytea NOT NULL UNIQUE,
    created_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz NOT NULL
);

CREATE INDEX sessions_user_id_idx ON sessions (user_id);

-- The nonce and PKCE verifier never reach the browser: only the opaque state
-- token does, and only its SHA-256 hash is stored here.
CREATE TABLE oidc_auth_requests (
    id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    state_hash    bytea NOT NULL UNIQUE,
    nonce         text NOT NULL,
    code_verifier text NOT NULL,
    created_at    timestamptz NOT NULL DEFAULT now(),
    expires_at    timestamptz NOT NULL
);

CREATE INDEX oidc_auth_requests_expires_at_idx ON oidc_auth_requests (expires_at);
