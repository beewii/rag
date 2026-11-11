-- Index storage follows the purge of its tenant and organization. The hook
-- runs as rag inside the purge transaction, on tables rag_app owns. See
-- docs/implementation/01-indexing-foundation.md.
CREATE FUNCTION purge_index_resources(kind text, scope uuid, target uuid) RETURNS void
LANGUAGE plpgsql SET search_path = pg_catalog AS $$
DECLARE
    schema_name text := public.index_schema_name(scope);
    table_name text;
    relation regclass;
    plain boolean;
BEGIN
    IF kind = 'tenant' THEN
        EXECUTE format('DROP SCHEMA IF EXISTS %I CASCADE', schema_name);
    ELSIF kind = 'organization' THEN
        FOREACH table_name IN ARRAY ARRAY['amoxtli_chunk_collections', 'amoxtli_chunks', 'amoxtli_document_metadata'] LOOP
            relation := to_regclass(format('%I.%I', schema_name, table_name));
            -- amoxtli creates its tables at the first use of a tenant.
            CONTINUE WHEN relation IS NULL;
            -- rag_app owns the tables. On the two this hook deletes from, a
            -- trigger, a rule or a policy it added would run as rag. On the
            -- collection links, which the deletion of a chunk cascades to as
            -- rag_app, one could keep the links of a purged organization. The
            -- lock keeps any from appearing between the check and the
            -- deletion.
            EXECUTE format('LOCK TABLE ONLY %s IN SHARE ROW EXCLUSIVE MODE', relation);
            SELECT c.relkind = 'r' AND NOT c.relrowsecurity
                AND NOT EXISTS (SELECT 1 FROM pg_rewrite r WHERE r.ev_class = c.oid)
                AND NOT EXISTS (SELECT 1 FROM pg_trigger t WHERE t.tgrelid = c.oid AND NOT t.tgisinternal)
                AND CASE table_name
                    WHEN 'amoxtli_chunk_collections' THEN EXISTS (SELECT 1 FROM pg_constraint k
                        WHERE k.conrelid = c.oid AND k.contype = 'f' AND k.confdeltype = 'c' AND k.conenforced AND k.convalidated
                          AND k.confrelid = to_regclass(format('%I.amoxtli_chunks', schema_name)))
                    ELSE EXISTS (SELECT 1 FROM pg_attribute a WHERE a.attrelid = c.oid AND a.attname = 'source'
                        AND a.atttypid = 'text'::regtype AND NOT a.attisdropped)
                END
            INTO plain FROM pg_class c WHERE c.oid = relation;
            IF NOT plain THEN
                RAISE EXCEPTION 'index table % is not the plain table amoxtli creates; the purge will not run its triggers, rules or policies, nor trust its cascade', relation
                    USING ERRCODE = '55000';
            END IF;
            -- The links go with their chunks, through the cascade checked
            -- above.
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

-- A later product migration extends this hook with its own call.
CREATE OR REPLACE FUNCTION purge_product_resources(kind text, scope uuid, target uuid) RETURNS void
LANGUAGE plpgsql SET search_path = pg_catalog AS $$
BEGIN
    PERFORM public.purge_index_resources(kind, scope, target);
END $$;
