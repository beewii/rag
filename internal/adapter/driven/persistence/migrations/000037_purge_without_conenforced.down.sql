-- Nothing to undo: on PostgreSQL 18 the definition without conenforced acts
-- like the one of migration 000029, since a NOT ENFORCED foreign key is never
-- validated. Restoring 000029 would break the purge on PostgreSQL 17.
SELECT 1;
