-- Generalizes the original OIDC-only schema without changing stable account
-- links or active sessions.
ALTER TABLE oidc_identities RENAME TO external_identities;
ALTER TABLE external_identities RENAME CONSTRAINT oidc_identities_pkey TO external_identities_pkey;
ALTER TABLE external_identities RENAME CONSTRAINT oidc_identities_user_id_fkey TO external_identities_user_id_fkey;
ALTER TABLE external_identities RENAME CONSTRAINT oidc_identities_issuer_subject_key TO external_identities_issuer_subject_key;
ALTER INDEX oidc_identities_user_id_idx RENAME TO external_identities_user_id_idx;

ALTER TABLE oidc_auth_requests RENAME TO auth_requests;
ALTER TABLE auth_requests RENAME CONSTRAINT oidc_auth_requests_pkey TO auth_requests_pkey;
ALTER TABLE auth_requests RENAME CONSTRAINT oidc_auth_requests_state_hash_key TO auth_requests_state_hash_key;
ALTER INDEX oidc_auth_requests_expires_at_idx RENAME TO auth_requests_expires_at_idx;

-- Pending authorization requests are deliberately deployment-local and cannot
-- safely be assigned to a provider after the fact.
DELETE FROM auth_requests;
ALTER TABLE auth_requests ADD COLUMN provider_id text NOT NULL;

-- Existing sessions came from the former sole OIDC provider.
ALTER TABLE sessions ADD COLUMN provider_id text NOT NULL DEFAULT 'oidc';
ALTER TABLE sessions ALTER COLUMN provider_id DROP DEFAULT;
