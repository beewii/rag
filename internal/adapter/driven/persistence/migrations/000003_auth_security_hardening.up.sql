-- Bind each authorization request to the browser that started it. Pending
-- requests cannot be migrated safely because their browser token never existed.
DELETE FROM auth_requests;
ALTER TABLE auth_requests ADD COLUMN browser_binding_hash bytea NOT NULL;

-- Disabling an account takes effect on the next authenticated request without
-- requiring every session row to be deleted first.
ALTER TABLE users ADD COLUMN disabled_at timestamptz;

-- Session creation purges expired rows, and this index keeps that bounded.
CREATE INDEX sessions_expires_at_idx ON sessions (expires_at);
