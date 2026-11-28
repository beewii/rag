-- Tenant-scoped settings of each plugin. The host binds every read and write
-- to the plugin making it; plugins never reach the database themselves.
-- Secret values are sealed with AES-256-GCM by the application.
CREATE TABLE plugin_configs (
    tenant_id   uuid NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    plugin_name text NOT NULL CHECK (plugin_name ~ '^[a-z][a-z0-9-]{0,62}$'),
    -- The host refuses a document above 64 KiB as sent; jsonb renders it
    -- with different spacing, so the size is not checked here.
    config      jsonb NOT NULL CHECK (jsonb_typeof(config) = 'object'),
    updated_at  timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, plugin_name)
);

CREATE TABLE plugin_secrets (
    tenant_id   uuid NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    plugin_name text NOT NULL CHECK (plugin_name ~ '^[a-z][a-z0-9-]{0,62}$'),
    key         text NOT NULL CHECK (key ~ '^[a-z][a-z0-9_.-]{0,62}$'),
    sealed      bytea NOT NULL,
    updated_at  timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, plugin_name, key)
);

ALTER TABLE plugin_configs ENABLE ROW LEVEL SECURITY;
ALTER TABLE plugin_configs FORCE ROW LEVEL SECURITY;
ALTER TABLE plugin_secrets ENABLE ROW LEVEL SECURITY;
ALTER TABLE plugin_secrets FORCE ROW LEVEL SECURITY;
CREATE POLICY plugin_configs_tenant_policy ON plugin_configs
    USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);
CREATE POLICY plugin_secrets_tenant_policy ON plugin_secrets
    USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);

REVOKE ALL ON plugin_configs, plugin_secrets FROM PUBLIC;
GRANT SELECT, INSERT, UPDATE, DELETE ON plugin_configs, plugin_secrets TO rag_app;

-- Pending deletion of the tenant freezes its plugin settings. Owner-run
-- lifecycle functions and the purge cascade bypass this guard.
CREATE FUNCTION protect_deleted_plugin_settings() RETURNS trigger
LANGUAGE plpgsql SET search_path=pg_catalog AS $$
DECLARE item record;
BEGIN
    IF TG_OP='DELETE' THEN item:=OLD; ELSE item:=NEW; END IF;
    IF current_user <> 'rag' THEN
        PERFORM public.require_live_resource('tenant',item.tenant_id,item.tenant_id);
    END IF;
    RETURN item;
END $$;
REVOKE ALL ON FUNCTION protect_deleted_plugin_settings() FROM PUBLIC;
CREATE TRIGGER protect_deleted_resource BEFORE INSERT OR UPDATE OR DELETE ON plugin_configs FOR EACH ROW EXECUTE FUNCTION protect_deleted_plugin_settings();
CREATE TRIGGER protect_deleted_resource BEFORE INSERT OR UPDATE OR DELETE ON plugin_secrets FOR EACH ROW EXECUTE FUNCTION protect_deleted_plugin_settings();
