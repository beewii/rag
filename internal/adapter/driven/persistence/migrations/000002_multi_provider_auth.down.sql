-- Pending requests cannot be represented by the old single-provider schema.
DELETE FROM auth_requests;
ALTER TABLE auth_requests DROP COLUMN provider_id;

-- Removing provider metadata does not invalidate or delete active sessions.
ALTER TABLE sessions DROP COLUMN provider_id;

ALTER INDEX auth_requests_expires_at_idx RENAME TO oidc_auth_requests_expires_at_idx;
ALTER TABLE auth_requests RENAME CONSTRAINT auth_requests_state_hash_key TO oidc_auth_requests_state_hash_key;
ALTER TABLE auth_requests RENAME CONSTRAINT auth_requests_pkey TO oidc_auth_requests_pkey;
ALTER TABLE auth_requests RENAME TO oidc_auth_requests;

ALTER INDEX external_identities_user_id_idx RENAME TO oidc_identities_user_id_idx;
ALTER TABLE external_identities RENAME CONSTRAINT external_identities_issuer_subject_key TO oidc_identities_issuer_subject_key;
ALTER TABLE external_identities RENAME CONSTRAINT external_identities_user_id_fkey TO oidc_identities_user_id_fkey;
ALTER TABLE external_identities RENAME CONSTRAINT external_identities_pkey TO oidc_identities_pkey;
ALTER TABLE external_identities RENAME TO oidc_identities;
