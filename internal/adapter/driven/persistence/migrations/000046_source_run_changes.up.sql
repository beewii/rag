-- Incremental synchronization: a run either walks a complete discovery or
-- reads the changes its provider reports since the previous run.
--
-- change_token is where the changes of the source resume after the run: the
-- token the last page of a discovery reported, or the token after the last
-- committed page of changes. Unlike the cursor it outlives the run, for the
-- next one to start from, and it stays under the row-level security of the
-- runs. discovered_at is when the complete discovery the token follows ended
-- its walk: a run of changes carries it over from the run before.
ALTER TABLE source_runs ADD COLUMN mode text NOT NULL DEFAULT 'discovery' CHECK (mode IN ('discovery', 'changes'));
ALTER TABLE source_runs ADD COLUMN change_token text CHECK (octet_length(change_token) BETWEEN 1 AND 8192);
ALTER TABLE source_runs ADD COLUMN discovered_at timestamptz;
ALTER TABLE source_runs ADD CONSTRAINT source_runs_token_discovery_check CHECK (change_token IS NULL OR discovered_at IS NOT NULL);
-- A run of changes walks no discovery.
ALTER TABLE source_runs ADD CONSTRAINT source_runs_changes_check CHECK (mode = 'discovery' OR (cursor IS NULL AND NOT discovered AND change_token IS NOT NULL));
-- A discovery keeps its token only once it swept: a failed or cancelled one
-- is walked again.
ALTER TABLE source_runs ADD CONSTRAINT source_runs_discovery_token_check CHECK (mode = 'changes' OR state IN ('running', 'succeeded') OR change_token IS NULL);
