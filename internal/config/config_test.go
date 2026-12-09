package config

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"
)

var authEnvironmentKeys = []string{
	"AUTH_GITHUB_CLIENT_ID",
	"AUTH_GITHUB_CLIENT_SECRET",
	"AUTH_GOOGLE_CLIENT_ID",
	"AUTH_GOOGLE_CLIENT_SECRET",
	"AUTH_OIDC_ISSUER_URL",
	"AUTH_OIDC_CLIENT_ID",
	"AUTH_OIDC_CLIENT_SECRET",
	"AUTH_OIDC_SCOPES",
	"AUTH_OIDC_PROVIDER_NAME",
	"AUTH_REQUEST_TTL",
	"AUTH_HANDOFF_TTL",
	"AUTH_DISCOVERY_TIMEOUT",
	"AUTH_PROVIDER_TIMEOUT",
	"AUTH_RATE_LIMIT_PER_CLIENT",
	"AUTH_RATE_LIMIT_GLOBAL",
	"TRUSTED_PROXIES",
	"PROVISIONING_RATE_LIMIT_PER_URI",
	"PROVISIONING_RATE_LIMIT_WINDOW",
	"API_AUDIENCE",
	"API_RATE_LIMIT_PER_MEMBER",
	"API_RATE_LIMIT_WINDOW",
	"API_MAX_BODY_BYTES",
	"CONSOLE_URL",
	"CHAT_URL",
	"SOURCE_URL",
}

func TestSourceURLValidation(t *testing.T) {
	longPath := "https://git.example.com/"
	atLimit := longPath + strings.Repeat("a", maxApplicationURLLength-len(longPath))
	for _, tt := range []struct {
		name        string
		environment Environment
		value       string
		wantErr     string
	}{
		{name: "empty in development", environment: Development},
		{name: "empty in production", environment: Production, wantErr: "required outside development"},
		{name: "https with path and query", environment: Production, value: "https://git.example.com/rag?ref=v1&x=2"},
		{name: "https in development", environment: Development, value: "https://git.example.com/rag"},
		{name: "at the length limit", environment: Production, value: atLimit},
		{name: "over the length limit", environment: Production, value: atLimit + "a", wantErr: "at most 2048"},
		{name: "relative", environment: Development, value: "/source", wantErr: "absolute https"},
		{name: "scheme relative", environment: Development, value: "//git.example.com/rag", wantErr: "absolute https"},
		{name: "http", environment: Development, value: "http://git.example.com/rag", wantErr: "absolute https"},
		{name: "credentials", environment: Production, value: "https://user:pass@git.example.com/rag", wantErr: "absolute https"},
		{name: "fragment", environment: Production, value: "https://git.example.com/rag#readme", wantErr: "absolute https"},
		{name: "bare fragment marker", environment: Production, value: "https://git.example.com/rag#", wantErr: "absolute https"},
		{name: "surrounding whitespace", environment: Production, value: "https://git.example.com/rag ", wantErr: "absolute https"},
		{name: "no host", environment: Production, value: "https:///rag", wantErr: "absolute https"},
		{name: "port without host", environment: Production, value: "https://:443/rag", wantErr: "absolute https"},
		{name: "explicit port", environment: Production, value: "https://git.example.com:8443/rag"},
		{name: "port zero", environment: Production, value: "https://git.example.com:0/rag", wantErr: "absolute https"},
		{name: "port out of range", environment: Production, value: "https://git.example.com:65536/rag", wantErr: "absolute https"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			errs := validateSourceURL(tt.value, tt.environment)
			if tt.wantErr == "" {
				if len(errs) != 0 {
					t.Fatalf("validateSourceURL(%q) = %v, want no error", tt.value, errs)
				}
				return
			}
			if len(errs) != 1 || !strings.Contains(errs[0].Error(), tt.wantErr) {
				t.Fatalf("validateSourceURL(%q) = %v, want %q", tt.value, errs, tt.wantErr)
			}
			if tt.value != "" && strings.Contains(errs[0].Error(), tt.value) {
				t.Fatalf("error echoes the configured value: %v", errs[0])
			}
		})
	}
}

func TestPluginsConfigurationDefaults(t *testing.T) {
	clearAuthEnvironment(t)
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.PluginsDir != "" || cfg.PluginsStartTimeout != 10*time.Second || cfg.PluginsRestartCooldown != 30*time.Second || cfg.PluginsMemLimit != "" {
		t.Fatalf("plugins defaults = %q %s %s %q", cfg.PluginsDir, cfg.PluginsStartTimeout, cfg.PluginsRestartCooldown, cfg.PluginsMemLimit)
	}
	if cfg.PluginsEventTimeout != 10*time.Second || cfg.PluginsEventMaxAttempts != 8 || cfg.PluginsSlotTimeout != 500*time.Millisecond {
		t.Fatalf("plugin event and slot defaults = %s %d %s", cfg.PluginsEventTimeout, cfg.PluginsEventMaxAttempts, cfg.PluginsSlotTimeout)
	}
}

func TestPluginsEventAndSlotBounds(t *testing.T) {
	clearAuthEnvironment(t)
	base, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name  string
		set   func(*Config)
		valid bool
	}{
		{"event timeout at minimum", func(c *Config) { c.PluginsEventTimeout = time.Second }, true},
		{"event timeout at maximum", func(c *Config) { c.PluginsEventTimeout = 2 * time.Minute }, true},
		{"event timeout zero", func(c *Config) { c.PluginsEventTimeout = 0 }, false},
		{"event timeout too long", func(c *Config) { c.PluginsEventTimeout = 2*time.Minute + time.Second }, false},
		{"one attempt", func(c *Config) { c.PluginsEventMaxAttempts = 1 }, true},
		{"hundred attempts", func(c *Config) { c.PluginsEventMaxAttempts = 100 }, true},
		{"zero attempts", func(c *Config) { c.PluginsEventMaxAttempts = 0 }, false},
		{"too many attempts", func(c *Config) { c.PluginsEventMaxAttempts = 101 }, false},
		{"slot timeout at minimum", func(c *Config) { c.PluginsSlotTimeout = 50 * time.Millisecond }, true},
		{"slot timeout at maximum", func(c *Config) { c.PluginsSlotTimeout = 5 * time.Second }, true},
		{"slot timeout too short", func(c *Config) { c.PluginsSlotTimeout = 49 * time.Millisecond }, false},
		{"slot timeout too long", func(c *Config) { c.PluginsSlotTimeout = 5*time.Second + 1 }, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			cfg := base
			test.set(&cfg)
			if err := cfg.Validate(); (err == nil) != test.valid {
				t.Fatalf("Validate() error = %v, want valid %t", err, test.valid)
			}
		})
	}
}

func TestPluginsEventSettingsReadTheEnvironment(t *testing.T) {
	clearAuthEnvironment(t)
	t.Setenv("RAG_PLUGINS_EVENT_TIMEOUT", "30s")
	t.Setenv("RAG_PLUGINS_EVENT_MAX_ATTEMPTS", "3")
	t.Setenv("RAG_PLUGINS_SLOT_TIMEOUT", "1s")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.PluginsEventTimeout != 30*time.Second || cfg.PluginsEventMaxAttempts != 3 || cfg.PluginsSlotTimeout != time.Second {
		t.Fatalf("settings = %s %d %s", cfg.PluginsEventTimeout, cfg.PluginsEventMaxAttempts, cfg.PluginsSlotTimeout)
	}
	t.Setenv("RAG_PLUGINS_EVENT_MAX_ATTEMPTS", "many")
	if _, err := Load(); err == nil {
		t.Fatal("a malformed attempt count was accepted")
	}
}

// The environment cannot carry NUL, but Validate also guards a Config built
// in code.
func TestPluginsDirectoryRejectsNUL(t *testing.T) {
	clearAuthEnvironment(t)
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	cfg.PluginsDir = "/opt/\x00plugins"
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "plugins directory") {
		t.Fatalf("Validate() error = %v", err)
	}
}

func TestPluginsSecretKeyBytes(t *testing.T) {
	if key := (Config{}).PluginsSecretKeyBytes(); key != nil {
		t.Fatalf("empty key = %v", key)
	}
	if key := (Config{PluginsSecretKey: "AQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQE="}).PluginsSecretKeyBytes(); len(key) != 32 || key[0] != 1 {
		t.Fatalf("decoded key = %v", key)
	}
}

func TestPluginsConfigurationBounds(t *testing.T) {
	for _, tt := range []struct {
		key, value string
		valid      bool
	}{
		{"PLUGINS_DIR", "/opt/plugins", true},
		{"PLUGINS_DIR", " /opt/plugins", false},
		{"PLUGINS_START_TIMEOUT", "1s", true},
		{"PLUGINS_START_TIMEOUT", "2m", true},
		{"PLUGINS_START_TIMEOUT", "999ms", false},
		{"PLUGINS_START_TIMEOUT", "2m1s", false},
		{"PLUGINS_RESTART_COOLDOWN", "1s", true},
		{"PLUGINS_RESTART_COOLDOWN", "1h", true},
		{"PLUGINS_RESTART_COOLDOWN", "0s", false},
		{"PLUGINS_RESTART_COOLDOWN", "1h1s", false},
		{"PLUGINS_MEM_LIMIT", "512MiB", true},
		{"PLUGINS_MEM_LIMIT", "1GiB", true},
		{"PLUGINS_MEM_LIMIT", "1024", true},
		{"PLUGINS_MEM_LIMIT", "10B", true},
		{"PLUGINS_MEM_LIMIT", "0", false},
		{"PLUGINS_MEM_LIMIT", "01MiB", false},
		{"PLUGINS_MEM_LIMIT", "512MB", false},
		{"PLUGINS_MEM_LIMIT", "1.5GiB", false},
		{"PLUGINS_MEM_LIMIT", "512 MiB", false},
		{"PLUGINS_SECRET_KEY", "AQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQE=", true},
		{"PLUGINS_SECRET_KEY", "AQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQ==", false},
		{"PLUGINS_SECRET_KEY", "-_v7-_v7-_v7-_v7-_v7-_v7-_v7-_v7-_v7-_v7-_s=", false},
		{"PLUGINS_SECRET_KEY", "not base64", false},
		{"PLUGINS_MEM_LIMIT", "8388607TiB", true},
		{"PLUGINS_MEM_LIMIT", "8388608TiB", false},
		{"PLUGINS_MEM_LIMIT", "9223372036854775808", false},
	} {
		t.Run(tt.key+"="+tt.value, func(t *testing.T) {
			clearAuthEnvironment(t)
			t.Setenv(Prefix+tt.key, tt.value)
			_, err := Load()
			if tt.valid && err != nil {
				t.Fatalf("Load() error = %v", err)
			}
			if !tt.valid && (err == nil || !strings.Contains(err.Error(), "plugins")) {
				t.Fatalf("Load() error = %v, want a plugins validation error", err)
			}
		})
	}
}

func TestLoadRequiresSourceURLInProduction(t *testing.T) {
	clearAuthEnvironment(t)
	t.Setenv(Prefix+"ENVIRONMENT", "production")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "source code URL is required outside development") {
		t.Fatalf("Load() error = %v, want the source code URL requirement", err)
	}
}

func TestWebhookConfigurationBounds(t *testing.T) {
	for name, value := range map[string]string{
		"WEBHOOK_POLL_INTERVAL": "0s", "WEBHOOK_TIMEOUT": "61s", "WEBHOOK_LEASE": "10s",
		"WEBHOOK_MAX_ATTEMPTS": "101", "WEBHOOK_DELIVERY_LIFETIME": "30s", "WEBHOOK_DELIVERY_RETENTION": "0s",
		"CHANGE_AUDIT_RETENTION": "0s", "CHANGE_PUBLICATION_RETENTION": "0s", "WEBHOOK_CA_FILE": " bad.pem ",
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(Prefix+name, value)
			if _, err := Load(); err == nil {
				t.Fatal("invalid webhook setting accepted")
			}
		})
	}
}

func clearAuthEnvironment(t *testing.T) {
	t.Helper()
	for _, key := range authEnvironmentKeys {
		t.Setenv(Prefix+key, "")
	}
}

func TestLoadDefaultsAllowNoProvider(t *testing.T) {
	clearAuthEnvironment(t)
	t.Setenv(Prefix+"ENVIRONMENT", "")
	t.Setenv(Prefix+"HTTP_ADDRESS", "")
	t.Setenv(Prefix+"DATABASE_URL", "")
	t.Setenv(Prefix+"DATABASE_MIGRATION_URL", "")
	t.Setenv(Prefix+"PROVISIONING_DATABASE_URL", "")
	t.Setenv(Prefix+"DATABASE_MAX_CONNS", "")
	t.Setenv(Prefix+"DATABASE_AUTO_MIGRATE", "")
	t.Setenv(Prefix+"LOG_LEVEL", "")
	t.Setenv(Prefix+"SHUTDOWN_TIMEOUT", "")
	t.Setenv(Prefix+"BASE_URL", "")
	t.Setenv(Prefix+"SESSION_TTL", "")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}

	if cfg.Environment != Development || cfg.DeploymentMode != DeploymentStandalone || cfg.HTTPAddress != ":8080" {
		t.Errorf("unexpected runtime defaults: %+v", cfg)
	}
	if cfg.LogLevel != slog.LevelInfo || cfg.ShutdownTimeout != 10*time.Second {
		t.Errorf("unexpected logging defaults: %+v", cfg)
	}
	if cfg.DatabaseMaxConns != 0 || !cfg.Automigrate {
		t.Errorf("unexpected database defaults: %+v", cfg)
	}
	if cfg.BaseURL != "http://localhost:8080" || cfg.SessionTTL != 336*time.Hour || cfg.DefaultLocale != "en" {
		t.Errorf("unexpected HTTP/session defaults: %+v", cfg)
	}
	if cfg.GitHubEnabled() || cfg.GoogleEnabled() || cfg.OIDCEnabled() {
		t.Errorf("no provider should be enabled by default: %+v", cfg)
	}
	if cfg.AuthRequestTTL != 10*time.Minute || cfg.AuthHandoffTTL != time.Minute || cfg.AuthDiscoveryTimeout != 10*time.Second || cfg.AuthProviderTimeout != 15*time.Second {
		t.Errorf("unexpected auth defaults: %+v", cfg)
	}
	if cfg.ProvisioningRateLimitPerURI != 600 || cfg.ProvisioningRateLimitWindow != time.Minute {
		t.Error("unexpected provisioning rate-limit defaults")
	}
	if cfg.AuthRateLimitPerClient != 30 || cfg.AuthRateLimitGlobal != 6000 {
		t.Errorf("unexpected auth rate-limit defaults: %+v", cfg)
	}
	if !slices.Equal(cfg.AuthOIDCScopes, []string{"openid", "profile", "email"}) || cfg.AuthOIDCProviderName != "OpenID Connect" {
		t.Errorf("unexpected generic OIDC defaults: %+v", cfg)
	}
}

func TestLoadProviderCombinations(t *testing.T) {
	tests := []struct {
		name       string
		values     map[string]string
		wantGitHub bool
		wantGoogle bool
		wantOIDC   bool
	}{
		{name: "none"},
		{name: "GitHub only", values: map[string]string{
			"AUTH_GITHUB_CLIENT_ID": "github-id", "AUTH_GITHUB_CLIENT_SECRET": "github-secret",
		}, wantGitHub: true},
		{name: "Google only", values: map[string]string{
			"AUTH_GOOGLE_CLIENT_ID": "google-id", "AUTH_GOOGLE_CLIENT_SECRET": "google-secret",
		}, wantGoogle: true},
		{name: "OIDC only", values: map[string]string{
			"AUTH_OIDC_ISSUER_URL": "https://idp.example.com", "AUTH_OIDC_CLIENT_ID": "oidc-id", "AUTH_OIDC_CLIENT_SECRET": "oidc-secret",
		}, wantOIDC: true},
		{name: "all", values: map[string]string{
			"AUTH_GITHUB_CLIENT_ID": "github-id", "AUTH_GITHUB_CLIENT_SECRET": "github-secret",
			"AUTH_GOOGLE_CLIENT_ID": "google-id", "AUTH_GOOGLE_CLIENT_SECRET": "google-secret",
			"AUTH_OIDC_ISSUER_URL": "https://idp.example.com", "AUTH_OIDC_CLIENT_ID": "oidc-id", "AUTH_OIDC_CLIENT_SECRET": "oidc-secret",
		}, wantGitHub: true, wantGoogle: true, wantOIDC: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clearAuthEnvironment(t)
			for key, value := range tt.values {
				t.Setenv(Prefix+key, value)
			}
			cfg, err := Load()
			if err != nil {
				t.Fatalf("Load() error = %v", err)
			}
			if cfg.GitHubEnabled() != tt.wantGitHub || cfg.GoogleEnabled() != tt.wantGoogle || cfg.OIDCEnabled() != tt.wantOIDC {
				t.Errorf("enabled providers = GitHub %v, Google %v, OIDC %v", cfg.GitHubEnabled(), cfg.GoogleEnabled(), cfg.OIDCEnabled())
			}
		})
	}
}

func TestLoadRejectsPartialProviderConfiguration(t *testing.T) {
	tests := []struct {
		name  string
		key   string
		value string
	}{
		{name: "GitHub ID only", key: "AUTH_GITHUB_CLIENT_ID", value: "github-id"},
		{name: "GitHub secret only", key: "AUTH_GITHUB_CLIENT_SECRET", value: "github-secret"},
		{name: "Google ID only", key: "AUTH_GOOGLE_CLIENT_ID", value: "google-id"},
		{name: "Google secret only", key: "AUTH_GOOGLE_CLIENT_SECRET", value: "google-secret"},
		{name: "OIDC issuer only", key: "AUTH_OIDC_ISSUER_URL", value: "https://idp.example.com"},
		{name: "OIDC ID only", key: "AUTH_OIDC_CLIENT_ID", value: "oidc-id"},
		{name: "OIDC secret only", key: "AUTH_OIDC_CLIENT_SECRET", value: "oidc-secret"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clearAuthEnvironment(t)
			t.Setenv(Prefix+tt.key, tt.value)
			if _, err := Load(); err == nil {
				t.Fatal("Load() error = nil, want partial-pair validation error")
			}
		})
	}
}

func TestLoadOverrides(t *testing.T) {
	clearAuthEnvironment(t)
	t.Setenv(Prefix+"ENVIRONMENT", "production")
	t.Setenv(Prefix+"HTTP_ADDRESS", "127.0.0.1:9000")
	t.Setenv(Prefix+"DATABASE_URL", "postgresql://user:pass@db.example/app?sslmode=verify-full")
	t.Setenv(Prefix+"DATABASE_MIGRATION_URL", "postgresql://owner:pass@db.example/app?sslmode=verify-full")
	t.Setenv(Prefix+"PROVISIONING_DATABASE_URL", "postgresql://provisioner:pass@db.example/app?sslmode=verify-full")
	t.Setenv(Prefix+"WEBHOOK_DATABASE_URL", "postgres://webhook:pass@db.example/app?sslmode=verify-full")
	t.Setenv(Prefix+"DATABASE_MAX_CONNS", "16")
	t.Setenv(Prefix+"DATABASE_AUTO_MIGRATE", "false")
	t.Setenv(Prefix+"LOG_LEVEL", "debug")
	t.Setenv(Prefix+"SHUTDOWN_TIMEOUT", "25s")
	t.Setenv(Prefix+"BASE_URL", "https://app.example.com/")
	t.Setenv(Prefix+"SESSION_TTL", "24h")
	t.Setenv(Prefix+"DEFAULT_LOCALE", "fr")
	t.Setenv(Prefix+"SOURCE_URL", "https://git.example.com/rag/tree/v1.2.3?a=1&b=2")
	t.Setenv(Prefix+"AUTH_OIDC_ISSUER_URL", "https://accounts.example.com")
	t.Setenv(Prefix+"AUTH_OIDC_CLIENT_ID", "client-id")
	t.Setenv(Prefix+"AUTH_OIDC_CLIENT_SECRET", "client-secret")
	t.Setenv(Prefix+"AUTH_OIDC_SCOPES", "openid,email")
	t.Setenv(Prefix+"AUTH_OIDC_PROVIDER_NAME", "Example SSO")
	t.Setenv(Prefix+"AUTH_REQUEST_TTL", "2m")
	t.Setenv(Prefix+"AUTH_HANDOFF_TTL", "30s")
	t.Setenv(Prefix+"AUTH_DISCOVERY_TIMEOUT", "3s")
	t.Setenv(Prefix+"AUTH_PROVIDER_TIMEOUT", "4s")
	t.Setenv(Prefix+"AUTH_RATE_LIMIT_PER_CLIENT", "12")
	t.Setenv(Prefix+"AUTH_RATE_LIMIT_GLOBAL", "1200")
	t.Setenv(Prefix+"PROVISIONING_RATE_LIMIT_PER_URI", "10")
	t.Setenv(Prefix+"PROVISIONING_RATE_LIMIT_WINDOW", "2s")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.ProvisioningRateLimitPerURI != 10 || cfg.ProvisioningRateLimitWindow != 2*time.Second {
		t.Error("provisioning rate-limit overrides were not loaded")
	}
	if cfg.DefaultLocale != "fr" {
		t.Errorf("default locale=%q", cfg.DefaultLocale)
	}
	if cfg.SourceURL != "https://git.example.com/rag/tree/v1.2.3?a=1&b=2" {
		t.Errorf("source URL=%q", cfg.SourceURL)
	}
	if cfg.Environment != Production || cfg.HTTPAddress != "127.0.0.1:9000" || cfg.Automigrate {
		t.Fatalf("unexpected runtime config: %+v", cfg)
	}
	if cfg.LogLevel != slog.LevelDebug || cfg.ShutdownTimeout != 25*time.Second || cfg.DatabaseMaxConns != 16 {
		t.Fatalf("unexpected operational config: %+v", cfg)
	}
	if cfg.AuthOIDCIssuerURL != "https://accounts.example.com" || cfg.AuthOIDCProviderName != "Example SSO" {
		t.Fatalf("unexpected provider config: %+v", cfg)
	}
	if !slices.Equal(cfg.AuthOIDCScopes, []string{"openid", "email"}) || cfg.AuthRequestTTL != 2*time.Minute || cfg.AuthHandoffTTL != 30*time.Second || cfg.AuthDiscoveryTimeout != 3*time.Second || cfg.AuthProviderTimeout != 4*time.Second || cfg.AuthRateLimitPerClient != 12 || cfg.AuthRateLimitGlobal != 1200 {
		t.Fatalf("unexpected auth config: %+v", cfg)
	}
}

func TestAuthRedirectURL(t *testing.T) {
	want := map[string]string{"oidc": "/oidc/callback", "google": "/oidc/google/callback", "github": "/oauth/github/callback"}
	for provider, path := range want {
		for _, baseURL := range []string{"https://app.example.com", "https://app.example.com/"} {
			if got := (Config{BaseURL: baseURL}).AuthRedirectURL(provider); got != "https://app.example.com"+path {
				t.Errorf("AuthRedirectURL(%q) = %q", provider, got)
			}
		}
	}
}

func TestLegacyOIDCVariablesAreIgnored(t *testing.T) {
	clearAuthEnvironment(t)
	t.Setenv(Prefix+"OIDC_ISSUER_URL", "https://legacy.example.com")
	t.Setenv(Prefix+"OIDC_CLIENT_ID", "legacy-id")
	t.Setenv(Prefix+"OIDC_CLIENT_SECRET", "legacy-secret")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.OIDCEnabled() {
		t.Fatal("legacy RAG_OIDC_* variables must not enable a provider")
	}
}

func TestLoadRejectsInvalidValues(t *testing.T) {
	tests := []struct {
		name   string
		values map[string]string
	}{
		{name: "environment", values: map[string]string{"ENVIRONMENT": "staging"}},
		{name: "database scheme", values: map[string]string{"DATABASE_URL": "mysql://localhost/app"}},
		{name: "shutdown timeout", values: map[string]string{"SHUTDOWN_TIMEOUT": "0s"}},
		{name: "database max conns", values: map[string]string{"DATABASE_MAX_CONNS": "-1"}},
		{name: "base URL relative", values: map[string]string{"BASE_URL": "/app"}},
		{name: "base URL path", values: map[string]string{"BASE_URL": "https://app.example.com/app"}},
		{name: "base URL IP address", values: map[string]string{"BASE_URL": "http://127.0.0.1:8080"}},
		{name: "base URL non-ASCII hostname", values: map[string]string{"BASE_URL": "https://auth.exämple.com"}},
		{name: "session TTL", values: map[string]string{"SESSION_TTL": "0s"}},
		{name: "unsupported default locale", values: map[string]string{"DEFAULT_LOCALE": "de"}},
		{name: "non-canonical default locale", values: map[string]string{"DEFAULT_LOCALE": "FR"}},
		{name: "OIDC issuer relative", values: map[string]string{
			"AUTH_OIDC_ISSUER_URL": "/issuer", "AUTH_OIDC_CLIENT_ID": "id", "AUTH_OIDC_CLIENT_SECRET": "secret",
		}},
		{name: "OIDC scopes", values: map[string]string{
			"AUTH_OIDC_ISSUER_URL": "https://idp.example.com", "AUTH_OIDC_CLIENT_ID": "id", "AUTH_OIDC_CLIENT_SECRET": "secret", "AUTH_OIDC_SCOPES": "profile,email",
		}},
		{name: "OIDC provider name", values: map[string]string{
			"AUTH_OIDC_ISSUER_URL": "https://idp.example.com", "AUTH_OIDC_CLIENT_ID": "id", "AUTH_OIDC_CLIENT_SECRET": "secret", "AUTH_OIDC_PROVIDER_NAME": " ",
		}},
		{name: "request TTL", values: map[string]string{"AUTH_REQUEST_TTL": "0s"}},
		{name: "handoff TTL", values: map[string]string{"AUTH_HANDOFF_TTL": "0s"}},
		{name: "excessive handoff TTL", values: map[string]string{"AUTH_HANDOFF_TTL": "61s"}},
		{name: "discovery timeout", values: map[string]string{"AUTH_DISCOVERY_TIMEOUT": "-1s"}},
		{name: "excessive discovery timeout", values: map[string]string{"AUTH_DISCOVERY_TIMEOUT": "61s"}},
		{name: "provider timeout", values: map[string]string{"AUTH_PROVIDER_TIMEOUT": "0s"}},
		{name: "excessive provider timeout", values: map[string]string{"AUTH_PROVIDER_TIMEOUT": "61s"}},
		{name: "per-client rate limit", values: map[string]string{"AUTH_RATE_LIMIT_PER_CLIENT": "0"}},
		{name: "global below per-client rate limit", values: map[string]string{"AUTH_RATE_LIMIT_PER_CLIENT": "10", "AUTH_RATE_LIMIT_GLOBAL": "9"}},
		{name: "provisioning rate zero budget", values: map[string]string{"PROVISIONING_RATE_LIMIT_PER_URI": "0"}},
		{name: "provisioning rate negative budget", values: map[string]string{"PROVISIONING_RATE_LIMIT_PER_URI": "-1"}},
		{name: "provisioning rate invalid budget", values: map[string]string{"PROVISIONING_RATE_LIMIT_PER_URI": "oops"}},
		{name: "provisioning rate zero window", values: map[string]string{"PROVISIONING_RATE_LIMIT_WINDOW": "0s"}},
		{name: "provisioning rate negative window", values: map[string]string{"PROVISIONING_RATE_LIMIT_WINDOW": "-1s"}},
		{name: "provisioning rate short window", values: map[string]string{"PROVISIONING_RATE_LIMIT_WINDOW": "999ms"}},
		{name: "provisioning rate long window", values: map[string]string{"PROVISIONING_RATE_LIMIT_WINDOW": "61s"}},
		{name: "provisioning rate invalid window", values: map[string]string{"PROVISIONING_RATE_LIMIT_WINDOW": "oops"}},
		{name: "trusted proxy hostname", values: map[string]string{"TRUSTED_PROXIES": "proxy.internal"}},
		{name: "trusted proxy prefix", values: map[string]string{"TRUSTED_PROXIES": "10.0.0.0/33"}},
		{name: "console URL relative", values: map[string]string{"CONSOLE_URL": "/console"}},
		{name: "console URL scheme", values: map[string]string{"CONSOLE_URL": "ftp://console.example.com"}},
		{name: "console URL credentials", values: map[string]string{"CONSOLE_URL": "https://user:pass@console.example.com"}},
		{name: "console URL query", values: map[string]string{"CONSOLE_URL": "https://console.example.com/?tenant=a"}},
		{name: "chat URL fragment", values: map[string]string{"CHAT_URL": "https://chat.example.com/#top"}},
		{name: "chat URL too long", values: map[string]string{"CHAT_URL": "https://chat.example.com/" + strings.Repeat("a", 2048)}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clearAuthEnvironment(t)
			for key, value := range tt.values {
				t.Setenv(Prefix+key, value)
			}
			if _, err := Load(); err == nil {
				t.Fatal("Load() error = nil, want validation error")
			} else if strings.TrimSpace(err.Error()) == "" {
				t.Fatal("validation error is empty")
			}
		})
	}
}

func TestLoadRejectsInsecureProductionTransport(t *testing.T) {
	tests := []struct {
		name    string
		values  map[string]string
		wantErr string
	}{
		{name: "HTTP base URL", values: map[string]string{"BASE_URL": "http://app.example.com"}, wantErr: "production base URL must use https"},
		{name: "disabled database TLS", values: map[string]string{"DATABASE_URL": "postgres://user:pass@db.example/app?sslmode=disable"}, wantErr: "must set sslmode=verify-full"},
		{name: "unencrypted OIDC issuer", values: map[string]string{
			"AUTH_OIDC_ISSUER_URL": "http://idp.example.com", "AUTH_OIDC_CLIENT_ID": "id", "AUTH_OIDC_CLIENT_SECRET": "secret",
		}, wantErr: "production OIDC issuer URL must use https"},
		{name: "SMTP authentication without STARTTLS", values: map[string]string{
			"SMTP_USERNAME": "mailer", "SMTP_PASSWORD": "secret", "SMTP_STARTTLS": "false",
		}, wantErr: "production SMTP authentication requires STARTTLS"},
		{name: "HTTP console URL", values: map[string]string{"CONSOLE_URL": "http://console.example.com"}, wantErr: "production console URL must use https"},
		{name: "HTTP chat URL", values: map[string]string{"CHAT_URL": "http://chat.example.com"}, wantErr: "production chat URL must use https"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clearAuthEnvironment(t)
			t.Setenv(Prefix+"ENVIRONMENT", "production")
			t.Setenv(Prefix+"BASE_URL", "https://app.example.com")
			t.Setenv(Prefix+"DATABASE_URL", "postgres://user:pass@db.example/app?sslmode=verify-full")
			t.Setenv(Prefix+"DATABASE_MIGRATION_URL", "postgres://owner:pass@db.example/app?sslmode=verify-full")
			t.Setenv(Prefix+"PROVISIONING_DATABASE_URL", "postgres://provisioner:pass@db.example/app?sslmode=verify-full")
			t.Setenv(Prefix+"WEBHOOK_DATABASE_URL", "postgres://webhook:pass@db.example/app?sslmode=verify-full")
			t.Setenv(Prefix+"SOURCE_URL", "https://git.example.com/rag")
			for key, value := range tt.values {
				t.Setenv(Prefix+key, value)
			}
			if _, err := Load(); err == nil || !strings.Contains(err.Error(), tt.wantErr) || strings.Contains(err.Error(), "source code URL") {
				t.Fatalf("Load() error = %v, want only %q", err, tt.wantErr)
			}
		})
	}
}

func TestTrustedProxyPrefixes(t *testing.T) {
	clearAuthEnvironment(t)
	t.Setenv(Prefix+"TRUSTED_PROXIES", "10.0.0.7, 192.168.1.9/16,fd00::/8,::ffff:10.0.0.8")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	prefixes, err := cfg.TrustedProxyPrefixes()
	if err != nil {
		t.Fatalf("TrustedProxyPrefixes() error = %v", err)
	}
	got := make([]string, 0, len(prefixes))
	for _, prefix := range prefixes {
		got = append(got, prefix.String())
	}
	want := []string{"10.0.0.7/32", "192.168.0.0/16", "fd00::/8", "10.0.0.8/32"}
	if !slices.Equal(got, want) {
		t.Fatalf("TrustedProxyPrefixes() = %v, want %v", got, want)
	}
}

func TestSourceAllowedPrefixes(t *testing.T) {
	clearAuthEnvironment(t)
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if prefixes, err := cfg.SourceAllowedPrefixes(); err != nil || len(prefixes) != 0 {
		t.Fatalf("default SourceAllowedPrefixes() = %v, %v, want none", prefixes, err)
	}
	t.Setenv(Prefix+"SOURCE_ALLOWED_NETWORKS", "10.20.0.0/16, 192.168.1.9,fd00::/8,::ffff:10.0.0.8,127.0.0.1/8,::ffff:172.16.0.0/108")
	if cfg, err = Load(); err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	prefixes, err := cfg.SourceAllowedPrefixes()
	if err != nil {
		t.Fatalf("SourceAllowedPrefixes() error = %v", err)
	}
	got := make([]string, 0, len(prefixes))
	for _, prefix := range prefixes {
		got = append(got, prefix.String())
	}
	want := []string{"10.20.0.0/16", "192.168.1.9/32", "fd00::/8", "10.0.0.8/32", "127.0.0.0/8", "172.16.0.0/12"}
	if !slices.Equal(got, want) {
		t.Fatalf("SourceAllowedPrefixes() = %v, want %v", got, want)
	}
	t.Setenv(Prefix+"SOURCE_ALLOWED_NETWORKS", "10.0.0.0/8,files.internal")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "source allowed network") {
		t.Fatalf("Load() error = %v, want the malformed network refused", err)
	}
}

func TestSourceTimeouts(t *testing.T) {
	clearAuthEnvironment(t)
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.SourceTestTimeout != 10*time.Second || cfg.SourceDialTimeout != 5*time.Second {
		t.Fatalf("source timeouts = %v, %v, want 10s and 5s", cfg.SourceTestTimeout, cfg.SourceDialTimeout)
	}
	t.Setenv(Prefix+"SOURCE_TEST_TIMEOUT", "20s")
	t.Setenv(Prefix+"SOURCE_DIAL_TIMEOUT", "20s")
	if _, err := Load(); err != nil {
		t.Fatalf("Load() error = %v, want the upper bounds accepted", err)
	}
	for _, tc := range []struct{ test, dial, want string }{
		{"0s", "5s", "source test timeout"},
		{"-1s", "5s", "source test timeout"},
		{"21s", "5s", "source test timeout"},
		{"10s", "0s", "source dial timeout"},
		{"10s", "-1s", "source dial timeout"},
		{"10s", "11s", "source dial timeout"},
	} {
		t.Setenv(Prefix+"SOURCE_TEST_TIMEOUT", tc.test)
		t.Setenv(Prefix+"SOURCE_DIAL_TIMEOUT", tc.dial)
		if _, err := Load(); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("Load() with test=%s dial=%s error = %v, want %q", tc.test, tc.dial, err, tc.want)
		}
	}
}

func TestSourceCredentialKeys(t *testing.T) {
	clearAuthEnvironment(t)
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if current, retired, err := cfg.SourceCredentialKeys(); err != nil || current.ID != "" || len(retired) != 0 {
		t.Fatalf("default keys = %+v %+v %v, want none", current, retired, err)
	}
	keyA := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{1}, 32))
	keyB := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{2}, 32))
	keyC := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{3}, 32))
	t.Setenv(Prefix+"SOURCE_CREDENTIAL_KEY", "2026-11:"+keyA)
	t.Setenv(Prefix+"SOURCE_CREDENTIAL_RETIRED_KEYS", "2026-05:"+keyB+", 2025.old_1:"+keyC)
	if cfg, err = Load(); err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	current, retired, err := cfg.SourceCredentialKeys()
	if err != nil || current.ID != "2026-11" || !bytes.Equal(current.Secret, bytes.Repeat([]byte{1}, 32)) || len(retired) != 2 || retired[1].ID != "2025.old_1" {
		t.Fatalf("keys = %v %v %v", current.ID, len(retired), err)
	}

	short := base64.StdEncoding.EncodeToString([]byte("too-short-key-material"))
	for name, values := range map[string][2]string{
		"short key":           {"a:" + short, ""},
		"long key":            {"a:" + base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{1}, 33)), ""},
		"not base64":          {"a:not*base64*" + keyA, ""},
		"no identifier":       {keyA, ""},
		"bad identifier":      {"Key A:" + keyA, ""},
		"duplicate":           {"a:" + keyA, "a:" + keyB},
		"bad retired key":     {"a:" + keyA, "b:" + short},
		"retired without key": {"", "b:" + keyB},
	} {
		t.Setenv(Prefix+"SOURCE_CREDENTIAL_KEY", values[0])
		t.Setenv(Prefix+"SOURCE_CREDENTIAL_RETIRED_KEYS", values[1])
		_, err := Load()
		if err == nil {
			t.Errorf("%s: accepted", name)
			continue
		}
		for _, secret := range []string{keyA, keyB, short, "not*base64*"} {
			if strings.Contains(err.Error(), secret) {
				t.Errorf("%s: the error quotes key material: %v", name, err)
			}
		}
	}
}

func TestProvisioningConfigurationIsAllOrNothing(t *testing.T) {
	clearAuthEnvironment(t)
	t.Setenv(Prefix+"DEPLOYMENT_MODE", "managed")
	t.Setenv(Prefix+"PROVISIONING_HTTP_ADDRESS", ":8443")
	if _, err := Load(); err == nil {
		t.Fatal("partial provisioning configuration accepted")
	}
	t.Setenv(Prefix+"PROVISIONING_TLS_CERT_FILE", "/secrets/server.crt")
	t.Setenv(Prefix+"PROVISIONING_TLS_KEY_FILE", "/secrets/server.key")
	t.Setenv(Prefix+"PROVISIONING_CLIENT_CA_FILE", "/secrets/ca.crt")
	t.Setenv(Prefix+"PROVISIONING_ALLOWED_CLIENT_URI_SANS", "spiffe://control.example/provisioner,spiffe://backup.example/provisioner")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ProvisioningHTTPAddress != ":8443" || len(cfg.ProvisioningAllowedClientURIs) != 2 {
		t.Fatalf("config=%+v", cfg)
	}
}

func TestProductionRequiresDistinctDatabaseUsers(t *testing.T) {
	clearAuthEnvironment(t)
	t.Setenv(Prefix+"ENVIRONMENT", "production")
	t.Setenv(Prefix+"BASE_URL", "https://auth.example.com")
	t.Setenv(Prefix+"DATABASE_URL", "postgres://same:pass@db.example/app?sslmode=verify-full")
	t.Setenv(Prefix+"DATABASE_MIGRATION_URL", "postgres://same:pass@db.example/app?sslmode=verify-full")
	t.Setenv(Prefix+"PROVISIONING_DATABASE_URL", "postgres://provisioner:pass@db.example/app?sslmode=verify-full")
	t.Setenv(Prefix+"WEBHOOK_DATABASE_URL", "postgres://webhook:pass@db.example/app?sslmode=verify-full")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "distinct PostgreSQL usernames") {
		t.Fatalf("error=%v", err)
	}
}

func TestDeploymentModeIsValidated(t *testing.T) {
	clearAuthEnvironment(t)
	t.Setenv(Prefix+"DEPLOYMENT_MODE", "hybrid")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "deployment mode") {
		t.Fatalf("error=%v", err)
	}
}

func TestDeploymentModeControlsProvisioningListener(t *testing.T) {
	clearAuthEnvironment(t)
	t.Setenv(Prefix+"PROVISIONING_HTTP_ADDRESS", ":8443")
	t.Setenv(Prefix+"PROVISIONING_TLS_CERT_FILE", "/secrets/server.crt")
	t.Setenv(Prefix+"PROVISIONING_TLS_KEY_FILE", "/secrets/server.key")
	t.Setenv(Prefix+"PROVISIONING_CLIENT_CA_FILE", "/secrets/ca.crt")
	t.Setenv(Prefix+"PROVISIONING_ALLOWED_CLIENT_URI_SANS", "spiffe://control.example/provisioner")
	if _, err := Load(); err != nil {
		t.Fatalf("standalone error=%v", err)
	}
	t.Setenv(Prefix+"DEPLOYMENT_MODE", "managed")
	if _, err := Load(); err != nil {
		t.Fatalf("managed config error=%v", err)
	}
}

func TestSMTPStartTLSRequirement(t *testing.T) {
	clearAuthEnvironment(t)
	t.Setenv(Prefix+"SMTP_USERNAME", "mailer")
	t.Setenv(Prefix+"SMTP_PASSWORD", "secret")
	t.Setenv(Prefix+"SMTP_STARTTLS", "false")
	if _, err := Load(); err != nil {
		t.Fatalf("development SMTP credentials without STARTTLS error=%v", err)
	}
	t.Setenv(Prefix+"ENVIRONMENT", "production")
	t.Setenv(Prefix+"BASE_URL", "https://app.example.com")
	t.Setenv(Prefix+"DATABASE_URL", "postgres://app:pass@db.example/app?sslmode=verify-full")
	t.Setenv(Prefix+"DATABASE_MIGRATION_URL", "postgres://owner:pass@db.example/app?sslmode=verify-full")
	t.Setenv(Prefix+"PROVISIONING_DATABASE_URL", "postgres://provisioner:pass@db.example/app?sslmode=verify-full")
	t.Setenv(Prefix+"WEBHOOK_DATABASE_URL", "postgres://webhook:pass@db.example/app?sslmode=verify-full")
	t.Setenv(Prefix+"SOURCE_URL", "https://git.example.com/rag")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "requires STARTTLS") {
		t.Fatalf("production SMTP credentials without STARTTLS error=%v", err)
	}
	t.Setenv(Prefix+"SMTP_STARTTLS", "true")
	if _, err := Load(); err != nil {
		t.Fatalf("production SMTP credentials with STARTTLS error=%v", err)
	}
}

func TestDevelopmentPlatformAdminEmailIsDevelopmentOnly(t *testing.T) {
	clearAuthEnvironment(t)
	t.Setenv(Prefix+"DEV_PLATFORM_ADMIN_EMAIL", "admin@example.com")
	if _, err := Load(); err != nil {
		t.Fatalf("development config error=%v", err)
	}
	t.Setenv(Prefix+"ENVIRONMENT", "production")
	t.Setenv(Prefix+"BASE_URL", "https://app.example.com")
	t.Setenv(Prefix+"DATABASE_URL", "postgres://app:pass@db.example/app?sslmode=verify-full")
	t.Setenv(Prefix+"DATABASE_MIGRATION_URL", "postgres://owner:pass@db.example/app?sslmode=verify-full")
	t.Setenv(Prefix+"PROVISIONING_DATABASE_URL", "postgres://provisioner:pass@db.example/app?sslmode=verify-full")
	t.Setenv(Prefix+"WEBHOOK_DATABASE_URL", "postgres://webhook:pass@db.example/app?sslmode=verify-full")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "allowed only in development") {
		t.Fatalf("production error=%v", err)
	}
}

func TestProductionRejectsDirectProviders(t *testing.T) {
	clearAuthEnvironment(t)
	t.Setenv(Prefix+"ENVIRONMENT", "production")
	t.Setenv(Prefix+"BASE_URL", "https://app.example.com")
	t.Setenv(Prefix+"DATABASE_URL", "postgres://app:pass@db.example/app?sslmode=verify-full")
	t.Setenv(Prefix+"DATABASE_MIGRATION_URL", "postgres://owner:pass@db.example/app?sslmode=verify-full")
	t.Setenv(Prefix+"PROVISIONING_DATABASE_URL", "postgres://provisioner:pass@db.example/app?sslmode=verify-full")
	t.Setenv(Prefix+"WEBHOOK_DATABASE_URL", "postgres://webhook:pass@db.example/app?sslmode=verify-full")
	t.Setenv(Prefix+"AUTH_GITHUB_CLIENT_ID", "id")
	t.Setenv(Prefix+"AUTH_GITHUB_CLIENT_SECRET", "secret")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "only the generic OpenID Connect provider") {
		t.Fatalf("error=%v", err)
	}
}

func TestSyncSettings(t *testing.T) {
	clearAuthEnvironment(t)
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.SyncInterval != time.Hour || cfg.SyncConcurrency != 4 || cfg.SyncTenantConcurrency != 2 ||
		cfg.SyncLease != 5*time.Minute || cfg.SyncMaxBackoff != 6*time.Hour || cfg.SyncRunRetention != 720*time.Hour {
		t.Fatalf("sync defaults = %v %d %d %v %v %v", cfg.SyncInterval, cfg.SyncConcurrency, cfg.SyncTenantConcurrency, cfg.SyncLease, cfg.SyncMaxBackoff, cfg.SyncRunRetention)
	}
	bounds := []struct{ variable, low, high string }{
		{"SYNC_INTERVAL", "5m", "24h"},
		{"SYNC_CONCURRENCY", "2", "64"},
		{"SYNC_LEASE", "1m", "30m"},
		{"SYNC_MAX_BACKOFF", "1m", "24h"},
		{"SYNC_RUN_RETENTION", "1h", "87600h"},
	}
	for _, tc := range bounds {
		for _, value := range []string{tc.low, tc.high} {
			t.Setenv(Prefix+tc.variable, value)
			if _, err := Load(); err != nil {
				t.Errorf("%s=%s: Load() error = %v, want the bound accepted", tc.variable, value, err)
			}
		}
		t.Setenv(Prefix+tc.variable, tc.high)
	}
	t.Setenv(Prefix+"SYNC_TENANT_CONCURRENCY", "64")
	if _, err := Load(); err != nil {
		t.Errorf("tenant concurrency equal to concurrency: Load() error = %v", err)
	}
	for _, tc := range []struct{ variable, value, want string }{
		{"SYNC_INTERVAL", "4m59s", "sync interval"},
		{"SYNC_INTERVAL", "24h1s", "sync interval"},
		{"SYNC_CONCURRENCY", "0", "sync concurrency"},
		{"SYNC_CONCURRENCY", "65", "sync concurrency"},
		{"SYNC_TENANT_CONCURRENCY", "0", "sync tenant concurrency"},
		{"SYNC_LEASE", "59s", "sync lease"},
		{"SYNC_LEASE", "30m1s", "sync lease"},
		{"SYNC_MAX_BACKOFF", "59s", "sync max backoff"},
		{"SYNC_MAX_BACKOFF", "24h1s", "sync max backoff"},
		{"SYNC_RUN_RETENTION", "59m", "sync run retention"},
		{"SYNC_RUN_RETENTION", "87601h", "sync run retention"},
	} {
		t.Run(tc.variable+"="+tc.value, func(t *testing.T) {
			t.Setenv(Prefix+tc.variable, tc.value)
			if _, err := Load(); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("Load() error = %v, want %q", err, tc.want)
			}
		})
	}
	t.Setenv(Prefix+"SYNC_CONCURRENCY", "4")
	t.Setenv(Prefix+"SYNC_TENANT_CONCURRENCY", "5")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "sync tenant concurrency") {
		t.Errorf("tenant concurrency above concurrency: Load() error = %v", err)
	}
	t.Setenv(Prefix+"SYNC_TENANT_CONCURRENCY", "2")
	t.Setenv(Prefix+"SOURCE_TEST_TIMEOUT", "20s")
	t.Setenv(Prefix+"SOURCE_DIAL_TIMEOUT", "20s")
	t.Setenv(Prefix+"SYNC_LEASE", "1m")
	if _, err := Load(); err != nil {
		t.Errorf("lease longer than the dial timeout: Load() error = %v", err)
	}
}

func TestByteSizeReadsBinaryUnits(t *testing.T) {
	for text, want := range map[string]ByteSize{"0": 0, "1024": 1024, "64MiB": 64 * MiB, " 2 KiB ": 2 * KiB, "1GiB": GiB} {
		var size ByteSize
		if err := size.UnmarshalText([]byte(text)); err != nil || size != want {
			t.Errorf("%q = %d, %v, want %d", text, size, err, want)
		}
	}
	for _, text := range []string{"", "-1", "1.5MiB", "64MB", "MiB", "9223372036854775807GiB", "ten"} {
		var size ByteSize
		if err := size.UnmarshalText([]byte(text)); err == nil {
			t.Errorf("%q accepted as %d", text, size)
		}
	}
}

func TestExtractionSettings(t *testing.T) {
	clearAuthEnvironment(t)
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.ExtractionMaxBytes != 64*MiB || cfg.ExtractionMaxExpanded != 256*MiB || cfg.ExtractionTimeout != 10*time.Minute || cfg.ExtractionConcurrency != 4 {
		t.Fatalf("extraction defaults = %d %d %v %d", cfg.ExtractionMaxBytes, cfg.ExtractionMaxExpanded, cfg.ExtractionTimeout, cfg.ExtractionConcurrency)
	}
	for _, values := range []map[string]string{
		{"EXTRACTION_MAX_BYTES": "1MiB", "EXTRACTION_MAX_EXPANDED": "1MiB", "EXTRACTION_TIMEOUT": "1m", "EXTRACTION_CONCURRENCY": "1"},
		{"EXTRACTION_MAX_BYTES": "1GiB", "EXTRACTION_MAX_EXPANDED": "4GiB", "EXTRACTION_TIMEOUT": "1h", "EXTRACTION_CONCURRENCY": "64"},
	} {
		for key, value := range values {
			t.Setenv(Prefix+key, value)
		}
		if _, err := Load(); err != nil {
			t.Errorf("bounds %v refused: %v", values, err)
		}
	}
	for _, tc := range []struct{ variable, value, want string }{
		{"EXTRACTION_MAX_BYTES", "1023KiB", "extraction max bytes"},
		{"EXTRACTION_MAX_BYTES", "1025MiB", "extraction max bytes"},
		{"EXTRACTION_MAX_BYTES", "64MB", "ExtractionMaxBytes"},
		{"EXTRACTION_MAX_EXPANDED", "4097MiB", "extraction max expanded"},
		{"EXTRACTION_MAX_EXPANDED", "512MiB", "extraction max expanded"},
		{"EXTRACTION_TIMEOUT", "59s", "extraction timeout"},
		{"EXTRACTION_TIMEOUT", "61m", "extraction timeout"},
		{"EXTRACTION_CONCURRENCY", "0", "extraction concurrency"},
		{"EXTRACTION_CONCURRENCY", "65", "extraction concurrency"},
	} {
		t.Run(tc.variable+"="+tc.value, func(t *testing.T) {
			t.Setenv(Prefix+"EXTRACTION_MAX_BYTES", "1GiB")
			t.Setenv(Prefix+"EXTRACTION_MAX_EXPANDED", "1GiB")
			t.Setenv(Prefix+tc.variable, tc.value)
			if _, err := Load(); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("Load() error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestOCRSettings(t *testing.T) {
	clearAuthEnvironment(t)
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.OCRModels != "" || cfg.OCRMaxPages != 500 || cfg.OCRMaxPixels != 40_000_000 || cfg.OCRConcurrency != 2 {
		t.Fatalf("OCR defaults = %q %d %d %d", cfg.OCRModels, cfg.OCRMaxPages, cfg.OCRMaxPixels, cfg.OCRConcurrency)
	}
	// Left unset, the OCR concurrency follows a lower extraction concurrency.
	t.Setenv(Prefix+"EXTRACTION_CONCURRENCY", "1")
	if cfg, err := Load(); err != nil || cfg.OCRConcurrency != 1 {
		t.Fatalf("extraction concurrency 1 alone = %d, %v", cfg.OCRConcurrency, err)
	}
	t.Setenv(Prefix+"OCR_CONCURRENCY", "")
	if cfg, err := Load(); err != nil || cfg.OCRConcurrency != 1 {
		t.Fatalf("an empty OCR concurrency = %d, %v", cfg.OCRConcurrency, err)
	}
	t.Setenv(Prefix+"OCR_CONCURRENCY", "2")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "OCR concurrency") {
		t.Fatalf("an explicit OCR concurrency above the extraction one = %v", err)
	}
	t.Setenv(Prefix+"EXTRACTION_CONCURRENCY", "4")
	t.Setenv(Prefix+"OCR_MODELS", "/srv/ocr-models")
	t.Setenv(Prefix+"OCR_MAX_PAGES", "5000")
	t.Setenv(Prefix+"OCR_MAX_PIXELS", "200000000")
	t.Setenv(Prefix+"OCR_CONCURRENCY", "4")
	if _, err := Load(); err != nil {
		t.Fatalf("upper bounds refused: %v", err)
	}
	for _, tc := range []struct{ variable, value, want string }{
		{"OCR_MODELS", "models", "OCR models"},
		{"OCR_MAX_PAGES", "0", "OCR max pages"},
		{"OCR_MAX_PAGES", "5001", "OCR max pages"},
		{"OCR_MAX_PIXELS", "0", "OCR max pixels"},
		{"OCR_MAX_PIXELS", "200000001", "OCR max pixels"},
		{"OCR_CONCURRENCY", "0", "OCR concurrency"},
		{"OCR_CONCURRENCY", "5", "OCR concurrency"},
	} {
		t.Run(tc.variable+"="+tc.value, func(t *testing.T) {
			t.Setenv(Prefix+tc.variable, tc.value)
			if _, err := Load(); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("Load() error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestEmbeddingSettings(t *testing.T) {
	clearAuthEnvironment(t)
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.EmbeddingEnabled() || cfg.EmbeddingAPIKey != "" || cfg.EmbeddingTimeout != time.Minute || cfg.EmbeddingBatchSize != 32 || cfg.EmbeddingConcurrency != 2 {
		t.Fatalf("embedding defaults = %v %v %d %d", cfg.EmbeddingEnabled(), cfg.EmbeddingTimeout, cfg.EmbeddingBatchSize, cfg.EmbeddingConcurrency)
	}
	for _, values := range []map[string]string{
		{"EMBEDDING_URL": "https://embed.internal", "EMBEDDING_TIMEOUT": "1s", "EMBEDDING_BATCH_SIZE": "1", "EMBEDDING_CONCURRENCY": "1"},
		{"EMBEDDING_URL": "http://127.0.0.1:8080/api", "EMBEDDING_API_KEY": strings.Repeat("k", 1024), "EMBEDDING_TIMEOUT": "10m", "EMBEDDING_BATCH_SIZE": "2048", "EMBEDDING_CONCURRENCY": "64"},
	} {
		for key, value := range values {
			t.Setenv(Prefix+key, value)
		}
		cfg, err := Load()
		if err != nil || !cfg.EmbeddingEnabled() {
			t.Errorf("bounds %v refused: %v", values, err)
		}
	}
	const secret = "sk-sentinel"
	for _, tc := range []struct{ variable, value, want string }{
		{"EMBEDDING_URL", "embed.internal", "absolute http or https URL"},
		{"EMBEDDING_URL", "ftp://embed.internal", "http or https"},
		{"EMBEDDING_URL", "https://" + secret + "@embed.internal", "userinfo"},
		{"EMBEDDING_URL", "https://embed.internal/?key=" + secret, "query"},
		{"EMBEDDING_URL", "https://embed.internal/?", "query"},
		{"EMBEDDING_URL", "https://embed.internal/#" + secret, "fragment"},
		{"EMBEDDING_API_KEY", strings.Repeat("k", 1025), "embedding API key"},
		{"EMBEDDING_API_KEY", secret + "\r\nX-Injected: 1", "embedding API key"},
		{"EMBEDDING_API_KEY", secret + " two", "embedding API key"},
		{"EMBEDDING_API_KEY", secret + "\u00a0", "embedding API key"},
		{"EMBEDDING_API_KEY", secret + "é", "embedding API key"},
		{"EMBEDDING_API_KEY", secret + "\xff", "embedding API key"},
		{"EMBEDDING_API_KEY", secret + "\x7f", "embedding API key"},
		{"EMBEDDING_TIMEOUT", "999ms", "embedding timeout"},
		{"EMBEDDING_TIMEOUT", "11m", "embedding timeout"},
		{"EMBEDDING_BATCH_SIZE", "0", "embedding batch size"},
		{"EMBEDDING_BATCH_SIZE", "2049", "embedding batch size"},
		{"EMBEDDING_CONCURRENCY", "0", "embedding concurrency"},
		{"EMBEDDING_CONCURRENCY", "65", "embedding concurrency"},
	} {
		t.Run(tc.variable+"="+tc.value, func(t *testing.T) {
			t.Setenv(Prefix+"EMBEDDING_URL", "https://embed.internal")
			t.Setenv(Prefix+"EMBEDDING_API_KEY", "")
			t.Setenv(Prefix+tc.variable, tc.value)
			_, err := Load()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Load() error = %v, want %q", err, tc.want)
			}
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("error quotes the secret: %v", err)
			}
		})
	}
	t.Run("key without URL", func(t *testing.T) {
		t.Setenv(Prefix+"EMBEDDING_URL", "")
		t.Setenv(Prefix+"EMBEDDING_API_KEY", secret)
		if _, err := Load(); err == nil || !strings.Contains(err.Error(), "requires an embedding URL") {
			t.Fatalf("Load() error = %v", err)
		}
	})
}

func TestEmbeddingURLNeedsHTTPSInProduction(t *testing.T) {
	for _, tc := range []struct {
		url   string
		env   Environment
		valid bool
	}{
		{"https://embed.internal", Production, true},
		{"http://localhost:8080", Production, true},
		{"http://127.0.0.1:8080", Production, true},
		{"http://[::1]:8080", Production, true},
		{"http://embed.internal:8080", Production, false},
		{"http://10.0.0.5:8080", Production, false},
		{"http://embed.internal:8080", Development, true},
	} {
		cfg := Config{Environment: tc.env, EmbeddingURL: tc.url, EmbeddingTimeout: time.Minute, EmbeddingBatchSize: 32, EmbeddingConcurrency: 2}
		if errs := cfg.validateEmbedding(); tc.valid != (len(errs) == 0) {
			t.Errorf("%s in %s: errors = %v, want valid %v", tc.url, tc.env, errs, tc.valid)
		}
	}
}

func TestIndexProfileSetting(t *testing.T) {
	clearAuthEnvironment(t)
	cfg, err := Load()
	if err != nil || cfg.IndexProfile != "bekko-a25m-384-v1" {
		t.Fatalf("default index profile = %q, %v", cfg.IndexProfile, err)
	}
	t.Setenv(Prefix+"INDEX_PROFILE", "granite-768-v12")
	if cfg, err := Load(); err != nil || cfg.IndexProfile != "granite-768-v12" {
		t.Fatalf("explicit index profile = %q, %v", cfg.IndexProfile, err)
	}
	for _, value := range []string{"bekko-a25m-384", "bekko-a25m-384-v0", "Bekko-v1", "bekko v1", "-v1", "bekko-a25m-384-v1\n"} {
		t.Run(value, func(t *testing.T) {
			t.Setenv(Prefix+"INDEX_PROFILE", value)
			if _, err := Load(); err == nil || !strings.Contains(err.Error(), "index profile") {
				t.Fatalf("Load() error = %v, want an index profile error", err)
			}
		})
	}
}

func TestIndexingSettings(t *testing.T) {
	clearAuthEnvironment(t)
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.IndexingConcurrency != 2 || cfg.IndexingTenantConcurrency != 1 || cfg.IndexingLease != 5*time.Minute ||
		cfg.IndexingMaxAttempts != 5 || cfg.IndexingMaxBackoff != time.Hour || cfg.IndexingMaxPassages != 10000 {
		t.Fatalf("indexing defaults = %+v", cfg)
	}
	// Left unset, the indexing concurrency follows a lower extraction one.
	t.Setenv(Prefix+"EXTRACTION_CONCURRENCY", "1")
	t.Setenv(Prefix+"OCR_CONCURRENCY", "1")
	if cfg, err := Load(); err != nil || cfg.IndexingConcurrency != 1 {
		t.Fatalf("extraction concurrency 1 alone = %d, %v", cfg.IndexingConcurrency, err)
	}
	t.Setenv(Prefix+"EXTRACTION_CONCURRENCY", "8")
	for _, values := range []map[string]string{
		{"INDEXING_CONCURRENCY": "1", "INDEXING_TENANT_CONCURRENCY": "1", "INDEXING_LEASE": "1m", "INDEXING_MAX_ATTEMPTS": "1", "INDEXING_MAX_BACKOFF": "1m", "INDEXING_MAX_PASSAGES": "100"},
		{"INDEXING_CONCURRENCY": "8", "INDEXING_TENANT_CONCURRENCY": "8", "INDEXING_LEASE": "30m", "INDEXING_MAX_ATTEMPTS": "20", "INDEXING_MAX_BACKOFF": "24h", "INDEXING_MAX_PASSAGES": "100000"},
	} {
		for key, value := range values {
			t.Setenv(Prefix+key, value)
		}
		if _, err := Load(); err != nil {
			t.Errorf("bounds %v refused: %v", values, err)
		}
	}
	for _, tc := range []struct{ variable, value, want string }{
		{"INDEXING_CONCURRENCY", "0", "indexing concurrency"},
		{"INDEXING_CONCURRENCY", "9", "indexing concurrency"},
		{"INDEXING_TENANT_CONCURRENCY", "0", "indexing tenant concurrency"},
		{"INDEXING_TENANT_CONCURRENCY", "3", "indexing tenant concurrency"},
		{"INDEXING_LEASE", "59s", "indexing lease"},
		{"INDEXING_LEASE", "31m", "indexing lease"},
		{"INDEXING_MAX_ATTEMPTS", "0", "indexing max attempts"},
		{"INDEXING_MAX_ATTEMPTS", "21", "indexing max attempts"},
		{"INDEXING_MAX_BACKOFF", "59s", "indexing max backoff"},
		{"INDEXING_MAX_BACKOFF", "25h", "indexing max backoff"},
		{"INDEXING_MAX_PASSAGES", "99", "indexing max passages"},
		{"INDEXING_MAX_PASSAGES", "100001", "indexing max passages"},
	} {
		t.Run(tc.variable+"="+tc.value, func(t *testing.T) {
			t.Setenv(Prefix+"INDEXING_CONCURRENCY", "2")
			t.Setenv(Prefix+"INDEXING_TENANT_CONCURRENCY", "2")
			t.Setenv(Prefix+tc.variable, tc.value)
			if _, err := Load(); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("Load() error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestAPISettings(t *testing.T) {
	clearAuthEnvironment(t)
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.APIAudience != "rag" || cfg.APIRateLimitPerMember != 60 || cfg.APIRateLimitWindow != time.Minute || cfg.APIMaxBodyBytes != 64*KiB {
		t.Fatalf("API defaults = %q %d %v %d", cfg.APIAudience, cfg.APIRateLimitPerMember, cfg.APIRateLimitWindow, cfg.APIMaxBodyBytes)
	}
	for _, values := range []map[string]string{
		{"API_AUDIENCE": strings.Repeat("a", 255), "API_RATE_LIMIT_PER_MEMBER": "1", "API_RATE_LIMIT_WINDOW": "1s", "API_MAX_BODY_BYTES": "1KiB"},
		{"API_AUDIENCE": "https://rag.example/api", "API_RATE_LIMIT_WINDOW": "1m", "API_MAX_BODY_BYTES": "1MiB"},
	} {
		for key, value := range values {
			t.Setenv(Prefix+key, value)
		}
		if _, err := Load(); err != nil {
			t.Errorf("bounds %v refused: %v", values, err)
		}
	}
	for _, tc := range []struct{ variable, value, want string }{
		{"API_AUDIENCE", strings.Repeat("a", 256), "API audience"},
		{"API_AUDIENCE", "rag,chat", "API audience"},
		{"API_AUDIENCE", "rag chat", "API audience"},
		{"API_AUDIENCE", " rag", "API audience"},
		{"API_AUDIENCE", "rag\t", "API audience"},
		{"API_RATE_LIMIT_PER_MEMBER", "0", "API per-member rate limit"},
		{"API_RATE_LIMIT_WINDOW", "999ms", "API rate limit window"},
		{"API_RATE_LIMIT_WINDOW", "61s", "API rate limit window"},
		{"API_MAX_BODY_BYTES", "1023", "API max body bytes"},
		{"API_MAX_BODY_BYTES", "2MiB", "API max body bytes"},
	} {
		t.Run(tc.variable+"="+tc.value, func(t *testing.T) {
			clearAuthEnvironment(t)
			t.Setenv(Prefix+tc.variable, tc.value)
			if _, err := Load(); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Load() error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestApplicationURLs(t *testing.T) {
	clearAuthEnvironment(t)
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.ConsoleURL != "" || cfg.ChatURL != "" {
		t.Fatalf("application URLs = %q, %q, want empty by default", cfg.ConsoleURL, cfg.ChatURL)
	}
	t.Setenv(Prefix+"CONSOLE_URL", "https://console.example.com/workspace")
	t.Setenv(Prefix+"CHAT_URL", "http://chat.localhost:8081")
	cfg, err = Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.ConsoleURL != "https://console.example.com/workspace" || cfg.ChatURL != "http://chat.localhost:8081" {
		t.Fatalf("application URLs = %q, %q", cfg.ConsoleURL, cfg.ChatURL)
	}
}

func TestPluginEnvGroupsVariablesByPlugin(t *testing.T) {
	variables, errs := pluginEnv([]string{
		"PATH=/bin",
		"RAG_PLUGINS_DIR=/opt/plugins",
		"RAG_PLUGIN_EXAMPLE__DATABASE_URL=postgres://u:p@db/app?a=b",
		"RAG_PLUGIN_MY_PLUGIN__API_KEY=k",
		"RAG_PLUGIN_MY_PLUGIN__EMPTY=",
		"RAG_PLUGIN_A1_B2__X__Y=z",
	})
	if len(errs) != 0 {
		t.Fatalf("errors = %v", errs)
	}
	want := map[string]map[string]string{
		"example":   {"DATABASE_URL": "postgres://u:p@db/app?a=b"},
		"my-plugin": {"API_KEY": "k", "EMPTY": ""},
		"a1-b2":     {"X__Y": "z"},
	}
	if len(variables) != len(want) {
		t.Fatalf("plugins = %v, want %v", slices.Sorted(maps.Keys(variables)), slices.Sorted(maps.Keys(want)))
	}
	for plugin, own := range want {
		if !maps.Equal(variables[plugin], own) {
			t.Errorf("%s has variables %v, want %v", plugin, slices.Sorted(maps.Keys(variables[plugin])), slices.Sorted(maps.Keys(own)))
		}
	}
}

func TestPluginVariablesPrintTheirKeysOnly(t *testing.T) {
	cfg := Config{PluginEnv: PluginVariables{"example": {"TOKEN": "sentinel-credential", "API_KEY": "k"}, "other": {}}}
	for _, verb := range []string{"%v", "%+v", "%#v", "%s"} {
		if got := fmt.Sprintf(verb, cfg); strings.Contains(got, "sentinel-credential") || !strings.Contains(got, "PluginVariables[example:API_KEY,TOKEN other:]") {
			t.Errorf("%s of Config = %s", verb, got)
		}
	}
}

func TestPluginVariablesAreLoaded(t *testing.T) {
	clearAuthEnvironment(t)
	t.Setenv("RAG_PLUGIN_EXAMPLE__API_TOKEN", "t")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	// Only the fixture is checked: the environment of the test may hold
	// other plugin variables, whose values must never be printed.
	if cfg.PluginEnv["example"]["API_TOKEN"] != "t" {
		t.Fatalf("example variables = %v", slices.Sorted(maps.Keys(cfg.PluginEnv["example"])))
	}
}

func TestPluginDatabaseURLLogsInAsThePluginRole(t *testing.T) {
	const secret = "sentinel-password"
	long := strings.Repeat("a", 52)
	verified := "@db:5432/rag?sslmode=verify-full"
	for name, tc := range map[string]struct {
		environment         Environment
		plugin, value, want string
	}{
		"own role":            {Development, "my-plugin", "postgres://rag_plugin_my-plugin:" + secret + "@db:5432/rag?sslmode=require", ""},
		"postgresql scheme":   {Development, "example", "postgresql://rag_plugin_example:" + secret + "@db/rag", ""},
		"52 characters":       {Development, long, "postgres://rag_plugin_" + long + ":" + secret + "@db/rag", ""},
		"production verified": {Production, "example", "postgres://rag_plugin_example:" + secret + verified, ""},
		"production disabled": {Production, "example", "postgres://rag_plugin_example:" + secret + "@db/rag?sslmode=disable", "must set sslmode=verify-full"},
		"production default":  {Production, "example", "postgres://rag_plugin_example:" + secret + "@db/rag", "must set sslmode=verify-full"},
		"application role":    {Production, "example", "postgres://rag_app:" + secret + verified, "must log in as role rag_plugin_example"},
		"migration owner":     {Development, "example", "postgres://rag:" + secret + "@db/rag", "must log in as role rag_plugin_example"},
		"another plugin":      {Development, "example", "postgres://rag_plugin_other:" + secret + "@db/rag", "must log in as role rag_plugin_example"},
		"no user":             {Development, "example", "postgres://db/rag?password=" + secret, "must be a postgres:// URL with a user"},
		"user parameter":      {Development, "example", "postgres://rag_plugin_example:" + secret + "@db/rag?user=rag_app", "not in a user parameter"},
		"keyword string":      {Development, "example", "host=db user=rag_plugin_example password=" + secret, "must be an absolute PostgreSQL URL"},
		"malformed":           {Development, "example", "postgres://rag_plugin_example:" + secret + "@db:port/rag", "must be an absolute PostgreSQL URL"},
		"other scheme":        {Development, "example", "mysql://rag_plugin_example:" + secret + "@db/rag", "scheme must be postgres or postgresql"},
		"53 characters":       {Development, long + "b", "postgres://rag_plugin_" + long + "b:" + secret + "@db/rag", "cannot have a database role"},
		"platform group name": {Development, "platform", "postgres://rag_plugin_platform:" + secret + "@db/rag", "cannot have a database role"},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := Config{Environment: tc.environment, PluginEnv: PluginVariables{tc.plugin: {"DATABASE_URL": tc.value}}}
			err := cfg.Validate()
			if tc.want == "" {
				if err != nil && strings.Contains(err.Error(), "DATABASE_URL") {
					t.Fatalf("Validate() error = %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "__DATABASE_URL") || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Validate() error = %v, want %q", err, tc.want)
			}
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("the error shows the value: %v", err)
			}
		})
	}
}

func TestPluginVariablesRefuseAMalformedKeyWithoutTheValue(t *testing.T) {
	const sentinel = "sentinel-credential"
	long := "A" + strings.Repeat("B", maxPluginNameLength-1)
	for _, key := range []string{
		"RAG_PLUGIN_EXAMPLE_TOKEN",
		"RAG_PLUGIN_example__TOKEN",
		"RAG_PLUGIN_EXAMPLE__",
		"RAG_PLUGIN_EXAMPLE__1X",
		"RAG_PLUGIN_EXAMPLE__TO-KEN",
		"RAG_PLUGIN_EXAMPLE___TOKEN",
		"RAG_PLUGIN___TOKEN",
		"RAG_PLUGIN_1X__TOKEN",
		"RAG_PLUGIN_" + long + "C__TOKEN",
		"RAG_PLUGIN_EXAMPLE__GOMEMLIMIT",
		"RAG_PLUGIN_EXAMPLE__PLUGIN_LOG_LEVEL",
		"RAG_PLUGIN_EXAMPLE__PLUGIN_HOST",
	} {
		t.Run(key, func(t *testing.T) {
			clearAuthEnvironment(t)
			t.Setenv(key, sentinel)
			_, err := Load()
			if err == nil || !strings.Contains(err.Error(), "plugin variable") {
				t.Fatalf("Load() error = %v, want a plugin variable refusal", err)
			}
			if strings.Contains(err.Error(), sentinel) {
				t.Fatalf("the error shows the value: %v", err)
			}
		})
	}
	clearAuthEnvironment(t)
	t.Setenv("RAG_PLUGIN_"+long+"__TOKEN", "t")
	if _, err := Load(); err != nil {
		t.Fatalf("a %d-character name is refused: %v", maxPluginNameLength, err)
	}
	cfg := Config{PluginEnv: PluginVariables{"example": {"TOKEN": "a\x00" + sentinel}}}
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "RAG_PLUGIN_EXAMPLE__TOKEN must not contain NUL") || strings.Contains(err.Error(), sentinel) {
		t.Fatalf("Validate() error = %v", err)
	}
}
