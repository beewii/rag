-- The index needs pgvector and unaccent in public, the schema every tenant
-- index search_path ends with. An administrator installs them: vector is not
-- a trusted extension and the migration owner may not be a superuser.
DO $$
DECLARE missing text;
BEGIN
    SELECT string_agg(required.name, ' and ' ORDER BY required.name) INTO missing
    FROM (VALUES ('unaccent'), ('vector')) AS required(name)
    WHERE NOT EXISTS (
        SELECT 1 FROM pg_extension e JOIN pg_namespace n ON n.oid = e.extnamespace
        WHERE e.extname = required.name AND n.nspname = 'public');
    IF missing IS NOT NULL THEN
        RAISE EXCEPTION 'extension % must be installed in schema public before migration 000020', missing
            USING HINT = 'As a superuser, run CREATE EXTENSION IF NOT EXISTS for vector and unaccent WITH SCHEMA public.';
    END IF;
END $$;
