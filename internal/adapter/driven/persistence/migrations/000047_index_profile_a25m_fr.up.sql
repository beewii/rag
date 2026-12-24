-- The profile bekko-a25m-fr-384-v1 in internal/core/indexing/domain: the
-- trigger of 000029 creates its empty index schema in every tenant. Nothing is
-- indexed under it until RAG_INDEX_PROFILE names it.
INSERT INTO index_profiles (storage_number, id, dimension) VALUES (2, 'bekko-a25m-fr-384-v1', 384);
