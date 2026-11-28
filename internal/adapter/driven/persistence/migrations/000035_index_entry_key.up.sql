-- Searches filter documents by the catalog entry the index records as their
-- _rag_entry metadata, which documents indexed before this release lack: a
-- document without it matches no filter. Stop all indexing workers first,
-- then queue again, under every profile and at reindex priority, the tasks
-- whose document is in the index. A pending task is written with the key
-- when it runs, and a failed one has no passage, so both stay as they are.
-- See docs/implementation/06-collections-and-access.md.
UPDATE indexing_tasks SET state = 'pending', attempts = 0, passages = NULL, due_at = now(), priority = 1, updated_at = now()
WHERE state = 'indexed';
