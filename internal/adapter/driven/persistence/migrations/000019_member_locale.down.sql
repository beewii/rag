-- Rolling back discards every stored language choice.
DROP FUNCTION resolve_active_principal_account(uuid, uuid);
CREATE FUNCTION resolve_active_principal_account(
    requested_principal_id uuid,
    requested_tenant_id uuid
)
RETURNS TABLE (tenant_id uuid, user_id uuid, email text, display_name text, tenant_role text)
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
    SELECT u.tenant_id, u.id, u.email, COALESCE(u.display_name, ''), u.tenant_role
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

ALTER TABLE users DROP COLUMN locale;
