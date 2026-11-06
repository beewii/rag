-- Stop logout traffic and replace all replicas before rolling back.
DROP FUNCTION purge_logout_replays();
DROP TABLE logout_replays;
DROP INDEX session_handoffs_principal_idx;
ALTER TABLE principals DROP COLUMN logout_at;
