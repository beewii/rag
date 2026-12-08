-- Instance-level settings of each plugin, shared by every tenant: a platform
-- plugin keeps its provider keys here. The host binds every read and write
-- to the plugin making it; plugins never reach the database themselves.
-- Secret values are sealed with AES-256-GCM by the application, with the
-- additional data instance|plugin|key.
CREATE TABLE plugin_instance_configs (
    plugin_name text PRIMARY KEY CHECK (plugin_name ~ '^[a-z][a-z0-9-]{0,62}$'),
    -- The host refuses a document above 64 KiB as sent; jsonb renders it
    -- with different spacing, so the size is not checked here.
    config      jsonb NOT NULL CHECK (jsonb_typeof(config) = 'object'),
    updated_at  timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE plugin_instance_secrets (
    plugin_name text NOT NULL CHECK (plugin_name ~ '^[a-z][a-z0-9-]{0,62}$'),
    key         text NOT NULL CHECK (key ~ '^[a-z][a-z0-9_.-]{0,62}$'),
    sealed      bytea NOT NULL,
    updated_at  timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (plugin_name, key)
);

REVOKE ALL ON plugin_instance_configs, plugin_instance_secrets FROM PUBLIC;
GRANT SELECT, INSERT, UPDATE, DELETE ON plugin_instance_configs, plugin_instance_secrets TO rag_app;
