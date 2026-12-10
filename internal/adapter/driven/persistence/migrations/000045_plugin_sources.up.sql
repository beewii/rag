-- A source may be served by a connector plugin: its location then names the
-- plugin and the reference the plugin issued, never a credential.
ALTER TABLE sources DROP CONSTRAINT sources_provider_check;
ALTER TABLE sources ADD CONSTRAINT sources_provider_check CHECK (provider IN ('s3', 'smb', 'plugin'));
