package config

import (
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/caarlos0/env/v11"

	tenantdomain "github.com/beewii/rag/internal/core/tenancy/domain"
	"github.com/beewii/rag/internal/i18n"
)

const Prefix = "RAG_"

var pluginsMemLimitPattern = regexp.MustCompile(`^[1-9][0-9]*(B|KiB|MiB|GiB|TiB)?$`)

// PluginEnvPrefix starts a variable the host passes to one plugin. The
// plural RAG_PLUGINS_ settings do not match it.
const PluginEnvPrefix = Prefix + "PLUGIN_"

var (
	// pluginEnvName is a plugin name in upper case with '-' as '_': single
	// underscores only, so the first "__" of a key ends it.
	pluginEnvName = regexp.MustCompile(`^[A-Z](?:_?[A-Z0-9])*$`)
	// pluginEnvVariable is the name the plugin receives.
	pluginEnvVariable = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)
)

// maxPluginNameLength is the longest plugin name the plugin host accepts.
const maxPluginNameLength = 63

// PluginVariables holds the own variables of each plugin by plugin name, then
// by variable name. It prints its keys only, so a formatted Config never
// shows a plugin credential.
type PluginVariables map[string]map[string]string

func (v PluginVariables) String() string {
	plugins := make([]string, 0, len(v))
	for _, name := range slices.Sorted(maps.Keys(v)) {
		plugins = append(plugins, name+":"+strings.Join(slices.Sorted(maps.Keys(v[name])), ","))
	}
	return "PluginVariables[" + strings.Join(plugins, " ") + "]"
}

func (v PluginVariables) GoString() string { return v.String() }

type Environment string

const (
	Development Environment = "development"
	Production  Environment = "production"
)

type DeploymentMode string

const (
	DeploymentStandalone DeploymentMode = "standalone"
	DeploymentManaged    DeploymentMode = "managed"
)

type Config struct {
	DeletionRetention time.Duration     `env:"DELETION_RETENTION" envDefault:"720h"`
	PurgePollInterval time.Duration     `env:"PURGE_POLL_INTERVAL" envDefault:"1m"`
	ResourceOwnership map[string]string `env:"RESOURCE_OWNERSHIP" envDefault:""`

	WebhookDatabaseURL         string        `env:"WEBHOOK_DATABASE_URL" envDefault:"postgres://rag_webhook:rag_webhook@localhost:5432/rag?sslmode=disable"`
	WebhookCAFile              string        `env:"WEBHOOK_CA_FILE" envDefault:""`
	WebhookPollInterval        time.Duration `env:"WEBHOOK_POLL_INTERVAL" envDefault:"1s"`
	WebhookTimeout             time.Duration `env:"WEBHOOK_TIMEOUT" envDefault:"10s"`
	WebhookLease               time.Duration `env:"WEBHOOK_LEASE" envDefault:"30s"`
	WebhookMaxAttempts         int           `env:"WEBHOOK_MAX_ATTEMPTS" envDefault:"24"`
	WebhookDeliveryLifetime    time.Duration `env:"WEBHOOK_DELIVERY_LIFETIME" envDefault:"24h"`
	WebhookDeliveryRetention   time.Duration `env:"WEBHOOK_DELIVERY_RETENTION" envDefault:"168h"`
	ChangeAuditRetention       time.Duration `env:"CHANGE_AUDIT_RETENTION" envDefault:"2160h"`
	ChangePublicationRetention time.Duration `env:"CHANGE_PUBLICATION_RETENTION" envDefault:"168h"`

	Environment             Environment    `env:"ENVIRONMENT" envDefault:"development"`
	DeploymentMode          DeploymentMode `env:"DEPLOYMENT_MODE" envDefault:"standalone"`
	HTTPAddress             string         `env:"HTTP_ADDRESS" envDefault:":8080"`
	DatabaseURL             string         `env:"DATABASE_URL" envDefault:"postgres://rag_app:rag_app@localhost:5432/rag?sslmode=disable"`
	DatabaseMigrationURL    string         `env:"DATABASE_MIGRATION_URL" envDefault:"postgres://rag:rag@localhost:5432/rag?sslmode=disable"`
	ProvisioningDatabaseURL string         `env:"PROVISIONING_DATABASE_URL" envDefault:"postgres://rag_provisioner:rag_provisioner@localhost:5432/rag?sslmode=disable"`
	DatabaseMaxConns        int32          `env:"DATABASE_MAX_CONNS" envDefault:"0"`
	Automigrate             bool           `env:"DATABASE_AUTO_MIGRATE" envDefault:"true"`
	LogLevel                slog.Level     `env:"LOG_LEVEL" envDefault:"info"`
	ShutdownTimeout         time.Duration  `env:"SHUTDOWN_TIMEOUT" envDefault:"10s"`

	BaseURL        string        `env:"BASE_URL" envDefault:"http://localhost:8080"`
	SessionTTL     time.Duration `env:"SESSION_TTL" envDefault:"336h"`
	TenantCacheTTL time.Duration `env:"TENANT_CACHE_TTL" envDefault:"5s"`
	DefaultLocale  string        `env:"DEFAULT_LOCALE" envDefault:"en"`
	// ConsoleURL and ChatURL, when set, add Console and Chat to the
	// application switcher of the shell.
	ConsoleURL string `env:"CONSOLE_URL" envDefault:""`
	ChatURL    string `env:"CHAT_URL" envDefault:""`
	// SourceURL is the AGPLv3 section 13 source offer linked from every page.
	SourceURL string `env:"SOURCE_URL" envDefault:""`

	PluginsDir             string        `env:"PLUGINS_DIR" envDefault:""`
	PluginsStartTimeout    time.Duration `env:"PLUGINS_START_TIMEOUT" envDefault:"10s"`
	PluginsRestartCooldown time.Duration `env:"PLUGINS_RESTART_COOLDOWN" envDefault:"30s"`
	PluginsMemLimit        string        `env:"PLUGINS_MEM_LIMIT" envDefault:""`
	PluginsSecretKey       string        `env:"PLUGINS_SECRET_KEY" envDefault:""`
	// PluginsEventTimeout bounds one event delivery; PluginsEventMaxAttempts
	// is how many failed deliveries of one event a plugin gets before serve
	// records the failure and moves on. PluginsSlotTimeout bounds the
	// rendering of the plugin slots of one page.
	PluginsEventTimeout     time.Duration `env:"PLUGINS_EVENT_TIMEOUT" envDefault:"10s"`
	PluginsEventMaxAttempts int           `env:"PLUGINS_EVENT_MAX_ATTEMPTS" envDefault:"8"`
	PluginsSlotTimeout      time.Duration `env:"PLUGINS_SLOT_TIMEOUT" envDefault:"500ms"`
	// PluginEnv holds every RAG_PLUGIN_<NAME>__<VAR> variable by plugin
	// name, then by VAR, with its value verbatim: RAG_PLUGIN_MY_PLUGIN__TOKEN
	// is PluginEnv["my-plugin"]["TOKEN"]. The plugin host passes them to that
	// plugin only.
	PluginEnv PluginVariables `env:"-"`
	// pluginEnvErrors are the malformed RAG_PLUGIN_ keys Load found; the
	// values are dropped.
	pluginEnvErrors []error

	AuthGitHubClientID               string        `env:"AUTH_GITHUB_CLIENT_ID"`
	AuthGitHubClientSecret           string        `env:"AUTH_GITHUB_CLIENT_SECRET"`
	AuthGoogleClientID               string        `env:"AUTH_GOOGLE_CLIENT_ID"`
	AuthGoogleClientSecret           string        `env:"AUTH_GOOGLE_CLIENT_SECRET"`
	AuthOIDCIssuerURL                string        `env:"AUTH_OIDC_ISSUER_URL"`
	AuthOIDCClientID                 string        `env:"AUTH_OIDC_CLIENT_ID"`
	AuthOIDCClientSecret             string        `env:"AUTH_OIDC_CLIENT_SECRET"`
	AuthOIDCScopes                   []string      `env:"AUTH_OIDC_SCOPES" envDefault:"openid,profile,email"`
	AuthOIDCProviderName             string        `env:"AUTH_OIDC_PROVIDER_NAME" envDefault:"OpenID Connect"`
	AuthOIDCPlatformPermissionsClaim string        `env:"AUTH_OIDC_PLATFORM_PERMISSIONS_CLAIM" envDefault:"permissions"`
	DevPlatformAdminEmail            string        `env:"DEV_PLATFORM_ADMIN_EMAIL"`
	AuthRequestTTL                   time.Duration `env:"AUTH_REQUEST_TTL" envDefault:"10m"`
	AuthHandoffTTL                   time.Duration `env:"AUTH_HANDOFF_TTL" envDefault:"1m"`
	AuthDiscoveryTimeout             time.Duration `env:"AUTH_DISCOVERY_TIMEOUT" envDefault:"10s"`
	AuthProviderTimeout              time.Duration `env:"AUTH_PROVIDER_TIMEOUT" envDefault:"15s"`
	AuthRateLimitPerClient           int           `env:"AUTH_RATE_LIMIT_PER_CLIENT" envDefault:"30"`
	AuthRateLimitGlobal              int           `env:"AUTH_RATE_LIMIT_GLOBAL" envDefault:"6000"`
	// APIAudience is the audience a delegated access token must contain for
	// the retrieval API. The API limits each member to APIRateLimitPerMember
	// requests per APIRateLimitWindow, and a request body to APIMaxBodyBytes.
	APIAudience           string        `env:"API_AUDIENCE" envDefault:"rag"`
	APIRateLimitPerMember int           `env:"API_RATE_LIMIT_PER_MEMBER" envDefault:"60"`
	APIRateLimitWindow    time.Duration `env:"API_RATE_LIMIT_WINDOW" envDefault:"1m"`
	APIMaxBodyBytes       ByteSize      `env:"API_MAX_BODY_BYTES" envDefault:"64KiB"`
	TrustedProxies        []string      `env:"TRUSTED_PROXIES" envDefault:""`
	SourceAllowedNetworks []string      `env:"SOURCE_ALLOWED_NETWORKS" envDefault:""`
	SourceTestTimeout     time.Duration `env:"SOURCE_TEST_TIMEOUT" envDefault:"10s"`
	SourceDialTimeout     time.Duration `env:"SOURCE_DIAL_TIMEOUT" envDefault:"5s"`
	// The source credential keys are plain strings, so that no parse error
	// of the environment library can echo their value.
	SourceCredentialKey         string `env:"SOURCE_CREDENTIAL_KEY" envDefault:""`
	SourceCredentialRetiredKeys string `env:"SOURCE_CREDENTIAL_RETIRED_KEYS" envDefault:""`

	SyncInterval          time.Duration `env:"SYNC_INTERVAL" envDefault:"1h"`
	SyncFullInterval      time.Duration `env:"SYNC_FULL_INTERVAL" envDefault:"168h"`
	SyncConcurrency       int           `env:"SYNC_CONCURRENCY" envDefault:"4"`
	SyncTenantConcurrency int           `env:"SYNC_TENANT_CONCURRENCY" envDefault:"2"`
	SyncLease             time.Duration `env:"SYNC_LEASE" envDefault:"5m"`
	SyncMaxBackoff        time.Duration `env:"SYNC_MAX_BACKOFF" envDefault:"6h"`
	SyncRunRetention      time.Duration `env:"SYNC_RUN_RETENTION" envDefault:"720h"`

	ExtractionMaxBytes    ByteSize      `env:"EXTRACTION_MAX_BYTES" envDefault:"64MiB"`
	ExtractionMaxExpanded ByteSize      `env:"EXTRACTION_MAX_EXPANDED" envDefault:"256MiB"`
	ExtractionTimeout     time.Duration `env:"EXTRACTION_TIMEOUT" envDefault:"10m"`
	ExtractionConcurrency int           `env:"EXTRACTION_CONCURRENCY" envDefault:"4"`
	// OCRModels is the directory of the indecis-ocr models: det/ and rec/,
	// and lm.bin when present. Empty leaves OCR unavailable.
	OCRModels    string `env:"OCR_MODELS" envDefault:""`
	OCRMaxPages  int    `env:"OCR_MAX_PAGES" envDefault:"500"`
	OCRMaxPixels int    `env:"OCR_MAX_PIXELS" envDefault:"40000000"`
	// OCRConcurrency left unset is 2, or ExtractionConcurrency when lower.
	OCRConcurrency int `env:"OCR_CONCURRENCY"`

	// EmbeddingURL is the base URL of the indecis-serve embedding endpoint.
	// Empty leaves indexing off.
	EmbeddingURL string `env:"EMBEDDING_URL" envDefault:""`
	// EmbeddingAPIKey is the bearer key of the deployment, never logged.
	EmbeddingAPIKey      string        `env:"EMBEDDING_API_KEY" envDefault:""`
	EmbeddingTimeout     time.Duration `env:"EMBEDDING_TIMEOUT" envDefault:"60s"`
	EmbeddingBatchSize   int           `env:"EMBEDDING_BATCH_SIZE" envDefault:"32"`
	EmbeddingConcurrency int           `env:"EMBEDDING_CONCURRENCY" envDefault:"2"`
	// IndexProfile is the target indexing profile. The worker checks it
	// against the profiles the code defines and the migrations registered.
	IndexProfile string `env:"INDEX_PROFILE" envDefault:"bekko-a25m-384-v1"`
	// IndexingConcurrency left unset is 2, or ExtractionConcurrency when
	// lower.
	IndexingConcurrency       int           `env:"INDEXING_CONCURRENCY"`
	IndexingTenantConcurrency int           `env:"INDEXING_TENANT_CONCURRENCY" envDefault:"1"`
	IndexingLease             time.Duration `env:"INDEXING_LEASE" envDefault:"5m"`
	IndexingMaxAttempts       int           `env:"INDEXING_MAX_ATTEMPTS" envDefault:"5"`
	IndexingMaxBackoff        time.Duration `env:"INDEXING_MAX_BACKOFF" envDefault:"1h"`
	IndexingMaxPassages       int           `env:"INDEXING_MAX_PASSAGES" envDefault:"10000"`

	ProvisioningHTTPAddress       string        `env:"PROVISIONING_HTTP_ADDRESS"`
	ProvisioningTLSCertFile       string        `env:"PROVISIONING_TLS_CERT_FILE"`
	ProvisioningTLSKeyFile        string        `env:"PROVISIONING_TLS_KEY_FILE"`
	ProvisioningClientCAFile      string        `env:"PROVISIONING_CLIENT_CA_FILE"`
	ProvisioningAllowedClientURIs []string      `env:"PROVISIONING_ALLOWED_CLIENT_URI_SANS"`
	ProvisioningRateLimitPerURI   int           `env:"PROVISIONING_RATE_LIMIT_PER_URI" envDefault:"600"`
	ProvisioningRateLimitWindow   time.Duration `env:"PROVISIONING_RATE_LIMIT_WINDOW" envDefault:"1m"`

	SMTPAddress              string        `env:"SMTP_ADDRESS" envDefault:"localhost:1025"`
	SMTPFrom                 string        `env:"SMTP_FROM" envDefault:"no-reply@localhost"`
	SMTPUsername             string        `env:"SMTP_USERNAME"`
	SMTPPassword             string        `env:"SMTP_PASSWORD"`
	SMTPStartTLS             bool          `env:"SMTP_STARTTLS" envDefault:"false"`
	WorkerPollInterval       time.Duration `env:"WORKER_POLL_INTERVAL" envDefault:"1s"`
	WorkerLease              time.Duration `env:"WORKER_LEASE" envDefault:"30s"`
	WorkerMaxAttempts        int           `env:"WORKER_MAX_ATTEMPTS" envDefault:"5"`
	AccessEmailRetention     time.Duration `env:"ACCESS_EMAIL_RETENTION" envDefault:"720h"`
	OrphanPrincipalRetention time.Duration `env:"ORPHAN_PRINCIPAL_RETENTION" envDefault:"720h"`
}

// AuthRedirectURL is derived from BaseURL rather than configured, so the
// redirect URI registered at the provider can never drift from the public URL
// the application actually serves.
func (c Config) AuthRedirectURL(providerID string) string {
	path := "/oidc/callback"
	switch providerID {
	case "google":
		path = "/oidc/google/callback"
	case "github":
		path = "/oauth/github/callback"
	}
	return strings.TrimSuffix(c.BaseURL, "/") + path
}

func (c Config) GitHubEnabled() bool {
	return strings.TrimSpace(c.AuthGitHubClientID) != "" && strings.TrimSpace(c.AuthGitHubClientSecret) != ""
}

func (c Config) GoogleEnabled() bool {
	return strings.TrimSpace(c.AuthGoogleClientID) != "" && strings.TrimSpace(c.AuthGoogleClientSecret) != ""
}

// PluginsSecretKeyBytes decodes PluginsSecretKey; nil disables plugin secrets.
func (c Config) PluginsSecretKeyBytes() []byte {
	if c.PluginsSecretKey == "" {
		return nil
	}
	key, _ := base64.StdEncoding.DecodeString(c.PluginsSecretKey)
	return key
}

func (c Config) Standalone() bool { return c.DeploymentMode == DeploymentStandalone }

func (c Config) OIDCEnabled() bool {
	return strings.TrimSpace(c.AuthOIDCIssuerURL) != "" && strings.TrimSpace(c.AuthOIDCClientID) != "" && strings.TrimSpace(c.AuthOIDCClientSecret) != ""
}

// TrustedProxyPrefixes parses TrustedProxies. A bare address is a single-host
// prefix. An empty list means the application is exposed directly and
// forwarding headers are never read.
func (c Config) TrustedProxyPrefixes() ([]netip.Prefix, error) {
	return parsePrefixes(c.TrustedProxies, "trusted proxy")
}

// SourceAllowedPrefixes parses SourceAllowedNetworks, the private and, outside
// production, loopback networks that source connectors may dial.
func (c Config) SourceAllowedPrefixes() ([]netip.Prefix, error) {
	return parsePrefixes(c.SourceAllowedNetworks, "source allowed network")
}

// CredentialKey is one source credential key: its identifier and its 32
// bytes. Errors about a key name its variable, never its value.
type CredentialKey struct {
	ID     string
	Secret []byte
}

var credentialKeyID = regexp.MustCompile(`^[a-z0-9._-]{1,32}$`)

// SourceCredentialKeys parses the current key, which seals source
// credentials, and the retired keys, which only open them during a rotation.
// Each is written id:base64 with a 32-byte key. Both empty means a deployment
// without credential storage; retired keys need a current key.
func (c Config) SourceCredentialKeys() (CredentialKey, []CredentialKey, error) {
	current := strings.TrimSpace(c.SourceCredentialKey)
	retiredValue := strings.TrimSpace(c.SourceCredentialRetiredKeys)
	if current == "" {
		if retiredValue != "" {
			return CredentialKey{}, nil, fmt.Errorf("%sSOURCE_CREDENTIAL_RETIRED_KEYS needs %sSOURCE_CREDENTIAL_KEY", Prefix, Prefix)
		}
		return CredentialKey{}, nil, nil
	}
	key, err := parseCredentialKey(current, Prefix+"SOURCE_CREDENTIAL_KEY")
	if err != nil {
		return CredentialKey{}, nil, err
	}
	seen := map[string]bool{key.ID: true}
	var retired []CredentialKey
	if retiredValue != "" {
		for _, value := range strings.Split(retiredValue, ",") {
			item, err := parseCredentialKey(strings.TrimSpace(value), Prefix+"SOURCE_CREDENTIAL_RETIRED_KEYS")
			if err != nil {
				return CredentialKey{}, nil, err
			}
			if seen[item.ID] {
				return CredentialKey{}, nil, fmt.Errorf("source credential key identifier %q is used twice", item.ID)
			}
			seen[item.ID] = true
			retired = append(retired, item)
		}
	}
	return key, retired, nil
}

func parseCredentialKey(value, variable string) (CredentialKey, error) {
	id, encoded, found := strings.Cut(value, ":")
	if !found || !credentialKeyID.MatchString(id) {
		return CredentialKey{}, fmt.Errorf("%s must be id:base64, with an id of 1 to 32 lower-case letters, digits, dots, underscores or hyphens", variable)
	}
	secret, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || len(secret) != 32 {
		return CredentialKey{}, fmt.Errorf("%s key %q must be 32 bytes in standard base64", variable, id)
	}
	return CredentialKey{ID: id, Secret: secret}, nil
}

func parsePrefixes(values []string, label string) ([]netip.Prefix, error) {
	prefixes := make([]netip.Prefix, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if !strings.Contains(value, "/") {
			addr, err := netip.ParseAddr(value)
			if err != nil {
				return nil, fmt.Errorf("%s %q must be an IP address or CIDR prefix", label, value)
			}
			addr = addr.Unmap()
			prefixes = append(prefixes, netip.PrefixFrom(addr, addr.BitLen()))
			continue
		}
		prefix, err := netip.ParsePrefix(value)
		if err != nil {
			return nil, fmt.Errorf("%s %q must be an IP address or CIDR prefix", label, value)
		}
		// Addresses are compared unmapped, so an IPv4 range written in its
		// mapped IPv6 form becomes that IPv4 range.
		if prefix.Addr().Is4In6() && prefix.Bits() >= 96 {
			prefix = netip.PrefixFrom(prefix.Addr().Unmap(), prefix.Bits()-96)
		}
		prefixes = append(prefixes, prefix.Masked())
	}
	return prefixes, nil
}

func Load() (Config, error) {
	var cfg Config
	if err := env.ParseWithOptions(&cfg, env.Options{Prefix: Prefix}); err != nil {
		return Config{}, fmt.Errorf("parse environment: %w", err)
	}
	if value, set := os.LookupEnv(Prefix + "OCR_CONCURRENCY"); !set || strings.TrimSpace(value) == "" {
		cfg.OCRConcurrency = min(2, cfg.ExtractionConcurrency)
	}
	if value, set := os.LookupEnv(Prefix + "INDEXING_CONCURRENCY"); !set || strings.TrimSpace(value) == "" {
		cfg.IndexingConcurrency = min(2, cfg.ExtractionConcurrency)
	}
	cfg.PluginEnv, cfg.pluginEnvErrors = pluginEnv(os.Environ())
	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func (c Config) Validate() error {
	var errs []error
	if c.DeletionRetention < time.Second || c.DeletionRetention > 3650*24*time.Hour {
		errs = append(errs, errors.New("deletion retention must be between one second and ten years"))
	}
	if c.PurgePollInterval < time.Second || c.PurgePollInterval > time.Hour {
		errs = append(errs, errors.New("purge poll interval must be between one second and one hour"))
	}

	switch c.Environment {
	case Development, Production:
	default:
		errs = append(errs, fmt.Errorf("environment must be %q or %q", Development, Production))
	}
	switch c.DeploymentMode {
	case DeploymentStandalone, DeploymentManaged:
	default:
		errs = append(errs, fmt.Errorf("deployment mode must be %q or %q", DeploymentStandalone, DeploymentManaged))
	}
	if strings.TrimSpace(c.HTTPAddress) == "" {
		errs = append(errs, errors.New("HTTP address must not be empty"))
	}
	if c.ShutdownTimeout <= 0 {
		errs = append(errs, errors.New("shutdown timeout must be positive"))
	}

	databaseURLs := []struct{ name, value string }{
		{"database URL", c.DatabaseURL},
		{"database migration URL", c.DatabaseMigrationURL},
		{"provisioning database URL", c.ProvisioningDatabaseURL},
		{"webhook database URL", c.WebhookDatabaseURL},
	}
	usernames := make(map[string]string, len(databaseURLs))
	for _, item := range databaseURLs {
		parsed, parseErr := validateDatabaseURL(item.name, item.value, c.Environment)
		if parseErr != nil {
			errs = append(errs, parseErr)
			continue
		}
		username := ""
		if parsed.User != nil {
			username = parsed.User.Username()
		}
		if c.Environment == Production {
			if username == "" {
				errs = append(errs, fmt.Errorf("production %s must contain a PostgreSQL username", item.name))
			} else if previous, exists := usernames[username]; exists {
				errs = append(errs, fmt.Errorf("production %s and %s must use distinct PostgreSQL usernames", previous, item.name))
			} else {
				usernames[username] = item.name
			}
		}
	}
	if c.DatabaseMaxConns < 0 {
		errs = append(errs, errors.New("database max connections must be zero (pgx default) or positive"))
	}

	baseURL, err := url.Parse(c.BaseURL)
	if err != nil || !baseURL.IsAbs() || baseURL.Host == "" {
		errs = append(errs, errors.New("base URL must be an absolute http or https URL"))
	} else if baseURL.Scheme != "http" && baseURL.Scheme != "https" {
		errs = append(errs, errors.New("base URL scheme must be http or https"))
	} else {
		if baseURL.User != nil || baseURL.RawQuery != "" || baseURL.Fragment != "" || (baseURL.Path != "" && baseURL.Path != "/") {
			errs = append(errs, errors.New("base URL must not contain credentials, a path, query, or fragment"))
		}
		if _, hostnameErr := tenantdomain.NormalizeHostname(strings.TrimSuffix(baseURL.Hostname(), ".")); hostnameErr != nil {
			errs = append(errs, errors.New("base URL hostname must be a valid ASCII DNS hostname"))
		}
		if c.Environment == Production && baseURL.Scheme != "https" {
			errs = append(errs, errors.New("production base URL must use https"))
		}
	}
	if c.SessionTTL <= 0 {
		errs = append(errs, errors.New("session TTL must be positive"))
	}
	if locales, err := i18n.Load(); err != nil {
		errs = append(errs, err)
	} else if _, ok := locales.Lookup(c.DefaultLocale); !ok {
		errs = append(errs, fmt.Errorf("default locale must be one of %v", locales.Supported()))
	}
	errs = append(errs, validateApplicationURL("console URL", c.ConsoleURL, c.Environment)...)
	errs = append(errs, validateApplicationURL("chat URL", c.ChatURL, c.Environment)...)
	errs = append(errs, validateSourceURL(c.SourceURL, c.Environment)...)
	if strings.ContainsRune(c.PluginsDir, 0) || strings.TrimSpace(c.PluginsDir) != c.PluginsDir {
		errs = append(errs, errors.New("plugins directory must not contain NUL or surrounding whitespace"))
	}
	if c.PluginsStartTimeout < time.Second || c.PluginsStartTimeout > 2*time.Minute {
		errs = append(errs, errors.New("plugins start timeout must be between one second and two minutes"))
	}
	if c.PluginsRestartCooldown < time.Second || c.PluginsRestartCooldown > time.Hour {
		errs = append(errs, errors.New("plugins restart cooldown must be between one second and one hour"))
	}
	if c.PluginsEventTimeout < time.Second || c.PluginsEventTimeout > 2*time.Minute {
		errs = append(errs, errors.New("plugins event timeout must be between one second and two minutes"))
	}
	if c.PluginsEventMaxAttempts < 1 || c.PluginsEventMaxAttempts > 100 {
		errs = append(errs, errors.New("plugins event max attempts must be between 1 and 100"))
	}
	// A page waits for its slots: the bound stays well under the write
	// timeout of the public server.
	if c.PluginsSlotTimeout < 50*time.Millisecond || c.PluginsSlotTimeout > 5*time.Second {
		errs = append(errs, errors.New("plugins slot timeout must be between 50 milliseconds and five seconds"))
	}
	if c.PluginsSecretKey != "" {
		if key, err := base64.StdEncoding.DecodeString(c.PluginsSecretKey); err != nil || len(key) != 32 {
			errs = append(errs, errors.New("plugins secret key must be standard base64 of exactly 32 bytes"))
		}
	}
	errs = append(errs, c.pluginEnvErrors...)
	for _, name := range slices.Sorted(maps.Keys(c.PluginEnv)) {
		for _, variable := range slices.Sorted(maps.Keys(c.PluginEnv[name])) {
			if err := checkPluginVariable(name, variable, c.PluginEnv[name][variable], c.Environment); err != nil {
				errs = append(errs, err)
			}
		}
	}
	if c.PluginsMemLimit != "" && !validMemLimit(c.PluginsMemLimit) {
		errs = append(errs, errors.New("plugins memory limit must be empty or a GOMEMLIMIT size such as 512MiB, at most 8 EiB"))
	}
	// Zero disables the cache. The upper bound keeps a suspended tenant or a
	// removed hostname from staying reachable for long after provisioning.
	if c.TenantCacheTTL < 0 || c.TenantCacheTTL > time.Minute {
		errs = append(errs, errors.New("tenant cache TTL must not be negative and must be at most one minute"))
	}
	errs = append(errs, validateCredentialPair("GitHub", c.AuthGitHubClientID, c.AuthGitHubClientSecret)...)
	errs = append(errs, validateCredentialPair("Google", c.AuthGoogleClientID, c.AuthGoogleClientSecret)...)

	oidcConfigured := c.AuthOIDCIssuerURL != "" || c.AuthOIDCClientID != "" || c.AuthOIDCClientSecret != ""
	if oidcConfigured {
		if strings.TrimSpace(c.AuthOIDCIssuerURL) == "" || strings.TrimSpace(c.AuthOIDCClientID) == "" || strings.TrimSpace(c.AuthOIDCClientSecret) == "" {
			errs = append(errs, errors.New("OIDC issuer URL, client ID, and client secret must be configured together"))
		} else {
			issuerURL, err := url.Parse(c.AuthOIDCIssuerURL)
			if err != nil || !issuerURL.IsAbs() || issuerURL.Host == "" {
				errs = append(errs, errors.New("OIDC issuer URL must be an absolute http or https URL"))
			} else if issuerURL.Scheme != "http" && issuerURL.Scheme != "https" {
				errs = append(errs, errors.New("OIDC issuer URL scheme must be http or https"))
			} else {
				if issuerURL.User != nil || issuerURL.RawQuery != "" || issuerURL.Fragment != "" {
					errs = append(errs, errors.New("OIDC issuer URL must not contain credentials, a query, or fragment"))
				}
				if c.Environment == Production && issuerURL.Scheme != "https" {
					errs = append(errs, errors.New("production OIDC issuer URL must use https"))
				}
			}
		}
		if !slices.Contains(c.AuthOIDCScopes, "openid") {
			errs = append(errs, errors.New("OIDC scopes must contain openid"))
		}
		if strings.TrimSpace(c.AuthOIDCProviderName) == "" {
			errs = append(errs, errors.New("OIDC provider name must not be empty"))
		}
	}
	if strings.TrimSpace(c.AuthOIDCPlatformPermissionsClaim) == "" || strings.ContainsAny(c.AuthOIDCPlatformPermissionsClaim, " \t\r\n") {
		errs = append(errs, errors.New("OIDC platform permissions claim must be a non-empty claim name without whitespace"))
	}
	if c.DevPlatformAdminEmail != "" {
		email := strings.TrimSpace(c.DevPlatformAdminEmail)
		if c.Environment != Development {
			errs = append(errs, errors.New("development platform admin email is allowed only in development"))
		}
		if email != strings.ToLower(email) || !strings.Contains(email, "@") || len(email) > 320 {
			errs = append(errs, errors.New("development platform admin email must be a normalized email address"))
		}
	}
	if c.Environment == Production && (c.GitHubEnabled() || c.GoogleEnabled()) {
		errs = append(errs, errors.New("production allows only the generic OpenID Connect provider"))
	}
	if c.AuthRequestTTL <= 0 {
		errs = append(errs, errors.New("authorization request TTL must be positive"))
	}
	if c.AuthHandoffTTL <= 0 || c.AuthHandoffTTL > time.Minute {
		errs = append(errs, errors.New("authentication handoff TTL must be positive and at most one minute"))
	}
	if c.AuthDiscoveryTimeout <= 0 || c.AuthDiscoveryTimeout > time.Minute {
		errs = append(errs, errors.New("authentication discovery timeout must be positive and at most one minute"))
	}
	if c.AuthProviderTimeout <= 0 || c.AuthProviderTimeout > time.Minute {
		errs = append(errs, errors.New("authentication provider timeout must be positive and at most one minute"))
	}
	if c.AuthRateLimitPerClient <= 0 {
		errs = append(errs, errors.New("authentication per-client rate limit must be positive"))
	}
	if c.AuthRateLimitGlobal <= 0 || c.AuthRateLimitGlobal < c.AuthRateLimitPerClient {
		errs = append(errs, errors.New("authentication global rate limit must be positive and at least the per-client limit"))
	}
	if _, err := c.TrustedProxyPrefixes(); err != nil {
		errs = append(errs, err)
	}
	if len(c.APIAudience) == 0 || len(c.APIAudience) > 255 || strings.ContainsFunc(c.APIAudience, func(r rune) bool { return unicode.IsSpace(r) || r == ',' }) {
		errs = append(errs, errors.New("API audience must hold 1 to 255 bytes with no whitespace or comma"))
	}
	if c.APIRateLimitPerMember <= 0 {
		errs = append(errs, errors.New("API per-member rate limit must be positive"))
	}
	if c.APIRateLimitWindow < time.Second || c.APIRateLimitWindow > time.Minute {
		errs = append(errs, errors.New("API rate limit window must be between 1s and 1m"))
	}
	if c.APIMaxBodyBytes < KiB || c.APIMaxBodyBytes > MiB {
		errs = append(errs, errors.New("API max body bytes must be between 1 KiB and 1 MiB"))
	}
	if _, err := c.SourceAllowedPrefixes(); err != nil {
		errs = append(errs, err)
	}
	// A connection test runs within the request: the bound keeps it, the
	// recording of its result and the page inside the 30-second write
	// timeout of the public server.
	if c.SourceTestTimeout <= 0 || c.SourceTestTimeout > 20*time.Second {
		errs = append(errs, errors.New("source test timeout must be positive and at most 20 seconds"))
	}
	if c.SourceDialTimeout <= 0 || c.SourceDialTimeout > c.SourceTestTimeout {
		errs = append(errs, errors.New("source dial timeout must be positive and at most the source test timeout"))
	}
	if _, _, err := c.SourceCredentialKeys(); err != nil {
		errs = append(errs, err)
	}
	if c.SyncInterval < 5*time.Minute || c.SyncInterval > 24*time.Hour {
		errs = append(errs, errors.New("sync interval must be between 5 minutes and 24 hours"))
	}
	if c.SyncFullInterval < c.SyncInterval || c.SyncFullInterval > 90*24*time.Hour {
		errs = append(errs, errors.New("sync full interval must be between the sync interval and 90 days"))
	}
	if c.SyncConcurrency < 1 || c.SyncConcurrency > 64 {
		errs = append(errs, errors.New("sync concurrency must be between 1 and 64"))
	}
	if c.SyncTenantConcurrency < 1 || c.SyncTenantConcurrency > c.SyncConcurrency {
		errs = append(errs, errors.New("sync tenant concurrency must be between 1 and the sync concurrency"))
	}
	if c.SyncLease < time.Minute || c.SyncLease > 30*time.Minute || c.SyncLease <= c.SourceDialTimeout {
		errs = append(errs, errors.New("sync lease must be between 1 and 30 minutes and longer than the source dial timeout"))
	}
	if c.SyncMaxBackoff < time.Minute || c.SyncMaxBackoff > 24*time.Hour {
		errs = append(errs, errors.New("sync max backoff must be between 1 minute and 24 hours"))
	}
	if c.SyncRunRetention < time.Hour || c.SyncRunRetention > 10*365*24*time.Hour {
		errs = append(errs, errors.New("sync run retention must be between 1 hour and 10 years"))
	}
	if c.ExtractionMaxBytes < MiB || c.ExtractionMaxBytes > GiB {
		errs = append(errs, errors.New("extraction max bytes must be between 1 MiB and 1 GiB"))
	}
	if c.ExtractionMaxExpanded < c.ExtractionMaxBytes || c.ExtractionMaxExpanded > 4*GiB {
		errs = append(errs, errors.New("extraction max expanded must be between the extraction max bytes and 4 GiB"))
	}
	if c.ExtractionTimeout < time.Minute || c.ExtractionTimeout > time.Hour {
		errs = append(errs, errors.New("extraction timeout must be between 1 minute and 1 hour"))
	}
	if c.ExtractionConcurrency < 1 || c.ExtractionConcurrency > 64 {
		errs = append(errs, errors.New("extraction concurrency must be between 1 and 64"))
	}
	if c.OCRModels != "" && (!filepath.IsAbs(c.OCRModels) || strings.ContainsAny(c.OCRModels, "\r\n\x00")) {
		errs = append(errs, errors.New("OCR models must be an absolute directory path"))
	}
	if c.OCRMaxPages < 1 || c.OCRMaxPages > 5000 {
		errs = append(errs, errors.New("OCR max pages must be between 1 and 5000"))
	}
	if c.OCRMaxPixels < 1 || c.OCRMaxPixels > 200_000_000 {
		errs = append(errs, errors.New("OCR max pixels must be between 1 and 200 million"))
	}
	if c.OCRConcurrency < 1 || c.OCRConcurrency > c.ExtractionConcurrency {
		errs = append(errs, errors.New("OCR concurrency must be between 1 and the extraction concurrency"))
	}
	errs = append(errs, c.validateEmbedding()...)
	if !indexProfilePattern.MatchString(c.IndexProfile) {
		errs = append(errs, errors.New("index profile must be a profile name followed by -v and its version"))
	}
	if c.IndexingConcurrency < 1 || c.IndexingConcurrency > c.ExtractionConcurrency {
		errs = append(errs, errors.New("indexing concurrency must be between 1 and the extraction concurrency"))
	}
	if c.IndexingTenantConcurrency < 1 || c.IndexingTenantConcurrency > c.IndexingConcurrency {
		errs = append(errs, errors.New("indexing tenant concurrency must be between 1 and the indexing concurrency"))
	}
	if c.IndexingLease < time.Minute || c.IndexingLease > 30*time.Minute {
		errs = append(errs, errors.New("indexing lease must be between 1 and 30 minutes"))
	}
	if c.IndexingMaxAttempts < 1 || c.IndexingMaxAttempts > 20 {
		errs = append(errs, errors.New("indexing max attempts must be between 1 and 20"))
	}
	if c.IndexingMaxBackoff < time.Minute || c.IndexingMaxBackoff > 24*time.Hour {
		errs = append(errs, errors.New("indexing max backoff must be between 1 minute and 24 hours"))
	}
	if c.IndexingMaxPassages < 100 || c.IndexingMaxPassages > 100_000 {
		errs = append(errs, errors.New("indexing max passages must be between 100 and 100000"))
	}

	if c.ProvisioningRateLimitPerURI <= 0 {
		errs = append(errs, errors.New("provisioning per-URI rate limit must be positive"))
	}
	if c.ProvisioningRateLimitWindow < time.Second || c.ProvisioningRateLimitWindow > time.Minute {
		errs = append(errs, errors.New("provisioning rate-limit window must be between one second and one minute"))
	}
	provisioningEnabled := strings.TrimSpace(c.ProvisioningHTTPAddress) != ""
	for resource, owner := range c.ResourceOwnership {
		if !slices.Contains(resourceTypes, resource) || (owner != "local" && owner != "control_plane") {
			errs = append(errs, errors.New("resource ownership must map a known resource type to local or control_plane"))
		}
		if owner == "control_plane" && !provisioningEnabled {
			errs = append(errs, errors.New("control-plane resource ownership requires the provisioning listener"))
		}
	}
	if c.DeploymentMode == DeploymentManaged && !provisioningEnabled {
		errs = append(errs, errors.New("managed deployment mode requires the external provisioning listener"))
	}
	if provisioningEnabled {
		for name, value := range map[string]string{
			"provisioning TLS certificate file": c.ProvisioningTLSCertFile,
			"provisioning TLS key file":         c.ProvisioningTLSKeyFile,
			"provisioning client CA file":       c.ProvisioningClientCAFile,
		} {
			if strings.TrimSpace(value) == "" {
				errs = append(errs, fmt.Errorf("%s must not be empty when provisioning is enabled", name))
			}
		}
		if len(c.ProvisioningAllowedClientURIs) == 0 {
			errs = append(errs, errors.New("provisioning allowed client URI SANs must not be empty when provisioning is enabled"))
		}
		seen := make(map[string]struct{}, len(c.ProvisioningAllowedClientURIs))
		for _, value := range c.ProvisioningAllowedClientURIs {
			value = strings.TrimSpace(value)
			parsed, err := url.Parse(value)
			if err != nil || !parsed.IsAbs() || parsed.Host == "" || parsed.User != nil || parsed.Fragment != "" {
				errs = append(errs, fmt.Errorf("provisioning allowed client URI SAN %q must be an absolute URI", value))
				continue
			}
			if _, exists := seen[value]; exists {
				errs = append(errs, fmt.Errorf("provisioning allowed client URI SAN %q is duplicated", value))
			}
			seen[value] = struct{}{}
		}
	}
	if strings.TrimSpace(c.SMTPAddress) == "" {
		errs = append(errs, errors.New("SMTP address must not be empty"))
	}
	if from := strings.TrimSpace(c.SMTPFrom); from == "" || !strings.Contains(from, "@") || strings.ContainsAny(from, "\r\n") {
		errs = append(errs, errors.New("SMTP from must be an email address"))
	}
	errs = append(errs, validateCredentialPair("SMTP", c.SMTPUsername, c.SMTPPassword)...)
	// net/smtp refuses PLAIN authentication over an unencrypted connection to
	// a remote host, so without STARTTLS every access email would fail at send
	// time instead of at startup.
	if c.Environment == Production && strings.TrimSpace(c.SMTPUsername) != "" && !c.SMTPStartTLS {
		errs = append(errs, errors.New("production SMTP authentication requires STARTTLS"))
	}
	if c.WorkerPollInterval <= 0 || c.WorkerPollInterval > time.Minute {
		errs = append(errs, errors.New("worker poll interval must be positive and at most one minute"))
	}
	if c.WorkerLease <= 0 || c.WorkerLease > 10*time.Minute {
		errs = append(errs, errors.New("worker lease must be positive and at most ten minutes"))
	}
	if c.WorkerMaxAttempts <= 0 || c.WorkerMaxAttempts > 100 {
		errs = append(errs, errors.New("worker max attempts must be between 1 and 100"))
	}
	if c.AccessEmailRetention <= 0 {
		errs = append(errs, errors.New("access email retention must be positive"))
	}
	if c.OrphanPrincipalRetention <= 0 {
		errs = append(errs, errors.New("orphan principal retention must be positive"))
	}

	if c.WebhookPollInterval <= 0 || c.WebhookPollInterval > time.Minute {
		errs = append(errs, errors.New("webhook poll interval must be positive and at most one minute"))
	}
	if c.WebhookTimeout <= 0 || c.WebhookTimeout > time.Minute {
		errs = append(errs, errors.New("webhook timeout must be positive and at most one minute"))
	}
	if c.WebhookLease <= c.WebhookTimeout || c.WebhookLease > 10*time.Minute {
		errs = append(errs, errors.New("webhook lease must exceed the timeout and be at most ten minutes"))
	}
	if c.WebhookMaxAttempts < 1 || c.WebhookMaxAttempts > 100 {
		errs = append(errs, errors.New("webhook max attempts must be between 1 and 100"))
	}
	if c.WebhookDeliveryLifetime <= c.WebhookLease || c.WebhookDeliveryRetention <= 0 || c.ChangeAuditRetention <= 0 || c.ChangePublicationRetention <= 0 {
		errs = append(errs, errors.New("webhook lifetime must exceed its lease and retention durations must be positive"))
	}
	if strings.TrimSpace(c.WebhookCAFile) != c.WebhookCAFile || strings.ContainsAny(c.WebhookCAFile, "\r\n\x00") {
		errs = append(errs, errors.New("webhook CA file must be empty or a valid path"))
	}
	return errors.Join(errs...)
}

func validateDatabaseURL(name, value string, environment Environment) (*url.URL, error) {
	parsed, err := url.Parse(value)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return nil, fmt.Errorf("%s must be an absolute PostgreSQL URL", name)
	}
	if parsed.Scheme != "postgres" && parsed.Scheme != "postgresql" {
		return nil, fmt.Errorf("%s scheme must be postgres or postgresql", name)
	}
	if environment == Production && parsed.Query().Get("sslmode") != "verify-full" {
		return nil, fmt.Errorf("production %s must set sslmode=verify-full", name)
	}
	return parsed, nil
}

// indexProfilePattern is the syntax of a profile identifier, as migration
// 000029 checks it.
var indexProfilePattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,47}-v[1-9][0-9]{0,5}$`)

// EmbeddingEnabled reports whether an embedding endpoint is configured.
func (c Config) EmbeddingEnabled() bool {
	return c.EmbeddingURL != ""
}

// maxEmbeddingAPIKeyBytes bounds the key sent in the Authorization header.
const maxEmbeddingAPIKeyBytes = 1024

// validateEmbedding never quotes the URL or the key: either may carry a
// secret.
func (c Config) validateEmbedding() []error {
	var errs []error
	if c.EmbeddingURL != "" {
		parsed, err := url.Parse(c.EmbeddingURL)
		switch {
		case err != nil || !parsed.IsAbs() || parsed.Host == "" || parsed.Hostname() == "" || parsed.Opaque != "":
			errs = append(errs, errors.New("embedding URL must be an absolute http or https URL with a host"))
		case parsed.Scheme != "http" && parsed.Scheme != "https":
			errs = append(errs, errors.New("embedding URL must use http or https"))
		case parsed.User != nil || parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" || strings.Contains(c.EmbeddingURL, "#"):
			errs = append(errs, errors.New("embedding URL must not hold userinfo, a query or a fragment"))
		case parsed.Scheme == "http" && c.Environment != Development && !loopbackHost(parsed.Hostname()):
			errs = append(errs, errors.New("embedding URL must use https outside development, except for a loopback host"))
		}
	}
	if len(c.EmbeddingAPIKey) > maxEmbeddingAPIKeyBytes || strings.ContainsFunc(c.EmbeddingAPIKey, func(r rune) bool { return r < 0x21 || r > 0x7e }) {
		errs = append(errs, errors.New("embedding API key must hold at most 1 KiB of visible ASCII characters"))
	}
	if c.EmbeddingAPIKey != "" && c.EmbeddingURL == "" {
		errs = append(errs, errors.New("embedding API key requires an embedding URL"))
	}
	if c.EmbeddingTimeout < time.Second || c.EmbeddingTimeout > 10*time.Minute {
		errs = append(errs, errors.New("embedding timeout must be between 1 second and 10 minutes"))
	}
	if c.EmbeddingBatchSize < 1 || c.EmbeddingBatchSize > 2048 {
		errs = append(errs, errors.New("embedding batch size must be between 1 and 2048"))
	}
	if c.EmbeddingConcurrency < 1 || c.EmbeddingConcurrency > 64 {
		errs = append(errs, errors.New("embedding concurrency must be between 1 and 64"))
	}
	return errs
}

func loopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	addr, err := netip.ParseAddr(host)
	return err == nil && addr.Unmap().IsLoopback()
}

func validateCredentialPair(name, clientID, clientSecret string) []error {
	if clientID == "" && clientSecret == "" {
		return nil
	}
	idSet := strings.TrimSpace(clientID) != ""
	secretSet := strings.TrimSpace(clientSecret) != ""
	if idSet && secretSet {
		return nil
	}
	return []error{fmt.Errorf("%s client ID and client secret must be configured together", name)}
}

// maxApplicationURLLength bounds an application link the shell renders.
const maxApplicationURLLength = 2048

// validateApplicationURL checks the link to another application of the
// deployment: empty, or an absolute http or https URL without credentials,
// query or fragment, and https in production.
func validateApplicationURL(name, value string, environment Environment) []error {
	if value == "" {
		return nil
	}
	parsed, err := url.Parse(value)
	switch {
	case len(value) > maxApplicationURLLength:
		return []error{fmt.Errorf("%s must be at most %d characters", name, maxApplicationURLLength)}
	case err != nil || !parsed.IsAbs() || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https"):
		return []error{fmt.Errorf("%s must be an absolute http or https URL", name)}
	case parsed.User != nil || parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" || strings.Contains(value, "#"):
		return []error{fmt.Errorf("%s must not contain credentials, a query or a fragment", name)}
	case environment == Production && parsed.Scheme != "https":
		return []error{fmt.Errorf("production %s must use https", name)}
	}
	return nil
}

func validateSourceURL(value string, environment Environment) []error {
	if value == "" {
		if environment != Development {
			return []error{errors.New("source code URL is required outside development")}
		}
		return nil
	}
	if len(value) > maxApplicationURLLength {
		return []error{fmt.Errorf("source code URL must be at most %d characters", maxApplicationURLLength)}
	}
	// A bare trailing "#" parses to an empty Fragment, so the raw value is checked.
	source, err := url.Parse(value)
	if err != nil || strings.TrimSpace(value) != value || !source.IsAbs() || source.Scheme != "https" || source.Hostname() == "" || source.User != nil || strings.Contains(value, "#") || !validPort(source.Port()) {
		return []error{errors.New("source code URL must be an absolute https URL without credentials or fragment")}
	}
	return nil
}

// validPort accepts no port or one from 1 to 65535: url.Parse only checks
// that a port is made of digits.
func validPort(port string) bool {
	if port == "" {
		return true
	}
	number, err := strconv.Atoi(port)
	return err == nil && number >= 1 && number <= 65535
}

// pluginEnv groups the RAG_PLUGIN_<NAME>__<VAR> variables of environ by
// plugin name. A malformed key becomes an error naming it, never its value.
func pluginEnv(environ []string) (PluginVariables, []error) {
	variables := PluginVariables{}
	var errs []error
	for _, entry := range environ {
		key, value, _ := strings.Cut(entry, "=")
		suffix, ok := strings.CutPrefix(key, PluginEnvPrefix)
		if !ok {
			continue
		}
		name, variable, ok := strings.Cut(suffix, "__")
		if !ok || len(name) > maxPluginNameLength || !pluginEnvName.MatchString(name) {
			errs = append(errs, fmt.Errorf("plugin variable %q must be %s<NAME>__<VAR>, where NAME is a plugin name in upper case with '-' as '_'", key, PluginEnvPrefix))
			continue
		}
		plugin := strings.ToLower(strings.ReplaceAll(name, "_", "-"))
		if variables[plugin] == nil {
			variables[plugin] = map[string]string{}
		}
		variables[plugin][variable] = value
	}
	return variables, errs
}

// checkPluginVariable refuses a variable a plugin could not receive as is.
// The error names the key, never the value.
func checkPluginVariable(plugin, variable, value string, environment Environment) error {
	key := PluginEnvPrefix + strings.ToUpper(strings.ReplaceAll(plugin, "-", "_")) + "__" + variable
	switch {
	case !pluginEnvVariable.MatchString(variable):
		return fmt.Errorf("plugin variable %q must name the variable after \"__\" in upper case, digits and underscores, starting with a letter", key)
	case variable == "GOMEMLIMIT" || strings.HasPrefix(variable, "PLUGIN_"):
		return fmt.Errorf("plugin variable %s sets %s, which the host sets itself", key, variable)
	case strings.ContainsRune(value, 0):
		return fmt.Errorf("plugin variable %s must not contain NUL", key)
	case variable == PluginDatabaseURLVariable:
		return checkPluginDatabaseURL(plugin, key, value, environment)
	}
	return nil
}

// PluginDatabaseURLVariable is the variable a plugin opens its database
// with; the host checks that it logs in as the plugin's own role.
const PluginDatabaseURLVariable = "DATABASE_URL"

// checkPluginDatabaseURL refuses a database URL that would not log in as
// rag_plugin_<plugin>, the role whose rights the plugin_api_v1 views and the
// plugin's own schema are granted to, so a plugin never receives a host
// role. A role name holds at most 63 bytes, and rag_plugin_platform is a
// group. Like the host URLs, it sets sslmode=verify-full in production. The
// error names the key, never the value.
func checkPluginDatabaseURL(plugin, key, value string, environment Environment) error {
	role := "rag_plugin_" + plugin
	if len(role) > 63 || plugin == "platform" {
		return fmt.Errorf("plugin variable %s is set, but plugin %s cannot have a database role: at most 52 characters, not platform", key, plugin)
	}
	parsed, err := validateDatabaseURL("plugin variable "+key, value, environment)
	if err != nil {
		return err
	}
	if parsed.User == nil {
		return fmt.Errorf("plugin variable %s must be a postgres:// URL with a user", key)
	}
	if user := parsed.User.Username(); user != role {
		return fmt.Errorf("plugin variable %s must log in as role %s", key, role)
	}
	// A user parameter would override the user of the URL.
	if parsed.Query().Has("user") {
		return fmt.Errorf("plugin variable %s must name its user before the host, not in a user parameter", key)
	}
	return nil
}

// validMemLimit accepts a GOMEMLIMIT size that the Go runtime of a plugin can
// parse: a byte count with an optional binary unit, within an int64.
func validMemLimit(value string) bool {
	match := pluginsMemLimitPattern.FindStringSubmatch(value)
	if match == nil {
		return false
	}
	number, err := strconv.ParseInt(strings.TrimSuffix(value, match[1]), 10, 64)
	if err != nil {
		return false
	}
	shift := map[string]uint{"": 0, "B": 0, "KiB": 10, "MiB": 20, "GiB": 30, "TiB": 40}[match[1]]
	return number <= math.MaxInt64>>shift
}
