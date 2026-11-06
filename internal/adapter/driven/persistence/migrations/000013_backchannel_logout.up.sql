ALTER TABLE principals ADD COLUMN logout_at timestamptz;
CREATE INDEX session_handoffs_principal_idx ON session_handoffs(principal_id);

-- Only digests of issuer and jti are retained; raw tokens never enter storage.
CREATE TABLE logout_replays (
    issuer_hash bytea NOT NULL CHECK (octet_length(issuer_hash)=32),
    jti_hash bytea NOT NULL CHECK (octet_length(jti_hash)=32),
    expires_at timestamptz NOT NULL,
    PRIMARY KEY (issuer_hash, jti_hash)
);
CREATE INDEX logout_replays_expiry_idx ON logout_replays(expires_at);
GRANT SELECT, INSERT ON logout_replays TO go_saas_app;

CREATE FUNCTION purge_logout_replays() RETURNS void
LANGUAGE sql SECURITY DEFINER SET search_path=pg_catalog AS $$
    DELETE FROM public.logout_replays WHERE expires_at <= statement_timestamp();
$$;
REVOKE ALL ON FUNCTION purge_logout_replays() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION purge_logout_replays() TO go_saas_app, go_saas_webhook;
