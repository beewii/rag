-- A run of changes in progress has no meaning without its mode: it ends
-- cancelled, and the next run of its source walks a discovery. The migration
-- owner is NOBYPASSRLS: let it see the runs of every tenant for the update.
ALTER TABLE source_runs NO FORCE ROW LEVEL SECURITY;
UPDATE source_runs SET state = 'cancelled', ended_at = now() WHERE state = 'running' AND mode = 'changes';
ALTER TABLE source_runs FORCE ROW LEVEL SECURITY;
ALTER TABLE source_runs DROP CONSTRAINT source_runs_discovery_token_check;
ALTER TABLE source_runs DROP CONSTRAINT source_runs_changes_check;
ALTER TABLE source_runs DROP CONSTRAINT source_runs_token_discovery_check;
ALTER TABLE source_runs DROP COLUMN discovered_at;
ALTER TABLE source_runs DROP COLUMN change_token;
ALTER TABLE source_runs DROP COLUMN mode;
