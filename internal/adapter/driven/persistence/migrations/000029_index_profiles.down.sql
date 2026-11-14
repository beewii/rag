-- Stop all servers and workers. The profile-less schemas come back empty.
DO $$
DECLARE schema_name text;
BEGIN
    IF EXISTS (
        SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
        WHERE n.nspname ~ '^idx_[0-9a-f]{32}_p[0-9]+$'
    ) THEN
        RAISE EXCEPTION 'index profile schemas hold data; migration 000029 cannot be rolled back without a forward fix'
            USING HINT = 'Drop the index profile schemas first if losing the indexed passages is intended.';
    END IF;
    -- RESTRICT keeps a schema that holds anything else than a table.
    FOR schema_name IN SELECT nspname FROM pg_namespace WHERE nspname ~ '^idx_[0-9a-f]{32}_p[0-9]+$' LOOP
        EXECUTE format('DROP SCHEMA %I RESTRICT', schema_name);
    END LOOP;
END $$;

DROP TRIGGER provision_index_profile ON index_profiles;
DROP TRIGGER provision_tenant_index ON tenants;
DROP FUNCTION provision_index_profile();
DROP FUNCTION provision_tenant_index();
DROP FUNCTION create_index_schema(uuid, integer);

-- The functions and the trigger of migrations 000021 and 000022.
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

CREATE OR REPLACE FUNCTION purge_index_resources(kind text, scope uuid, target uuid) RETURNS void
LANGUAGE plpgsql SET search_path = pg_catalog AS $$
DECLARE
    schema_name text := public.index_schema_name(scope);
    tables text[] := ARRAY['amoxtli_chunk_collections', 'amoxtli_chunks', 'amoxtli_document_metadata'];
    table_name text;
    relation regclass;
    chunks regclass;
    links regclass;
    cascade oid;
    plain boolean;
BEGIN
    IF kind = 'tenant' THEN
        EXECUTE format('DROP SCHEMA IF EXISTS %I CASCADE', schema_name);
    ELSIF kind = 'organization' THEN
        -- The BM25 statistics tables are left alone: with BM25 off they
        -- hold no lexeme, only a counter of changed chunks.
        -- rag_app owns the tables. On the two this hook deletes from, a
        -- trigger, a rule or a policy it added would run as rag. The deletion
        -- of a chunk cascades to its collection links as rag_app. The hook
        -- therefore deletes only from the tables as amoxtli creates them, and
        -- the locks keep them so until the purge ends. This catches a shape
        -- the hook was not written for; it does not contain a hostile
        -- rag_app, which can copy passages into any table of the schema.
        FOREACH table_name IN ARRAY tables LOOP
            relation := to_regclass(format('%I.%I', schema_name, table_name));
            -- amoxtli creates its tables at the first use of a tenant.
            IF relation IS NOT NULL THEN
                EXECUTE format('LOCK TABLE ONLY %s IN SHARE ROW EXCLUSIVE MODE', relation);
            END IF;
        END LOOP;
        chunks := to_regclass(format('%I.amoxtli_chunks', schema_name));
        links := to_regclass(format('%I.amoxtli_chunk_collections', schema_name));
        -- The cascade amoxtli declares: links.chunk_id to chunks.id.
        SELECT k.oid INTO cascade FROM pg_constraint k
        WHERE k.contype = 'f' AND k.conrelid = links AND k.confrelid = chunks
          AND k.confdeltype = 'c' AND k.conenforced AND k.convalidated
          AND k.conkey = ARRAY(SELECT a.attnum FROM pg_attribute a
              WHERE a.attrelid = links AND a.attname = 'chunk_id' AND NOT a.attisdropped)
          AND k.confkey = ARRAY(SELECT a.attnum FROM pg_attribute a
              WHERE a.attrelid = chunks AND a.attname = 'id' AND NOT a.attisdropped)
        LIMIT 1;
        FOREACH table_name IN ARRAY tables LOOP
            relation := to_regclass(format('%I.%I', schema_name, table_name));
            CONTINUE WHEN relation IS NULL;
            SELECT c.relkind = 'r' AND NOT c.relrowsecurity
                AND NOT EXISTS (SELECT 1 FROM pg_rewrite r WHERE r.ev_class = c.oid)
                AND NOT EXISTS (SELECT 1 FROM pg_trigger t WHERE t.tgrelid = c.oid AND NOT t.tgisinternal)
                -- ONLY leaves the rows of a child table in place.
                AND NOT EXISTS (SELECT 1 FROM pg_inherits i WHERE i.inhparent = c.oid)
                -- No other foreign key reacts to a deletion here.
                AND NOT EXISTS (SELECT 1 FROM pg_constraint k
                    WHERE k.contype = 'f' AND k.confrelid = c.oid AND k.oid IS DISTINCT FROM cascade)
                AND CASE table_name
                    WHEN 'amoxtli_chunk_collections' THEN cascade IS NOT NULL
                    ELSE EXISTS (SELECT 1 FROM pg_attribute a WHERE a.attrelid = c.oid AND a.attname = 'source'
                        AND a.atttypid = 'text'::regtype AND NOT a.attisdropped)
                END
            INTO plain FROM pg_class c WHERE c.oid = relation;
            IF NOT plain THEN
                RAISE EXCEPTION 'index table % is not the plain table amoxtli creates; the purge will not run its triggers, rules or policies, nor trust its cascade', relation
                    USING ERRCODE = '55000';
            END IF;
            -- The links go with their chunks, through the cascade.
            CONTINUE WHEN table_name = 'amoxtli_chunk_collections';
            -- An organization UUID holds no pattern character, and the slash
            -- ends it: no other organization shares the prefix.
            EXECUTE format('DELETE FROM ONLY %s WHERE starts_with(source, $1)', relation)
                USING 'rag://' || target::text || '/';
        END LOOP;
    END IF;
END $$;
ALTER FUNCTION purge_index_resources(text, uuid, uuid) OWNER TO rag;
REVOKE ALL ON FUNCTION purge_index_resources(text, uuid, uuid) FROM PUBLIC;

DROP FUNCTION purge_index_organization(text, uuid);
DROP FUNCTION index_schema_name(uuid, integer);
DROP TABLE index_profiles;

SELECT create_index_schema(id) FROM tenants;
