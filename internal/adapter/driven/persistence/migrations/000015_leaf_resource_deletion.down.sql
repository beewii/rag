-- Previously deleted rows cannot be restored by rolling back this privilege.
REVOKE DELETE ON tenant_domains, organization_memberships FROM corpus_provisioner;
