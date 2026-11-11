package domain

import (
	"errors"
	"regexp"
	"strings"
	"testing"
)

const (
	tenant       = "0b9f6d1e-5a52-4d0a-9d3e-6f1f0a3c2b10"
	organization = "7c1d2e3f-4a5b-4c6d-8e7f-901a2b3c4d5e"
)

func s3Source() Source {
	return Source{Provider: ProviderS3, Name: "  Archives  ", State: StateActive,
		S3: &S3Location{Endpoint: " https://S3.Example.com:9000/ ", Region: "eu-west-3", Bucket: "team-archives", Prefix: "reports/2026"}}
}

func smbSource() Source {
	return Source{Provider: ProviderSMB, Name: "Shared drive", State: StateDisabled,
		SMB: &SMBLocation{Host: "Files.Example.com", Share: "documents", Path: `legal\contracts`}}
}

func TestNewScopeAcceptsCanonicalUUIDsOnly(t *testing.T) {
	scope, err := NewScope(tenant, organization)
	if err != nil || scope.TenantID() != tenant || scope.OrganizationID() != organization || scope.Validate() != nil {
		t.Fatalf("scope = %+v, %v", scope, err)
	}
	for _, pair := range [][2]string{{"", organization}, {tenant, ""}, {strings.ToUpper(tenant), organization}, {tenant, organization + " "}} {
		if _, err := NewScope(pair[0], pair[1]); !errors.Is(err, ErrInvalidScope) {
			t.Errorf("NewScope(%q, %q) = %v, want ErrInvalidScope", pair[0], pair[1], err)
		}
	}
	if err := (Scope{}).Validate(); !errors.Is(err, ErrInvalidScope) {
		t.Fatalf("zero scope = %v, want ErrInvalidScope", err)
	}
}

func TestActorNeedsAMemberAndARequest(t *testing.T) {
	valid := Actor{UserID: organization, RequestID: strings.Repeat("a", 32)}
	if err := valid.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, actor := range []Actor{{RequestID: valid.RequestID}, {UserID: valid.UserID}, {UserID: valid.UserID, RequestID: strings.Repeat("A", 32)}} {
		if err := actor.Validate(); !errors.Is(err, ErrInvalidScope) {
			t.Errorf("actor %+v = %v, want ErrInvalidScope", actor, err)
		}
	}
}

func TestNormalizeTrimsAndFillsDefaults(t *testing.T) {
	item, err := Normalize(s3Source())
	if err != nil {
		t.Fatal(err)
	}
	if item.Name != "Archives" || item.S3.Endpoint != "https://s3.example.com:9000" || item.S3.Bucket != "team-archives" {
		t.Fatalf("S3 source = %+v %+v", item, *item.S3)
	}
	item, err = Normalize(smbSource())
	if err != nil {
		t.Fatal(err)
	}
	if item.SMB.Host != "files.example.com" || item.SMB.Port != 445 || item.SMB.Path != "legal/contracts" {
		t.Fatalf("SMB location = %+v", *item.SMB)
	}
	ipv6 := s3Source()
	ipv6.S3.Endpoint = "http://[fd00::10]:9000"
	if _, err := Normalize(ipv6); err != nil {
		t.Fatalf("an IP literal endpoint is a host: %v", err)
	}
}

func TestNormalizeRefusesInvalidSources(t *testing.T) {
	cases := map[string]func(*Source){
		"unknown provider":          func(s *Source) { s.Provider = "ftp" },
		"unknown state":             func(s *Source) { s.State = "paused" },
		"blank name":                func(s *Source) { s.Name = "   " },
		"long name":                 func(s *Source) { s.Name = strings.Repeat("n", 101) },
		"control character in name": func(s *Source) { s.Name = "a\nb" },
		"missing location":          func(s *Source) { s.S3 = nil },
		"two locations":             func(s *Source) { s.SMB = &SMBLocation{Host: "h", Share: "s"} },
		"relative endpoint":         func(s *Source) { s.S3.Endpoint = "s3.example.com" },
		"endpoint scheme":           func(s *Source) { s.S3.Endpoint = "ftp://s3.example.com" },
		"credentials in endpoint":   func(s *Source) { s.S3.Endpoint = "https://key:secret@s3.example.com" },
		"path in endpoint":          func(s *Source) { s.S3.Endpoint = "https://s3.example.com/bucket" },
		"query in endpoint":         func(s *Source) { s.S3.Endpoint = "https://s3.example.com?x=1" },
		"bad host":                  func(s *Source) { s.S3.Endpoint = "https://exa_mple.com" },
		"bad region":                func(s *Source) { s.S3.Region = "EU West" },
		"short bucket":              func(s *Source) { s.S3.Bucket = "ab" },
		"upper-case bucket":         func(s *Source) { s.S3.Bucket = "Archives" },
		"bucket with two dots":      func(s *Source) { s.S3.Bucket = "a..b" },
		"absolute prefix":           func(s *Source) { s.S3.Prefix = "/reports" },
		"prefix climbing":           func(s *Source) { s.S3.Prefix = "reports/../secrets" },
		"long prefix":               func(s *Source) { s.S3.Prefix = strings.Repeat("p", 1025) },
		"control character in path": func(s *Source) { s.S3.Prefix = "a\x00b" },
	}
	for name, change := range cases {
		item := s3Source()
		location := *item.S3
		item.S3 = &location
		change(&item)
		if _, err := Normalize(item); !errors.Is(err, ErrInvalidSource) {
			t.Errorf("%s: Normalize = %v, want ErrInvalidSource", name, err)
		}
	}
	smbCases := map[string]func(*SMBLocation){
		"missing host":       func(l *SMBLocation) { l.Host = "" },
		"host with a scheme": func(l *SMBLocation) { l.Host = "smb://files" },
		"port":               func(l *SMBLocation) { l.Port = 70000 },
		"empty share":        func(l *SMBLocation) { l.Share = " " },
		"share separator":    func(l *SMBLocation) { l.Share = "a/b" },
		"absolute path":      func(l *SMBLocation) { l.Path = `\legal` },
		"path climbing":      func(l *SMBLocation) { l.Path = `legal\..\..` },
	}
	for name, change := range smbCases {
		item := smbSource()
		location := *item.SMB
		change(&location)
		item.SMB = &location
		if _, err := Normalize(item); !errors.Is(err, ErrInvalidSource) {
			t.Errorf("%s: Normalize = %v, want ErrInvalidSource", name, err)
		}
	}
}

// A field value can be personal data or point at an internal network: an
// error names the rule, never the value.
func TestNormalizeErrorsQuoteNoValue(t *testing.T) {
	item := s3Source()
	item.S3.Endpoint = "https://key:topsecret@internal.example.com"
	_, err := Normalize(item)
	if err == nil || strings.Contains(err.Error(), "topsecret") || strings.Contains(err.Error(), "internal.example.com") {
		t.Fatalf("error = %v", err)
	}
}

func TestClosedValueSets(t *testing.T) {
	for _, provider := range Providers() {
		if parsed, err := ParseProvider(string(provider)); err != nil || parsed != provider {
			t.Errorf("provider %q = %q, %v", provider, parsed, err)
		}
	}
	for _, outcome := range TestOutcomes() {
		if parsed, err := ParseTestOutcome(string(outcome)); err != nil || parsed != outcome {
			t.Errorf("outcome %q = %q, %v", outcome, parsed, err)
		}
	}
	if _, err := ParseTestOutcome("timeout"); !errors.Is(err, ErrInvalidSource) {
		t.Fatalf("unknown outcome = %v", err)
	}
	if err := ValidateID(strings.ToUpper(tenant)); !errors.Is(err, ErrInvalidSource) {
		t.Fatalf("ValidateID = %v", err)
	}
}

// The change journal accepts a product fact whose action is <subject>.<verb>.
func TestAuditFactsFollowTheJournalRules(t *testing.T) {
	subject := regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)
	if !subject.MatchString(Subject) {
		t.Fatalf("subject %q", Subject)
	}
	action := regexp.MustCompile(`^` + Subject + `\.[a-z][a-z0-9_]{0,63}$`)
	for _, event := range []string{EventCreated, EventUpdated, EventStatusChanged, EventDeleted} {
		if !action.MatchString(event) {
			t.Errorf("action %q", event)
		}
	}
}
