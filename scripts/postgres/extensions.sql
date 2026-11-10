-- Runs as the bootstrap superuser when a cluster is initialized, before the
-- role scripts. pgvector is not a trusted extension, so the migration owner
-- cannot install it: migration 000020 only checks that both are present.
CREATE EXTENSION IF NOT EXISTS vector WITH SCHEMA public;
CREATE EXTENSION IF NOT EXISTS unaccent WITH SCHEMA public;
