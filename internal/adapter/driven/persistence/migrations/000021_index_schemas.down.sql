-- Stop all servers and workers. The CREATE privileges revoked by the up
-- migration stay revoked.
DO $$
DECLARE schema_name text;
BEGIN
    IF EXISTS (
        SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
        WHERE n.nspname ~ '^idx_[0-9a-f]{32}$'
    ) THEN
        RAISE EXCEPTION 'index schemas hold data; migration 000021 cannot be rolled back without a forward fix'
            USING HINT = 'Drop the tenant index schemas first if losing the indexed passages is intended.';
    END IF;
    -- The pattern also covers the schema of a tenant whose row is gone.
    -- RESTRICT keeps a schema that holds anything else than a table.
    FOR schema_name IN SELECT nspname FROM pg_namespace WHERE nspname ~ '^idx_[0-9a-f]{32}$' LOOP
        EXECUTE format('DROP SCHEMA %I RESTRICT', schema_name);
    END LOOP;
END $$;

DROP TRIGGER provision_tenant_index ON tenants;
DROP FUNCTION provision_tenant_index();
DROP FUNCTION create_index_schema(uuid);
DROP FUNCTION index_schema_name(uuid);
