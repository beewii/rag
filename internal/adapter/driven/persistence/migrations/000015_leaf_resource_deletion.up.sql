-- Only leaf resources are deletable. Application transactions enforce the
-- last-owner rule and publish the last version before physically deleting.
GRANT DELETE ON tenant_domains, organization_memberships TO go_saas_provisioner;
