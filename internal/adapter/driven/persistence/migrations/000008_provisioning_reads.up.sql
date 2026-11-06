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
    SET principal_id = requested_principal_id
    WHERE lower(btrim(email)) = requested_email
      AND (principal_id IS NULL OR principal_id = requested_principal_id);
    GET DIAGNOSTICS attached = ROW_COUNT;
    RETURN attached;
END
$$;
ALTER FUNCTION attach_principal_accounts(uuid, text) OWNER TO go_saas;
REVOKE ALL ON FUNCTION attach_principal_accounts(uuid, text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION attach_principal_accounts(uuid, text) TO go_saas_app;

-- Shared by replicas of this database; inaccessible to the public data-plane role.
CREATE TABLE provisioning_cursor_key (
    singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    secret bytea NOT NULL CHECK (octet_length(secret) = 32)
);
INSERT INTO provisioning_cursor_key (secret)
VALUES (decode(replace(gen_random_uuid()::text || gen_random_uuid()::text, '-', ''), 'hex'));
REVOKE ALL ON provisioning_cursor_key FROM PUBLIC, go_saas_app, go_saas_provisioner;
GRANT SELECT ON provisioning_cursor_key TO go_saas_provisioner;
CREATE INDEX tenant_domains_cursor_idx ON tenant_domains (tenant_id, hostname COLLATE "C");
