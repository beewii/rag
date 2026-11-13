-- Stop all workers first: a run in progress that had walked its discovery
-- walks it again once resumed, which changes nothing in the catalog.
ALTER TABLE source_runs DROP COLUMN discovered;
