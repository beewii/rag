-- TEST ONLY. Gives the restricted integration cluster the production owner
-- shape: go_saas owns the database and runs migrations without SUPERUSER or
-- BYPASSRLS, so forced row security binds it. The bootstrap superuser of this
-- cluster is postgres and is never used by the tests.
CREATE ROLE go_saas LOGIN PASSWORD 'go_saas' NOSUPERUSER NOBYPASSRLS;
ALTER DATABASE go_saas OWNER TO go_saas;
