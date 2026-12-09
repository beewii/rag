-- What the platform offers each tenant plugin to: every tenant, or the
-- tenants listed in plugin_offer_tenants. Revision counts the changes, so a
-- change made from a stale view is refused. These rows are platform data,
-- like plugin_role_grants: no tenant reads or writes them.
CREATE TABLE plugin_offers (
    plugin_name  text PRIMARY KEY CHECK (plugin_name ~ '^[a-z][a-z0-9-]{0,62}$'),
    all_tenants  boolean NOT NULL,
    revision     bigint NOT NULL CHECK (revision > 0),
    updated_by   uuid REFERENCES principals (id) ON DELETE SET NULL,
    updated_at   timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE plugin_offer_tenants (
    plugin_name text NOT NULL REFERENCES plugin_offers (plugin_name) ON DELETE CASCADE,
    tenant_id   uuid NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    PRIMARY KEY (plugin_name, tenant_id)
);
CREATE INDEX plugin_offer_tenants_tenant_idx ON plugin_offer_tenants (tenant_id);

REVOKE ALL ON plugin_offers, plugin_offer_tenants FROM PUBLIC;
GRANT SELECT, INSERT, UPDATE ON plugin_offers TO rag_app;
GRANT SELECT, INSERT, DELETE ON plugin_offer_tenants TO rag_app;

-- One row per tenant that enabled a plugin once; disabling keeps it, so a
-- purge still tells that plugin. A plugin without a row is off.
CREATE TABLE plugin_activations (
    tenant_id   uuid NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    plugin_name text NOT NULL CHECK (plugin_name ~ '^[a-z][a-z0-9-]{0,62}$'),
    enabled     boolean NOT NULL,
    updated_at  timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, plugin_name)
);
CREATE INDEX plugin_activations_plugin_idx ON plugin_activations (plugin_name) WHERE enabled;

-- The activation audit, identifiers only, apart from tenancy_events. The
-- actor is the tenant member who enabled or disabled the plugin, or the
-- platform principal whose offer withdrew it.
CREATE TABLE plugin_activation_events (
    id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id   uuid NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    plugin_name text NOT NULL CHECK (plugin_name ~ '^[a-z][a-z0-9-]{0,62}$'),
    action      text NOT NULL CHECK (action IN ('enabled', 'disabled', 'withdrawn')),
    actor_id    uuid NOT NULL,
    occurred_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX plugin_activation_events_tenant_idx ON plugin_activation_events (tenant_id, occurred_at DESC, id);

ALTER TABLE plugin_activations ENABLE ROW LEVEL SECURITY;
ALTER TABLE plugin_activations FORCE ROW LEVEL SECURITY;
ALTER TABLE plugin_activation_events ENABLE ROW LEVEL SECURITY;
ALTER TABLE plugin_activation_events FORCE ROW LEVEL SECURITY;
CREATE POLICY plugin_activations_tenant_policy ON plugin_activations
    USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);
CREATE POLICY plugin_activation_events_tenant_policy ON plugin_activation_events
    USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);
-- The owner-run functions below list the tenants of a plugin, outside any
-- tenant context.
CREATE POLICY plugin_activations_owner_unscoped_select_policy ON plugin_activations
    FOR SELECT TO rag
    USING (NULLIF(current_setting('app.tenant_id', true), '') IS NULL);

REVOKE ALL ON plugin_activations, plugin_activation_events FROM PUBLIC;
GRANT SELECT, INSERT, UPDATE ON plugin_activations TO rag_app;
GRANT SELECT, INSERT ON plugin_activation_events TO rag_app;

-- Pending deletion of the tenant freezes its activations, as it freezes its
-- plugin settings; the purge cascade runs as the owner and bypasses it.
CREATE TRIGGER protect_deleted_resource BEFORE INSERT OR UPDATE OR DELETE ON plugin_activations FOR EACH ROW EXECUTE FUNCTION protect_deleted_plugin_settings();
CREATE TRIGGER protect_deleted_resource BEFORE INSERT OR UPDATE OR DELETE ON plugin_activation_events FOR EACH ROW EXECUTE FUNCTION protect_deleted_plugin_settings();

-- The tenants that enabled a plugin, offered or not: an offer change reads
-- them to turn the plugin off where it no longer reaches.
CREATE FUNCTION plugin_enabled_tenants(plugin text) RETURNS SETOF uuid
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog AS $$
    SELECT a.tenant_id FROM public.plugin_activations a
    WHERE a.plugin_name = plugin AND a.enabled
      AND NULLIF(current_setting('app.tenant_id', true), '') IS NULL
    ORDER BY a.tenant_id
$$;
REVOKE ALL ON FUNCTION plugin_enabled_tenants(text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION plugin_enabled_tenants(text) TO rag_app;

-- The tenants a plugin serves, enabled and offered, for the plugin the
-- session role rag_plugin_<name> belongs to. The read views of the plugins
-- filter by it; no role may run it until those roles exist.
CREATE FUNCTION plugin_activated_tenants() RETURNS SETOF uuid
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog AS $$
    SELECT a.tenant_id FROM public.plugin_activations a
    JOIN public.plugin_offers o ON o.plugin_name = a.plugin_name
    WHERE a.enabled
      AND a.plugin_name = substring(session_user::text FROM '^rag_plugin_([a-z][a-z0-9-]{0,62})$')
      AND NULLIF(current_setting('app.tenant_id', true), '') IS NULL
      AND (o.all_tenants OR EXISTS (SELECT 1 FROM public.plugin_offer_tenants t
          WHERE t.plugin_name = a.plugin_name AND t.tenant_id = a.tenant_id))
    ORDER BY a.tenant_id
$$;
REVOKE ALL ON FUNCTION plugin_activated_tenants() FROM PUBLIC;
