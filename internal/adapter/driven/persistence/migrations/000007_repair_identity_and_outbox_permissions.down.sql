REVOKE DELETE ON access_email_outbox FROM go_saas_app;

ALTER TABLE external_identities ALTER COLUMN id DROP DEFAULT;
