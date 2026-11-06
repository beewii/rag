-- An instance/feed identity independent of hostnames, process lifetime and API
-- prefixes. Clone it only for another replica of the same logical instance.
CREATE TABLE change_feed_identity (
    singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    id uuid NOT NULL DEFAULT gen_random_uuid()
);
INSERT INTO change_feed_identity DEFAULT VALUES;
REVOKE ALL ON change_feed_identity FROM PUBLIC, go_saas_app, go_saas_provisioner;
GRANT SELECT ON change_feed_identity TO go_saas_provisioner;
