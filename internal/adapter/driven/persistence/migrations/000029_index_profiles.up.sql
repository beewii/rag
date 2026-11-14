-- Indexing profiles: a profile is global, registered here under a storage
-- number, and its definition lives in the code. Each tenant has one index
-- schema per profile not retired, idx_<tenant hex>_p<storage number>, since
-- amoxtli keeps one vector column of a fixed dimension in tables of fixed
-- names. See docs/implementation/05-indexing.md#index-storage-per-profile.
CREATE TABLE index_profiles (
    storage_number integer PRIMARY KEY CHECK (storage_number BETWEEN 1 AND 99999),
    id text NOT NULL UNIQUE CHECK (id ~ '^[a-z][a-z0-9-]{0,47}-v[1-9][0-9]{0,5}$'),
    dimension integer NOT NULL CHECK (dimension BETWEEN 1 AND 16000),
    registered_at timestamptz NOT NULL DEFAULT now(),
    retired_at timestamptz
);
REVOKE ALL ON index_profiles FROM PUBLIC;
GRANT SELECT ON index_profiles TO rag_app;

-- The profile-less schema of epic 1 holds full-text passages with a
-- placeholder vector column. No release wrote product content to it; one that
-- holds passages, or a table amoxtli does not create, is never dropped.
DO $$
DECLARE
    schema_name text;
    relation regclass;
    held boolean;
BEGIN
    FOR schema_name IN SELECT nspname FROM pg_namespace WHERE nspname ~ '^idx_[0-9a-f]{32}$' LOOP
        IF EXISTS (
            SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
            WHERE n.nspname = schema_name AND c.relkind IN ('r', 'p', 'v', 'm', 'f')
              AND c.relname NOT IN ('amoxtli_chunks', 'amoxtli_chunk_collections', 'amoxtli_document_metadata',
                  'amoxtli_lexeme_stats', 'amoxtli_lexeme_stats_meta', 'amoxtli_lexeme_changes')
        ) THEN
            RAISE EXCEPTION 'index schema % holds a table amoxtli does not create; migration 000029 will not drop it', schema_name
                USING HINT = 'Stop every server and worker, then drop that table if losing its content is intended.';
        END IF;
        FOREACH relation IN ARRAY ARRAY[
            to_regclass(format('%I.amoxtli_chunks', schema_name)),
            to_regclass(format('%I.amoxtli_chunk_collections', schema_name)),
            to_regclass(format('%I.amoxtli_document_metadata', schema_name))] LOOP
            CONTINUE WHEN relation IS NULL;
            EXECUTE format('LOCK TABLE %s IN ACCESS EXCLUSIVE MODE', relation);
            EXECUTE format('SELECT EXISTS (SELECT 1 FROM %s)', relation) INTO held;
            IF held THEN
                RAISE EXCEPTION 'index schema % holds passages; migration 000029 will not drop it', schema_name
                    USING HINT = 'Stop every server and worker, then drop the profile-less index schemas if losing their passages is intended: a reindex rebuilds them from the sources.';
            END IF;
        END LOOP;
        EXECUTE format('DROP SCHEMA %I CASCADE', schema_name);
    END LOOP;
END $$;

DROP TRIGGER provision_tenant_index ON tenants;
DROP FUNCTION provision_tenant_index();
DROP FUNCTION create_index_schema(uuid);

-- The index adapter derives the same name. A UUID prints as lower-case
-- hexadecimal digits.
CREATE FUNCTION index_schema_name(tenant uuid, storage integer) RETURNS text
LANGUAGE sql IMMUTABLE STRICT SET search_path = pg_catalog
RETURN 'idx_' || replace(tenant::text, '-', '') || '_p' || storage::text;

CREATE FUNCTION create_index_schema(tenant uuid, storage integer) RETURNS void
LANGUAGE plpgsql SET search_path = pg_catalog AS $$
DECLARE schema_name text := public.index_schema_name(tenant, storage);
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
    PERFORM public.create_index_schema(NEW.id, p.storage_number)
    FROM public.index_profiles p WHERE p.retired_at IS NULL;
    RETURN NULL;
END $$;

-- Registering a profile creates its schema for every tenant.
CREATE FUNCTION provision_index_profile() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog AS $$
BEGIN
    PERFORM public.create_index_schema(t.id, NEW.storage_number) FROM public.tenants t;
    RETURN NULL;
END $$;

-- The organization rows of one index schema; see migration 000022.
CREATE FUNCTION purge_index_organization(schema_name text, target uuid) RETURNS void
LANGUAGE plpgsql SET search_path = pg_catalog AS $$
DECLARE
    tables text[] := ARRAY['amoxtli_chunk_collections', 'amoxtli_chunks', 'amoxtli_document_metadata'];
    table_name text;
    relation regclass;
    chunks regclass;
    links regclass;
    cascade oid;
    plain boolean;
BEGIN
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
END $$;

-- Every profile schema of the tenant, retired or not.
CREATE OR REPLACE FUNCTION purge_index_resources(kind text, scope uuid, target uuid) RETURNS void
LANGUAGE plpgsql SET search_path = pg_catalog AS $$
DECLARE schema_name text;
BEGIN
    FOR schema_name IN
        SELECT nspname FROM pg_namespace
        WHERE nspname ~ ('^idx_' || replace(scope::text, '-', '') || '_p[0-9]+$')
        ORDER BY nspname
    LOOP
        IF kind = 'tenant' THEN
            EXECUTE format('DROP SCHEMA IF EXISTS %I CASCADE', schema_name);
        ELSIF kind = 'organization' THEN
            PERFORM public.purge_index_organization(schema_name, target);
        END IF;
    END LOOP;
END $$;

DROP FUNCTION index_schema_name(uuid);

ALTER FUNCTION index_schema_name(uuid, integer) OWNER TO rag;
ALTER FUNCTION create_index_schema(uuid, integer) OWNER TO rag;
ALTER FUNCTION provision_tenant_index() OWNER TO rag;
ALTER FUNCTION provision_index_profile() OWNER TO rag;
ALTER FUNCTION purge_index_organization(text, uuid) OWNER TO rag;
REVOKE ALL ON FUNCTION index_schema_name(uuid, integer), create_index_schema(uuid, integer), provision_tenant_index(),
    provision_index_profile(), purge_index_organization(text, uuid) FROM PUBLIC;

CREATE TRIGGER provision_tenant_index AFTER INSERT ON tenants
    FOR EACH ROW EXECUTE FUNCTION provision_tenant_index();
CREATE TRIGGER provision_index_profile AFTER INSERT ON index_profiles
    FOR EACH ROW EXECUTE FUNCTION provision_index_profile();

-- The first profile, bekko-a25m-384-v1 in internal/core/indexing/domain.
INSERT INTO index_profiles (storage_number, id, dimension) VALUES (1, 'bekko-a25m-384-v1', 384);
