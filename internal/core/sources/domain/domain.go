// Package domain holds the source, its scope, its provider locations, the
// classified outcome of a connection test, and what discovery returns.
package domain

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

var (
	// ErrInvalidScope reports a tenant, organization or actor that is not
	// usable as the scope of a source operation.
	ErrInvalidScope = errors.New("invalid source scope")
	// ErrInvalidSource reports source fields that break a rule of this
	// package. Its message never quotes a field value.
	ErrInvalidSource = errors.New("invalid source")
	ErrNotFound      = errors.New("source not found")
	// ErrConflict reports a name already used in the organization, or a
	// source that changed while an operation was based on its previous state.
	ErrConflict = errors.New("source conflict")
	// ErrOwnerDeleted reports a write refused because the tenant or the
	// organization of its scope is deleted.
	ErrOwnerDeleted = errors.New("source owner is deleted")
	// ErrProviderUnavailable reports a provider no connector serves.
	ErrProviderUnavailable = errors.New("source provider unavailable")
)

var (
	canonicalUUID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	requestID     = regexp.MustCompile(`^[0-9a-f]{32}$`)
	// S3 bucket names: 3 to 63 lower-case letters, digits, dots and hyphens,
	// starting and ending with a letter or a digit.
	bucketName = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)
	regionName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	// A DNS host name of letters, digits and hyphens per label.
	hostName = regexp.MustCompile(`^(?i)[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)*$`)
	// The name of a plugin, as the plugin host accepts it.
	pluginName = regexp.MustCompile(`^[a-z](-?[a-z0-9])*$`)
)

const (
	maxNameLength   = 100
	maxPrefixLength = 1024
	maxShareLength  = 80
	maxHostLength   = 253
	defaultSMBPort  = 445

	maxPluginNameLength      = 63
	maxPluginReferenceLength = 256
	maxPluginLabelLength     = 200
)

// Scope names the tenant and the organization a source operation runs for.
// The zero value is invalid: build a Scope with NewScope.
type Scope struct {
	tenantID       string
	organizationID string
}

// NewScope accepts canonical lower-case UUIDs only.
func NewScope(tenantID, organizationID string) (Scope, error) {
	if !canonicalUUID.MatchString(tenantID) {
		return Scope{}, fmt.Errorf("%w: tenant is not a canonical UUID", ErrInvalidScope)
	}
	if !canonicalUUID.MatchString(organizationID) {
		return Scope{}, fmt.Errorf("%w: organization is not a canonical UUID", ErrInvalidScope)
	}
	return Scope{tenantID: tenantID, organizationID: organizationID}, nil
}

func (s Scope) TenantID() string       { return s.tenantID }
func (s Scope) OrganizationID() string { return s.organizationID }

// Validate refuses the zero Scope.
func (s Scope) Validate() error {
	if s.tenantID == "" || s.organizationID == "" {
		return fmt.Errorf("%w: missing tenant or organization", ErrInvalidScope)
	}
	return nil
}

// Actor is the member who changes a source, recorded with the request that
// carried the change.
type Actor struct {
	UserID    string
	RequestID string
}

func (a Actor) Validate() error {
	if !canonicalUUID.MatchString(a.UserID) {
		return fmt.Errorf("%w: actor is not a canonical UUID", ErrInvalidScope)
	}
	if !requestID.MatchString(a.RequestID) {
		return fmt.Errorf("%w: request identifier is not 32 hexadecimal digits", ErrInvalidScope)
	}
	return nil
}

// ValidateID accepts the canonical lower-case UUID of a source.
func ValidateID(id string) error {
	if !canonicalUUID.MatchString(id) {
		return fmt.Errorf("%w: identifier is not a canonical UUID", ErrInvalidSource)
	}
	return nil
}

// Provider is the external system a source points at. The set is closed: a
// new provider is a new value and a new connector adapter. ProviderPlugin
// covers every system a connector plugin reaches: the location of the source
// names the plugin.
type Provider string

const (
	ProviderS3     Provider = "s3"
	ProviderSMB    Provider = "smb"
	ProviderPlugin Provider = "plugin"
)

// Providers lists every provider, in a stable order.
func Providers() []Provider { return []Provider{ProviderS3, ProviderSMB, ProviderPlugin} }

func ParseProvider(value string) (Provider, error) {
	for _, provider := range Providers() {
		if string(provider) == value {
			return provider, nil
		}
	}
	return "", fmt.Errorf("%w: unknown provider", ErrInvalidSource)
}

// State says whether RAG works with a source. A disabled source keeps its
// configuration and is never synchronized.
type State string

const (
	StateActive   State = "active"
	StateDisabled State = "disabled"
)

func ParseState(value string) (State, error) {
	switch State(value) {
	case StateActive, StateDisabled:
		return State(value), nil
	}
	return "", fmt.Errorf("%w: unknown state", ErrInvalidSource)
}

// S3Location is where an S3-compatible source reads: an endpoint, an optional
// region, a bucket and an optional key prefix. It carries no credential.
type S3Location struct {
	Endpoint string
	Region   string
	Bucket   string
	Prefix   string
}

// SMBLocation is where an SMB source reads: a host, a port, a share and an
// optional directory path inside it. It carries no credential.
type SMBLocation struct {
	Host  string
	Port  int
	Share string
	Path  string
}

// PluginLocation is where a source served by a connector plugin reads: the
// plugin, and the reference the plugin issued for one of the locations it
// offers the organization. The plugin keeps the account, the credential and
// the place the reference stands for; RAG keeps none of them. Label is the
// name the plugin gave the location when the source last chose it.
type PluginLocation struct {
	Plugin    string
	Reference string
	Label     string
}

// PluginConnector is a connector plugin an organization can declare sources
// for, and the locations it offers that organization.
type PluginConnector struct {
	Plugin      string
	DisplayName string
	Locations   []PluginLocation
}

// Source is a connection to an external document system, owned by one
// organization. Exactly one location is set, the one of its provider.
type Source struct {
	ID       string
	Provider Provider
	Name     string
	S3       *S3Location
	SMB      *SMBLocation
	Plugin   *PluginLocation
	State    State
	// LastTest is the result of the last connection test, absent until the
	// source is first tested.
	LastTest *TestResult
	// CredentialSetAt is when the credential of the source was last saved,
	// absent while it has none. The credential itself is never read back.
	CredentialSetAt *time.Time
	UpdatedAt       time.Time
}

// Normalize trims the fields a person types, fills the SMB default port, and
// validates the result. It never returns a field value in an error.
func Normalize(item Source) (Source, error) {
	if _, err := ParseProvider(string(item.Provider)); err != nil {
		return Source{}, err
	}
	if _, err := ParseState(string(item.State)); err != nil {
		return Source{}, err
	}
	name, err := normalizeName(item.Name)
	if err != nil {
		return Source{}, err
	}
	item.Name = name
	switch item.Provider {
	case ProviderS3:
		if item.S3 == nil || item.SMB != nil || item.Plugin != nil {
			return Source{}, fmt.Errorf("%w: an S3 source takes an S3 location only", ErrInvalidSource)
		}
		location, err := normalizeS3(*item.S3)
		if err != nil {
			return Source{}, err
		}
		item.S3 = &location
	case ProviderSMB:
		if item.SMB == nil || item.S3 != nil || item.Plugin != nil {
			return Source{}, fmt.Errorf("%w: an SMB source takes an SMB location only", ErrInvalidSource)
		}
		location, err := normalizeSMB(*item.SMB)
		if err != nil {
			return Source{}, err
		}
		item.SMB = &location
	case ProviderPlugin:
		if item.Plugin == nil || item.S3 != nil || item.SMB != nil {
			return Source{}, fmt.Errorf("%w: a plugin source takes a plugin location only", ErrInvalidSource)
		}
		location, err := NormalizePluginLocation(*item.Plugin)
		if err != nil {
			return Source{}, err
		}
		item.Plugin = &location
	}
	return item, nil
}

func normalizeName(value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" || utf8.RuneCountInString(value) > maxNameLength || !printable(value) {
		return "", fmt.Errorf("%w: the name must hold 1 to %d printable characters", ErrInvalidSource, maxNameLength)
	}
	return value, nil
}

func normalizeS3(location S3Location) (S3Location, error) {
	endpoint, err := url.Parse(strings.TrimSpace(location.Endpoint))
	if err != nil || !endpoint.IsAbs() || endpoint.Host == "" || endpoint.Opaque != "" {
		return S3Location{}, fmt.Errorf("%w: the endpoint must be an absolute URL", ErrInvalidSource)
	}
	// Plain HTTP stays possible here: the connector refuses it in production.
	if endpoint.Scheme != "https" && endpoint.Scheme != "http" {
		return S3Location{}, fmt.Errorf("%w: the endpoint scheme must be https or http", ErrInvalidSource)
	}
	if endpoint.User != nil || endpoint.RawQuery != "" || endpoint.Fragment != "" || (endpoint.Path != "" && endpoint.Path != "/") {
		return S3Location{}, fmt.Errorf("%w: the endpoint must not carry credentials, a path, a query or a fragment", ErrInvalidSource)
	}
	if err := validateHost(endpoint.Hostname()); err != nil {
		return S3Location{}, err
	}
	location.Endpoint = endpoint.Scheme + "://" + strings.ToLower(endpoint.Host)
	location.Region = strings.TrimSpace(location.Region)
	if location.Region != "" && !regionName.MatchString(location.Region) {
		return S3Location{}, fmt.Errorf("%w: the region must be lower-case letters, digits and hyphens", ErrInvalidSource)
	}
	location.Bucket = strings.TrimSpace(location.Bucket)
	if !bucketName.MatchString(location.Bucket) || strings.Contains(location.Bucket, "..") {
		return S3Location{}, fmt.Errorf("%w: the bucket name is not valid", ErrInvalidSource)
	}
	if location.Prefix, err = normalizePath(location.Prefix, "/"); err != nil {
		return S3Location{}, err
	}
	return location, nil
}

func normalizeSMB(location SMBLocation) (SMBLocation, error) {
	location.Host = strings.ToLower(strings.TrimSpace(location.Host))
	if err := validateHost(location.Host); err != nil {
		return SMBLocation{}, err
	}
	if location.Port == 0 {
		location.Port = defaultSMBPort
	}
	if location.Port < 1 || location.Port > 65535 {
		return SMBLocation{}, fmt.Errorf("%w: the port must be between 1 and 65535", ErrInvalidSource)
	}
	location.Share = strings.TrimSpace(location.Share)
	if location.Share == "" || utf8.RuneCountInString(location.Share) > maxShareLength || !printable(location.Share) ||
		strings.ContainsAny(location.Share, `\/:*?"<>|`) {
		return SMBLocation{}, fmt.Errorf("%w: the share name is not valid", ErrInvalidSource)
	}
	path, err := normalizePath(strings.ReplaceAll(location.Path, `\`, "/"), "/")
	if err != nil {
		return SMBLocation{}, err
	}
	location.Path = path
	return location, nil
}

// NormalizePluginLocation validates what a connector plugin said of a
// location. The reference is kept as issued: it is an identifier of the
// plugin, not text a person types.
func NormalizePluginLocation(location PluginLocation) (PluginLocation, error) {
	if len(location.Plugin) > maxPluginNameLength || !pluginName.MatchString(location.Plugin) {
		return PluginLocation{}, fmt.Errorf("%w: the plugin name is not valid", ErrInvalidSource)
	}
	if location.Reference == "" || len(location.Reference) > maxPluginReferenceLength || !printable(location.Reference) {
		return PluginLocation{}, fmt.Errorf("%w: the location reference must hold 1 to %d printable bytes", ErrInvalidSource, maxPluginReferenceLength)
	}
	location.Label = strings.TrimSpace(location.Label)
	if location.Label == "" || utf8.RuneCountInString(location.Label) > maxPluginLabelLength || !printable(location.Label) {
		return PluginLocation{}, fmt.Errorf("%w: the location label must hold 1 to %d printable characters", ErrInvalidSource, maxPluginLabelLength)
	}
	return location, nil
}

// validateHost accepts a DNS host name or an IP address literal. Which
// addresses a connector may reach is decided when it dials, not here.
func validateHost(host string) error {
	if host == "" || len(host) > maxHostLength {
		return fmt.Errorf("%w: the host is missing or too long", ErrInvalidSource)
	}
	if net.ParseIP(strings.Trim(host, "[]")) != nil || hostName.MatchString(host) {
		return nil
	}
	return fmt.Errorf("%w: the host is not a host name or an IP address", ErrInvalidSource)
}

// normalizePath trims a relative path below the location root. It refuses an
// absolute path and any ".." segment, so a source never reaches above the
// root its administrator chose.
func normalizePath(value, separator string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", nil
	}
	if len(value) > maxPrefixLength || !printable(value) || strings.HasPrefix(value, separator) {
		return "", fmt.Errorf("%w: the path must be relative, printable and at most %d bytes", ErrInvalidSource, maxPrefixLength)
	}
	for _, segment := range strings.Split(value, separator) {
		if segment == ".." {
			return "", fmt.Errorf("%w: the path must not climb above its root", ErrInvalidSource)
		}
	}
	return value, nil
}

func printable(value string) bool {
	if !utf8.ValidString(value) {
		return false
	}
	for _, r := range value {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// TestOutcome is the classified result of a connection test. RAG keeps the
// class only, never the message of a provider, which may echo part of a
// request.
type TestOutcome string

const (
	TestSucceeded TestOutcome = "succeeded"
	// TestUnreachable: no connection could be established, including a
	// failed TLS handshake.
	TestUnreachable TestOutcome = "unreachable"
	// TestAddressRefused: the endpoint resolves to an address the operator
	// does not let connectors reach.
	TestAddressRefused    TestOutcome = "address_refused"
	TestCredentialRefused TestOutcome = "credential_refused"
	TestPermissionMissing TestOutcome = "permission_missing"
	TestLocationMissing   TestOutcome = "location_missing"
	// TestFailed: the provider answered in a way no other class describes.
	TestFailed TestOutcome = "failed"
)

// TestProviderUnavailable is what a connector answers a test it could not
// ask its provider for, because what serves the provider is away: it says
// nothing of the source, is not one of TestOutcomes, and is never recorded.
const TestProviderUnavailable TestOutcome = "provider_unavailable"

// TestOutcomes lists every outcome, in a stable order.
func TestOutcomes() []TestOutcome {
	return []TestOutcome{TestSucceeded, TestUnreachable, TestAddressRefused, TestCredentialRefused, TestPermissionMissing, TestLocationMissing, TestFailed}
}

func ParseTestOutcome(value string) (TestOutcome, error) {
	for _, outcome := range TestOutcomes() {
		if string(outcome) == value {
			return outcome, nil
		}
	}
	return "", fmt.Errorf("%w: unknown test outcome", ErrInvalidSource)
}

// TestResult is a connection test outcome and when it was obtained.
type TestResult struct {
	Outcome  TestOutcome
	TestedAt time.Time
}

// Capabilities are the optional capabilities a provider declares. A provider
// declares a capability it lacks as absent; its connector never emulates it.
type Capabilities struct {
	// IncrementalChanges: the provider reports what changed since a change
	// token, removals included, so a synchronization need not walk the
	// whole source. A provider whose locations differ, as the connector
	// plugins, declares it and refuses the change token of one that does
	// not: domain.ErrChangesRefused is then the absent capability.
	IncrementalChanges bool
	ChangeEvents       bool
	NativePermissions  bool
	// ContentFingerprint: Item.Fingerprint is a reliable digest of the
	// content. An entity tag never is one.
	ContentFingerprint bool
}

// Item is one document discovery found in a source.
type Item struct {
	// ID is the stable identifier of the item in the source.
	ID   string
	Name string
	// Path locates the item in the source, relative to the folder of the
	// source location: an S3 prefix need not end at a folder.
	Path string
	Size int64
	// ContentType is empty when the provider does not report one.
	ContentType string
	ModifiedAt  time.Time
	// Version is the version or change indicator the provider reports. It
	// says that the item changed, never what its content is.
	Version string
	// Fingerprint is set only by a provider declaring ContentFingerprint.
	Fingerprint string
}

// MaxPageLength bounds the items one discovery page may ask for.
const MaxPageLength = 1000

// ErrCursorRefused reports a discovery cursor the provider no longer
// accepts, or one that was issued for another location: the caller restarts
// the listing from its first page.
var ErrCursorRefused = errors.New("discovery cursor refused")

// Classified is implemented by the provider failures a connector returns:
// the class of the failure, in the classes of a connection test, without the
// message of the provider.
type Classified interface {
	error
	Outcome() TestOutcome
}

// Page is one page of discovery. An empty Next ends the listing.
type Page struct {
	Items []Item
	Next  string
	// ChangeToken, on the last page of a provider declaring
	// IncrementalChanges, is where its changes start for this listing: every
	// change made since the first page was asked for comes after it. Empty
	// when the provider reports none.
	ChangeToken string
}

// ErrChangesRefused reports a change token the provider no longer accepts,
// or changes it cannot report as items and removals: the caller walks a
// complete discovery again.
var ErrChangesRefused = errors.New("change token refused")

// Change is one change a provider reports since a change token: an item that
// appeared or changed, or, with Removed, an item that left the source, of
// which only the ID counts.
type Change struct {
	Item    Item
	Removed bool
}

// ChangePage is one page of the changes of a source. Next is the token
// after the page, and More says that another page follows it now.
type ChangePage struct {
	Changes []Change
	Next    string
	More    bool
}

// Audit facts of sources. The subject and the actions follow the product fact
// rules of the change journal: <subject>.<verb>.
const (
	Subject            = "source"
	EventCreated       = "source.created"
	EventUpdated       = "source.updated"
	EventStatusChanged = "source.status_changed"
	EventDeleted       = "source.deleted"
	// EventCredentialReplaced records who replaced the credential of a
	// source, never the credential.
	EventCredentialReplaced = "source.credential_replaced"
)

var (
	// ErrInvalidCredential reports credential fields that break a rule of
	// this package. Its message never quotes a field value.
	ErrInvalidCredential = errors.New("invalid source credential")
	// ErrCredentialMissing reports a source that has no credential yet.
	ErrCredentialMissing = errors.New("source credential missing")
	// ErrCredentialUnavailable reports a deployment without a credential
	// key: credentials can be neither saved nor used.
	ErrCredentialUnavailable = errors.New("source credential key unavailable")
	// ErrCredentialUnreadable reports a stored credential that does not open:
	// its key is not configured, or the record was changed or moved.
	ErrCredentialUnreadable = errors.New("source credential unreadable")
)

const (
	maxCredentialFieldLength = 256
	redacted                 = "[redacted]"
)

// Credential is what a connector needs to authenticate to its provider.
// Exactly one part is set, the one of its provider; a plugin source has
// none, since its plugin keeps the credential. It is write-only: no
// read of a source returns it, and it formats, logs and encodes as a fixed
// marker whatever verb or encoder is used.
type Credential struct {
	Provider Provider
	S3       *S3Credential
	SMB      *SMBCredential
}

// S3Credential is an access key of an S3-compatible service.
type S3Credential struct {
	AccessKeyID     string
	SecretAccessKey string
}

// SMBCredential is an account of an SMB server. Domain is empty for a local
// account.
type SMBCredential struct {
	Username string
	Password string
	Domain   string
}

func (Credential) String() string                  { return redacted }
func (Credential) GoString() string                { return redacted }
func (Credential) Format(f fmt.State, _ rune)      { _, _ = f.Write([]byte(redacted)) }
func (Credential) LogValue() slog.Value            { return slog.StringValue(redacted) }
func (Credential) MarshalJSON() ([]byte, error)    { return []byte(`"` + redacted + `"`), nil }
func (Credential) MarshalText() ([]byte, error)    { return []byte(redacted), nil }
func (S3Credential) String() string                { return redacted }
func (S3Credential) GoString() string              { return redacted }
func (S3Credential) Format(f fmt.State, _ rune)    { _, _ = f.Write([]byte(redacted)) }
func (S3Credential) LogValue() slog.Value          { return slog.StringValue(redacted) }
func (S3Credential) MarshalJSON() ([]byte, error)  { return []byte(`"` + redacted + `"`), nil }
func (S3Credential) MarshalText() ([]byte, error)  { return []byte(redacted), nil }
func (SMBCredential) String() string               { return redacted }
func (SMBCredential) GoString() string             { return redacted }
func (SMBCredential) Format(f fmt.State, _ rune)   { _, _ = f.Write([]byte(redacted)) }
func (SMBCredential) LogValue() slog.Value         { return slog.StringValue(redacted) }
func (SMBCredential) MarshalJSON() ([]byte, error) { return []byte(`"` + redacted + `"`), nil }
func (SMBCredential) MarshalText() ([]byte, error) { return []byte(redacted), nil }

// NormalizeCredential validates a credential for a source of provider. It
// trims nothing: a secret is kept as typed. Its errors never quote a value.
func NormalizeCredential(provider Provider, item Credential) (Credential, error) {
	if item.Provider != provider {
		return Credential{}, fmt.Errorf("%w: the credential is for another provider", ErrInvalidCredential)
	}
	switch provider {
	case ProviderS3:
		if item.S3 == nil || item.SMB != nil || !credentialField(item.S3.AccessKeyID, true) || !credentialField(item.S3.SecretAccessKey, true) {
			return Credential{}, fmt.Errorf("%w: an S3 credential takes an access key identifier and a secret of 1 to %d printable characters", ErrInvalidCredential, maxCredentialFieldLength)
		}
	case ProviderSMB:
		if item.SMB == nil || item.S3 != nil || !credentialField(item.SMB.Username, true) || !credentialField(item.SMB.Password, true) || !credentialField(item.SMB.Domain, false) {
			return Credential{}, fmt.Errorf("%w: an SMB credential takes a user name and a password of 1 to %d printable characters, and an optional domain", ErrInvalidCredential, maxCredentialFieldLength)
		}
	case ProviderPlugin:
		return Credential{}, fmt.Errorf("%w: the plugin of a plugin source keeps its credential", ErrInvalidCredential)
	default:
		return Credential{}, fmt.Errorf("%w: unknown provider", ErrInvalidCredential)
	}
	return item, nil
}

func credentialField(value string, required bool) bool {
	if value == "" {
		return !required
	}
	return len(value) <= maxCredentialFieldLength && printable(value)
}
