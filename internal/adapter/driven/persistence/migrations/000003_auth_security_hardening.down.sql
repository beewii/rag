DROP INDEX sessions_expires_at_idx;
ALTER TABLE users DROP COLUMN disabled_at;

DELETE FROM auth_requests;
ALTER TABLE auth_requests DROP COLUMN browser_binding_hash;
