package config

import "testing"

func TestResourceOwnershipDefaultsOverridesAndValidation(t *testing.T) {
	clearAuthEnvironment(t)
	t.Setenv(Prefix+"RESOURCE_OWNERSHIP", "")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	for _, owner := range cfg.Ownership() {
		if owner != "local" {
			t.Fatal("standalone defaults")
		}
	}
	for _, value := range []string{"member:both", "unknown:local", "member:control_plane"} {
		t.Setenv(Prefix+"RESOURCE_OWNERSHIP", value)
		if _, err := Load(); err == nil {
			t.Fatalf("accepted invalid ownership %q", value)
		}
	}
	t.Setenv(Prefix+"RESOURCE_OWNERSHIP", "member:local,organization_membership:local")
	t.Setenv(Prefix+"DEPLOYMENT_MODE", "managed")
	t.Setenv(Prefix+"PROVISIONING_HTTP_ADDRESS", ":8443")
	t.Setenv(Prefix+"PROVISIONING_TLS_CERT_FILE", "cert")
	t.Setenv(Prefix+"PROVISIONING_TLS_KEY_FILE", "key")
	t.Setenv(Prefix+"PROVISIONING_CLIENT_CA_FILE", "ca")
	t.Setenv(Prefix+"PROVISIONING_ALLOWED_CLIENT_URI_SANS", "spiffe://control.example/test")
	cfg, err = Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Ownership()["member"] != "local" || cfg.Ownership()["tenant"] != "control_plane" || !cfg.LocalAdministration() {
		t.Fatal("mixed policy")
	}
	cfg.Ownership()["tenant"] = "local"
	if cfg.Ownership()["tenant"] != "control_plane" {
		t.Fatal("mutable policy")
	}
	// Local teams are organization console resources; they never open platform
	// administration in a managed deployment.
	t.Setenv(Prefix+"RESOURCE_OWNERSHIP", "team:local,team_membership:local,webhook_subscription:local")
	cfg, err = Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Ownership()["team"] != "local" || cfg.Ownership()["team_membership"] != "local" || cfg.Ownership()["organization"] != "control_plane" || cfg.LocalAdministration() {
		t.Fatalf("team ownership: %v local administration=%t", cfg.Ownership(), cfg.LocalAdministration())
	}
}
