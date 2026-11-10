-- TEST ONLY. Gives the restricted integration cluster the production owner
-- shape: rag owns the database and runs migrations without SUPERUSER or
-- BYPASSRLS, so forced row security binds it. The bootstrap superuser of this
-- cluster is postgres and is never used by the tests.
CREATE ROLE rag LOGIN PASSWORD 'rag' NOSUPERUSER NOBYPASSRLS;
ALTER DATABASE rag OWNER TO rag;
