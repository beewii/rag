-- Older binaries cannot represent an identity without a verified email.
-- Resolve these principals operationally before rolling back; never invent one.
DO $$ BEGIN
    IF EXISTS (SELECT 1 FROM principals WHERE email IS NULL) THEN
        RAISE EXCEPTION 'migration 000012 rollback requires verified emails or removal of email-less principals';
    END IF;
END $$;
DROP FUNCTION provision_identity(text, text);
ALTER TABLE users DROP CONSTRAINT users_declared_identity_fk,
    DROP CONSTRAINT users_identity_pair_check,
    DROP COLUMN identity_issuer, DROP COLUMN identity_subject;
DROP INDEX users_tenant_principal_unique;
ALTER TABLE principals ALTER COLUMN email SET NOT NULL;

CREATE OR REPLACE FUNCTION attach_principal_accounts(requested_principal_id uuid, requested_email text)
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
