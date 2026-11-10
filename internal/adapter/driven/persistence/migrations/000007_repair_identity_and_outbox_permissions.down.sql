REVOKE DELETE ON access_email_outbox FROM rag_app;

ALTER TABLE external_identities ALTER COLUMN id DROP DEFAULT;
