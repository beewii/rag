-- Searches filter documents by the catalog entry the index records as their
-- _rag_entry metadata, which documents indexed before this release lack: a
-- document without it matches no filter. Stop all indexing workers first,
-- then queue every task again, under every profile, at reindex priority; a
-- task queued for a content change keeps its priority. The worker writes the
-- key with the passages. See docs/implementation/06-collections-and-access.md.
UPDATE indexing_tasks SET state = 'pending', reason = NULL, attempts = 0, passages = NULL, due_at = now(),
    priority = CASE WHEN state = 'pending' AND priority = 0 THEN 0 ELSE 1 END,
    lease_token = NULL, lease_expires_at = NULL, updated_at = now();
