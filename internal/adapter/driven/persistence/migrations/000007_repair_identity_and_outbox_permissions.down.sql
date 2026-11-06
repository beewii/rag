REVOKE DELETE ON access_email_outbox FROM corpus_app;

ALTER TABLE external_identities ALTER COLUMN id DROP DEFAULT;
