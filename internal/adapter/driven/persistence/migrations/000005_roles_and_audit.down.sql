-- Rolling this back destroys the tenancy audit trail and every role
-- assignment. Both are recoverable only by re-provisioning, and the audit trail
-- is not recoverable at all, so run a full rollback deliberately.

-- The data-plane roles are created outside the migration, so a rollback must
-- not fail when an operator has already dropped them.
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'corpus_app') THEN
        REVOKE INSERT, UPDATE ON organizations, organization_memberships FROM corpus_app;
        REVOKE ALL ON tenancy_events FROM corpus_app;
    END IF;
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'corpus_provisioner') THEN
        REVOKE ALL ON tenancy_events FROM corpus_provisioner;
    END IF;
END $$;

DROP TABLE tenancy_events;

ALTER TABLE organizations ALTER COLUMN id DROP DEFAULT;

DROP INDEX users_tenant_id_tenant_role_idx;
ALTER TABLE organization_memberships DROP COLUMN role;
ALTER TABLE users DROP COLUMN tenant_role;
