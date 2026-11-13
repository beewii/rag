-- A run that walked every page of its discovery keeps it, so that a resumed
-- run goes on with its sweep instead of walking the source again. See
-- docs/implementation/03-synchronization-and-catalog.md#removal-rule.
ALTER TABLE source_runs ADD COLUMN discovered boolean NOT NULL DEFAULT false;
ALTER TABLE source_runs ADD CONSTRAINT source_runs_discovered_check CHECK (NOT discovered OR cursor IS NULL);
