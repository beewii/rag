-- Source credentials, encrypted by the application under a key held outside
-- the database: this table never holds a credential in clear. See
-- docs/implementation/02-sources-and-connectors.md.
CREATE TABLE source_credentials (
    tenant_id       uuid NOT NULL,
    organization_id uuid NOT NULL,
    source_id       uuid NOT NULL,
    format_version  smallint NOT NULL CHECK (format_version = 1),
    key_id          text NOT NULL CHECK (key_id ~ '^[a-z0-9._-]{1,32}$'),
    nonce           bytea NOT NULL CHECK (octet_length(nonce) = 12),
    -- The sealed credential and its 16-byte authentication tag.
    ciphertext      bytea NOT NULL CHECK (octet_length(ciphertext) BETWEEN 17 AND 8192),
    created_at      timestamptz NOT NULL DEFAULT now(),
    updated_at      timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, organization_id, source_id),
    -- A credential goes with its source: removing the source, or purging its
    -- organization or tenant, removes the credential in the same transaction.
    CONSTRAINT source_credentials_source_fkey FOREIGN KEY (tenant_id, organization_id, source_id)
        REFERENCES sources (tenant_id, organization_id, id) ON DELETE CASCADE
);
-- A key rotation looks for the records of the other keys, tenant by tenant.
CREATE INDEX source_credentials_tenant_key_idx ON source_credentials (tenant_id, key_id);

ALTER TABLE source_credentials ENABLE ROW LEVEL SECURITY;
ALTER TABLE source_credentials FORCE ROW LEVEL SECURITY;
CREATE POLICY source_credentials_tenant_policy ON source_credentials
    USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);

REVOKE ALL ON source_credentials FROM PUBLIC;
GRANT SELECT, INSERT, UPDATE, DELETE ON source_credentials TO rag_app;

-- The guard of sources freezes the credentials of a deleted owner too.
CREATE TRIGGER protect_deleted_resource BEFORE INSERT OR UPDATE OR DELETE ON source_credentials
    FOR EACH ROW EXECUTE FUNCTION protect_deleted_source();
