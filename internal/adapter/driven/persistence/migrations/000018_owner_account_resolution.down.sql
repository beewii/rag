-- Rollback blinds a NOBYPASSRLS owner again: sign-in and orphan purge then
-- need a superuser or BYPASSRLS migration owner.
CREATE OR REPLACE FUNCTION delete_orphan_principals(older_than timestamptz)
RETURNS bigint
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = pg_catalog
AS $$
DECLARE
    removed bigint;
BEGIN
    DELETE FROM public.principals p
    WHERE p.platform_role IS NULL
      AND p.updated_at < older_than
      AND NOT EXISTS (SELECT 1 FROM public.users u WHERE u.principal_id = p.id);
    GET DIAGNOSTICS removed = ROW_COUNT;
    RETURN removed;
END
$$;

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

CREATE OR REPLACE FUNCTION resolve_active_principal_account(
    requested_principal_id uuid,
    requested_tenant_id uuid
)
RETURNS TABLE (tenant_id uuid, user_id uuid, email text, display_name text, tenant_role text)
LANGUAGE sql
SECURITY DEFINER
STABLE
SET search_path = pg_catalog
AS $$
    SELECT u.tenant_id, u.id, u.email, COALESCE(u.display_name, ''), u.tenant_role
    FROM public.users u
    JOIN public.tenants t ON t.id = u.tenant_id
    WHERE u.principal_id = requested_principal_id
      AND u.tenant_id = requested_tenant_id
      AND u.disabled_at IS NULL
      AND t.disabled_at IS NULL
$$;

CREATE OR REPLACE FUNCTION list_active_principal_tenants(requested_principal_id uuid)
RETURNS TABLE (
    tenant_id uuid,
    tenant_slug text,
    tenant_name text,
    user_id uuid,
    tenant_role text
)
LANGUAGE sql
SECURITY DEFINER
STABLE
SET search_path = pg_catalog
AS $$
    SELECT t.id, t.slug, t.name, u.id, u.tenant_role
    FROM public.users u
    JOIN public.tenants t ON t.id = u.tenant_id
    WHERE u.principal_id = requested_principal_id
      AND u.disabled_at IS NULL
      AND t.disabled_at IS NULL
    ORDER BY t.name, t.id
$$;

DROP POLICY users_owner_unscoped_update_policy ON users;
DROP POLICY users_owner_unscoped_select_policy ON users;
