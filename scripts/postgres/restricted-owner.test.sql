-- TEST ONLY. Gives the restricted integration cluster the production owner
-- shape: rag owns the database and runs migrations without SUPERUSER or
-- BYPASSRLS, so forced row security binds it. The bootstrap superuser of this
-- cluster is postgres; only a test that removes a migration prerequisite uses
-- it.
CREATE ROLE rag LOGIN PASSWORD 'rag' NOSUPERUSER NOBYPASSRLS;
ALTER DATABASE rag OWNER TO rag;
