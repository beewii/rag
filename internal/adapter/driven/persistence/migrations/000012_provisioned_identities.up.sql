-- Refuse ambiguous legacy bindings instead of choosing an account silently.
CREATE UNIQUE INDEX users_tenant_principal_unique ON users (tenant_id, principal_id)
    WHERE principal_id IS NOT NULL;

-- Provisioning asserts an identity, not a provider-verified email.
ALTER TABLE principals ALTER COLUMN email DROP NOT NULL;
ALTER TABLE users
    ADD COLUMN identity_issuer text,
    ADD COLUMN identity_subject text,
    ADD CONSTRAINT users_identity_pair_check CHECK (
        (identity_issuer IS NULL AND identity_subject IS NULL)
        OR (identity_issuer IS NOT NULL AND identity_subject IS NOT NULL
            AND octet_length(identity_issuer) BETWEEN 1 AND 2048
            AND octet_length(identity_subject) BETWEEN 1 AND 255)),
    ADD CONSTRAINT users_declared_identity_fk FOREIGN KEY (identity_issuer, identity_subject)
        REFERENCES external_identities (issuer, subject);

CREATE FUNCTION provision_identity(requested_issuer text, requested_subject text)
RETURNS uuid
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = pg_catalog
AS $$
DECLARE
    target uuid;
BEGIN
    IF requested_issuer IS NULL OR requested_subject IS NULL
       OR octet_length(requested_issuer) NOT BETWEEN 1 AND 2048
       OR octet_length(requested_subject) NOT BETWEEN 1 AND 255 THEN
        RAISE EXCEPTION 'invalid provisioned identity' USING ERRCODE = '22023';
    END IF;
    SELECT principal_id INTO target FROM public.external_identities
        WHERE issuer = requested_issuer AND subject = requested_subject;
    IF target IS NULL THEN
        BEGIN
            INSERT INTO public.principals (email) VALUES (NULL) RETURNING id INTO target;
            INSERT INTO public.external_identities (principal_id, issuer, subject, created_at)
                VALUES (target, requested_issuer, requested_subject, now());
        EXCEPTION WHEN unique_violation THEN
            -- The subtransaction discards the unused principal on a racing insert.
            SELECT principal_id INTO STRICT target FROM public.external_identities
                WHERE issuer = requested_issuer AND subject = requested_subject;
        END;
    END IF;
    -- Same lock order as sign-in: principal before any account row.
    PERFORM 1 FROM public.principals WHERE id = target FOR UPDATE;
    RETURN target;
END
$$;
ALTER FUNCTION provision_identity(text, text) OWNER TO go_saas;
REVOKE ALL ON FUNCTION provision_identity(text, text) FROM PUBLIC, go_saas_app;
GRANT EXECUTE ON FUNCTION provision_identity(text, text) TO go_saas_provisioner;

CREATE OR REPLACE FUNCTION attach_principal_accounts(requested_principal_id uuid, requested_email text)
RETURNS integer
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = pg_catalog
AS $$
DECLARE
    attached integer;
BEGIN
    PERFORM 1 FROM public.principals WHERE id = requested_principal_id FOR UPDATE;
    UPDATE public.users u
    SET principal_id = requested_principal_id
    WHERE lower(btrim(u.email)) = requested_email
      AND u.identity_issuer IS NULL
      AND u.principal_id IS NULL
      AND NOT EXISTS (SELECT 1 FROM public.users existing
          WHERE existing.tenant_id = u.tenant_id AND existing.principal_id = requested_principal_id);
    GET DIAGNOSTICS attached = ROW_COUNT;
    RETURN attached;
END
$$;
