-- Each tenant has one index schema, created in the transaction that creates
-- the tenant. amoxtli creates its tables there at first use, as rag_app, so
-- rag_app owns them. See docs/implementation/01-indexing-foundation.md.

-- The purge runs as rag and deletes from tables rag_app owns, including the
-- ones amoxtli creates later. Only an inherited membership covers them, and
-- only an administrator of rag_app can grant it.
DO $$
BEGIN
    IF NOT pg_has_role('rag', 'rag_app', 'USAGE') THEN
        RAISE EXCEPTION 'role rag must inherit the privileges of rag_app before migration 000021'
            USING HINT = 'As an administrator, run GRANT rag_app TO rag WITH INHERIT TRUE, SET FALSE.';
    END IF;
END $$;

-- rag_app creates objects in index schemas only. PostgreSQL grants TEMPORARY
-- to PUBLIC; session-local temporary objects stay allowed.
REVOKE CREATE ON SCHEMA public FROM PUBLIC, rag_app;
DO $$
BEGIN
    EXECUTE format('REVOKE CREATE ON DATABASE %I FROM PUBLIC, rag_app', current_database());
    -- A revocation by a role that did not grant the privilege changes nothing.
    IF has_schema_privilege('rag_app', 'public', 'CREATE')
       OR has_database_privilege('rag_app', current_database(), 'CREATE') THEN
        RAISE EXCEPTION 'role rag_app must not hold CREATE on schema public or on the database before migration 000021'
            USING HINT = 'As the grantor, revoke CREATE on schema public and on the database from rag_app, from PUBLIC, and from every role rag_app is a member of.';
    END IF;
END $$;

-- The index adapter derives the same name. A UUID prints as lower-case
-- hexadecimal digits.
CREATE FUNCTION index_schema_name(tenant uuid) RETURNS text
LANGUAGE sql IMMUTABLE STRICT SET search_path = pg_catalog
RETURN 'idx_' || replace(tenant::text, '-', '');

CREATE FUNCTION create_index_schema(tenant uuid) RETURNS void
LANGUAGE plpgsql SET search_path = pg_catalog AS $$
DECLARE schema_name text := public.index_schema_name(tenant);
BEGIN
    -- A schema left under this name is replaced only when it is empty:
    -- RESTRICT refuses one that still holds the passages of an earlier tenant.
    EXECUTE format('DROP SCHEMA IF EXISTS %I RESTRICT', schema_name);
    EXECUTE format('CREATE SCHEMA %I AUTHORIZATION rag', schema_name);
    EXECUTE format('GRANT USAGE, CREATE ON SCHEMA %I TO rag_app', schema_name);
END $$;

CREATE FUNCTION provision_tenant_index() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog AS $$
BEGIN
    PERFORM public.create_index_schema(NEW.id);
    RETURN NULL;
END $$;

ALTER FUNCTION index_schema_name(uuid) OWNER TO rag;
ALTER FUNCTION create_index_schema(uuid) OWNER TO rag;
ALTER FUNCTION provision_tenant_index() OWNER TO rag;
REVOKE ALL ON FUNCTION index_schema_name(uuid), create_index_schema(uuid), provision_tenant_index() FROM PUBLIC;

CREATE TRIGGER provision_tenant_index AFTER INSERT ON tenants
    FOR EACH ROW EXECUTE FUNCTION provision_tenant_index();

SELECT create_index_schema(id) FROM tenants;
