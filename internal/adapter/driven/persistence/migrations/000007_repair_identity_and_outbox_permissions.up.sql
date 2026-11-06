-- Restore the UUID default omitted when migration 000006 rebuilt the global
-- identity table, and allow the data-plane worker to enforce outbox retention.
ALTER TABLE external_identities ALTER COLUMN id SET DEFAULT gen_random_uuid();

GRANT DELETE ON access_email_outbox TO go_saas_app;
