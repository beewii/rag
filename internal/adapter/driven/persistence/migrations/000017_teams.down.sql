-- The migration owner is NOBYPASSRLS; let it see every tenant's rows while
-- proving that no team would be silently discarded.
ALTER TABLE teams NO FORCE ROW LEVEL SECURITY;
DO $$ BEGIN IF EXISTS(SELECT 1 FROM teams) THEN RAISE EXCEPTION 'teams exist; migration 000017 cannot be rolled back without a forward fix'; END IF; END $$;
DROP TABLE team_memberships;
DROP TABLE teams;
DROP FUNCTION protect_deleted_team_resource();
