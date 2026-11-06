-- A member's preferred interface language: empty without a choice, or an
-- App Covenant canonical tag (language, optional script, optional region),
-- kept whether or not the interface offers it. The control plane writes it
-- with the member; the person may also change it here, which only touches
-- this column.
ALTER TABLE users ADD COLUMN locale text NOT NULL DEFAULT ''
    CONSTRAINT users_locale_check CHECK (
        octet_length(locale) <= 12
        AND locale ~ '^([a-z]{2,3}(-[A-Z][a-z]{3})?(-([A-Z]{2}|[0-9]{3}))?)?$');

-- Sessions resolve the account language with the account.
DROP FUNCTION resolve_active_principal_account(uuid, uuid);
CREATE FUNCTION resolve_active_principal_account(
    requested_principal_id uuid,
    requested_tenant_id uuid
)
RETURNS TABLE (tenant_id uuid, user_id uuid, email text, display_name text, tenant_role text, locale text)
LANGUAGE plpgsql
SECURITY DEFINER
STABLE
SET search_path = pg_catalog
AS $$
BEGIN
    IF NULLIF(current_setting('app.tenant_id', true), '') IS NOT NULL THEN
        RAISE EXCEPTION 'principal accounts are resolved outside a tenant context' USING ERRCODE = '55000';
    END IF;
    RETURN QUERY
    SELECT u.tenant_id, u.id, u.email, COALESCE(u.display_name, ''), u.tenant_role, u.locale
    FROM public.users u
    JOIN public.tenants t ON t.id = u.tenant_id
    WHERE u.principal_id = requested_principal_id
      AND u.tenant_id = requested_tenant_id
      AND u.disabled_at IS NULL
      AND t.disabled_at IS NULL;
END
$$;
ALTER FUNCTION resolve_active_principal_account(uuid, uuid) OWNER TO go_saas;
REVOKE ALL ON FUNCTION resolve_active_principal_account(uuid, uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION resolve_active_principal_account(uuid, uuid) TO go_saas_app;
