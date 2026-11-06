-- Forced RLS also binds the NOBYPASSRLS migration owner. Owner-run principal
-- functions resolve and relink accounts across tenants without a tenant
-- context, so the owner may read and update accounts only while app.tenant_id
-- is empty. Owner code that sets a tenant stays scoped by users_tenant_policy,
-- and the owner never inserts or deletes accounts without one. The unscoped
-- UPDATE policy cannot restrict columns, so it only reaches the unlinked
-- accounts that attach_principal_accounts may link.
CREATE POLICY users_owner_unscoped_select_policy ON users
    FOR SELECT TO go_saas
    USING (NULLIF(current_setting('app.tenant_id', true), '') IS NULL);
CREATE POLICY users_owner_unscoped_update_policy ON users
    FOR UPDATE TO go_saas
    USING (NULLIF(current_setting('app.tenant_id', true), '') IS NULL
        AND principal_id IS NULL)
    WITH CHECK (NULLIF(current_setting('app.tenant_id', true), '') IS NULL);

-- Inside a tenant transaction the owner sees only that tenant's accounts:
-- reads would return a subset, attachment would relink a subset and orphan
-- deletion would remove principals still linked in other tenants. Every
-- owner-run principal function refuses a tenant context instead.
CREATE OR REPLACE FUNCTION list_active_principal_tenants(requested_principal_id uuid)
RETURNS TABLE (
    tenant_id uuid,
    tenant_slug text,
    tenant_name text,
    user_id uuid,
    tenant_role text
)
LANGUAGE plpgsql
SECURITY DEFINER
STABLE
SET search_path = pg_catalog
AS $$
BEGIN
    IF NULLIF(current_setting('app.tenant_id', true), '') IS NOT NULL THEN
        RAISE EXCEPTION 'principal tenants are listed outside a tenant context' USING ERRCODE = '55000';
    END IF;
    RETURN QUERY
    SELECT t.id, t.slug, t.name, u.id, u.tenant_role
    FROM public.users u
    JOIN public.tenants t ON t.id = u.tenant_id
    WHERE u.principal_id = requested_principal_id
      AND u.disabled_at IS NULL
      AND t.disabled_at IS NULL
    ORDER BY t.name, t.id;
END
$$;

CREATE OR REPLACE FUNCTION resolve_active_principal_account(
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

CREATE OR REPLACE FUNCTION attach_principal_accounts(requested_principal_id uuid, requested_email text)
RETURNS integer
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = pg_catalog
AS $$
DECLARE
    attached integer;
BEGIN
    IF NULLIF(current_setting('app.tenant_id', true), '') IS NOT NULL THEN
        RAISE EXCEPTION 'principal accounts are attached outside a tenant context' USING ERRCODE = '55000';
    END IF;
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

CREATE OR REPLACE FUNCTION delete_orphan_principals(older_than timestamptz)
RETURNS bigint
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = pg_catalog
AS $$
DECLARE
    removed bigint;
BEGIN
    IF NULLIF(current_setting('app.tenant_id', true), '') IS NOT NULL THEN
        RAISE EXCEPTION 'orphan principals are deleted outside a tenant context' USING ERRCODE = '55000';
    END IF;
    DELETE FROM public.principals p
    WHERE p.platform_role IS NULL
      AND p.updated_at < older_than
      AND NOT EXISTS (SELECT 1 FROM public.users u WHERE u.principal_id = p.id);
    GET DIAGNOSTICS removed = ROW_COUNT;
    RETURN removed;
END
$$;
