-- TEST ONLY. Gives the restricted integration cluster the production owner
-- shape: corpus owns the database and runs migrations without SUPERUSER or
-- BYPASSRLS, so forced row security binds it. The bootstrap superuser of this
-- cluster is postgres and is never used by the tests.
CREATE ROLE corpus LOGIN PASSWORD 'corpus' NOSUPERUSER NOBYPASSRLS;
ALTER DATABASE corpus OWNER TO corpus;
