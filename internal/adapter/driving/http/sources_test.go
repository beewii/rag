package httpadapter

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	sourcedomain "github.com/beewii/rag/internal/core/sources/domain"
	tenantdomain "github.com/beewii/rag/internal/core/tenancy/domain"
)

const (
	httpOrganizationID = "00000000-0000-0000-0000-000000000102"
	httpSourceID       = "00000000-0000-0000-0000-000000000301"
	httpSMBSourceID    = "00000000-0000-0000-0000-000000000302"
)

// Distinctive credential values: none of them may reach a page, a redirect or
// a log line.
const (
	testAccessKey = "AKIAUNIQUEACCESSKEY"
	testSecret    = "s3cr3t-never-rendered"
	testUser      = "svc-unique-user"
	testPassword  = "p4ssw0rd-never-rendered"
	testDomain    = "UNIQUEDOMAIN"
)

var sourceVersionAt = time.Date(2026, 11, 12, 10, 30, 0, 123456000, time.UTC)

// fakeSources stands in for the sources use cases and records the writes it
// receives, with the scope and the actor of each call.
type fakeSources struct {
	items []sourcedomain.Source
	keys  bool
	// connectors are the connector plugins that serve the organization.
	connectors []sourcedomain.PluginConnector
	calls      []string
	scopes     []sourcedomain.Scope
	actors     []sourcedomain.Actor
	errs       map[string]error
	declared   sourcedomain.Source
	edited     sourcedomain.Source
	secret     sourcedomain.Credential
	version    time.Time
	state      sourcedomain.State
	tested     string
	testedOut  sourcedomain.TestOutcome
}

func newFakeSources() *fakeSources {
	tested := time.Date(2026, 11, 12, 9, 0, 0, 0, time.UTC)
	return &fakeSources{keys: true, errs: map[string]error{}, items: []sourcedomain.Source{
		{ID: httpSourceID, Provider: sourcedomain.ProviderS3, Name: "Contracts", State: sourcedomain.StateActive, UpdatedAt: sourceVersionAt, CredentialSetAt: &tested,
			S3:       &sourcedomain.S3Location{Endpoint: "https://s3.example.com", Region: "eu-west-3", Bucket: "contracts", Prefix: "2026"},
			LastTest: &sourcedomain.TestResult{Outcome: sourcedomain.TestCredentialRefused, TestedAt: tested}},
		{ID: httpSMBSourceID, Provider: sourcedomain.ProviderSMB, Name: "Shared drive", State: sourcedomain.StateDisabled, UpdatedAt: sourceVersionAt,
			SMB: &sourcedomain.SMBLocation{Host: "files.example.com", Port: 445, Share: "docs", Path: "legal/2026"}},
	}}
}

func (f *fakeSources) record(call string, scope sourcedomain.Scope, actor sourcedomain.Actor) error {
	f.calls = append(f.calls, call)
	f.scopes = append(f.scopes, scope)
	f.actors = append(f.actors, actor)
	return f.errs[call]
}

func (f *fakeSources) find(id string) (sourcedomain.Source, error) {
	for _, item := range f.items {
		if item.ID == id {
			return item, nil
		}
	}
	return sourcedomain.Source{}, sourcedomain.ErrNotFound
}

func (f *fakeSources) Providers() []sourcedomain.Provider {
	return []sourcedomain.Provider{sourcedomain.ProviderS3, sourcedomain.ProviderSMB, sourcedomain.ProviderPlugin}
}
func (f *fakeSources) CredentialsAvailable() bool { return f.keys }
func (f *fakeSources) PluginConnectors(context.Context, sourcedomain.Scope) ([]sourcedomain.PluginConnector, error) {
	return f.connectors, f.errs["connectors"]
}
func (f *fakeSources) List(_ context.Context, scope sourcedomain.Scope) ([]sourcedomain.Source, error) {
	f.scopes = append(f.scopes, scope)
	return f.items, f.errs["list"]
}
func (f *fakeSources) Source(_ context.Context, scope sourcedomain.Scope, id string) (sourcedomain.Source, error) {
	f.scopes = append(f.scopes, scope)
	if err := f.errs["read"]; err != nil {
		return sourcedomain.Source{}, err
	}
	return f.find(id)
}
func (f *fakeSources) Declare(_ context.Context, scope sourcedomain.Scope, actor sourcedomain.Actor, draft sourcedomain.Source) (sourcedomain.Source, error) {
	f.declared = draft
	if err := f.record("declare", scope, actor); err != nil {
		return sourcedomain.Source{}, err
	}
	draft.ID, draft.UpdatedAt = "00000000-0000-0000-0000-000000000399", sourceVersionAt.Add(time.Microsecond)
	return draft, nil
}
func (f *fakeSources) Edit(_ context.Context, scope sourcedomain.Scope, actor sourcedomain.Actor, change sourcedomain.Source) (sourcedomain.Source, error) {
	f.edited = change
	return change, f.record("edit", scope, actor)
}
func (f *fakeSources) SetState(_ context.Context, scope sourcedomain.Scope, actor sourcedomain.Actor, id string, state sourcedomain.State) (sourcedomain.Source, error) {
	f.state = state
	return sourcedomain.Source{ID: id}, f.record("state:"+id, scope, actor)
}
func (f *fakeSources) Remove(_ context.Context, scope sourcedomain.Scope, actor sourcedomain.Actor, id string) error {
	return f.record("remove:"+id, scope, actor)
}
func (f *fakeSources) SetCredential(_ context.Context, scope sourcedomain.Scope, actor sourcedomain.Actor, id string, version time.Time, secret sourcedomain.Credential) (sourcedomain.Source, error) {
	f.secret, f.version = secret, version
	if err := f.record("credential:"+id, scope, actor); err != nil {
		return sourcedomain.Source{}, err
	}
	if _, err := sourcedomain.NormalizeCredential(secret.Provider, secret); err != nil {
		return sourcedomain.Source{}, err
	}
	return sourcedomain.Source{ID: id}, nil
}
func (f *fakeSources) TestConnection(_ context.Context, scope sourcedomain.Scope, id string) (sourcedomain.TestResult, error) {
	f.tested = id
	return sourcedomain.TestResult{Outcome: f.testedOut}, f.record("test:"+id, scope, sourcedomain.Actor{})
}

func newSourceTestHandler(role tenantdomain.OrganizationRole, sources *fakeSources, ownership map[string]string, logs *bytes.Buffer) http.Handler {
	auth, tenancy := defaultFakes()
	tenancy.membershipRole = role
	if logs == nil {
		logs = &bytes.Buffer{}
	}
	options := Options{Logger: slog.New(slog.NewTextHandler(logs, nil)), Readiness: fakeReadiness{}, Auth: auth, Tenancy: tenancy, Teams: &fakeTeams{}, Ownership: ownership, BaseURL: "http://app.localhost:8080", SessionTTL: time.Hour, AuthRequestTTL: 10 * time.Minute, AuthHandoffTTL: time.Minute, AuthRateLimitPerClient: 30, AuthRateLimitGlobal: 100, TenantConsoleWrites: true, Development: true}
	if sources != nil {
		options.Sources = sources
	}
	return NewHandler(options)
}

func s3Form(intent string) url.Values {
	return url.Values{"provider": {"s3"}, "intent": {intent}, "name": {"Invoices"}, "endpoint": {"https://s3.example.com"}, "region": {"eu-west-3"}, "bucket": {"invoices"}, "prefix": {"2026/q4"},
		"access_key_id": {testAccessKey}, "secret_access_key": {testSecret}}
}

func smbForm(intent string) url.Values {
	return url.Values{"provider": {"smb"}, "intent": {intent}, "name": {"Archive"}, "host": {"files.example.com"}, "port": {"1445"}, "share": {"archive"}, "path": {`legal\2026`},
		"username": {testUser}, "password": {testPassword}, "domain": {testDomain}}
}

func postSource(t *testing.T, handler http.Handler, path string, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	return formRequest(t, handler, path, form.Encode())
}

func getSource(t *testing.T, handler http.Handler, path string, htmx bool) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "http://demo.localhost"+path, nil)
	if htmx {
		req.Header.Set("HX-Request", "true")
	}
	req.AddCookie(session())
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

// assertNoCredential checks that no credential value reached a response.
func assertNoCredential(t *testing.T, label string, rec *httptest.ResponseRecorder) {
	t.Helper()
	exposed := rec.Body.String() + rec.Header().Get("Location")
	for _, value := range []string{testAccessKey, testSecret, testUser, testPassword, testDomain} {
		if strings.Contains(exposed, value) {
			t.Errorf("%s exposes the credential value %q", label, value)
		}
	}
}

func TestSourcePagesRenderDocumentAndFragment(t *testing.T) {
	sources := newFakeSources()
	handler := newSourceTestHandler(tenantdomain.OrganizationRoleAdmin, sources, nil, nil)
	for path, want := range map[string][]string{
		"/o/main/sources": {"Contracts", "Shared drive", "S3-compatible storage", "SMB file share", "https://s3.example.com/contracts/2026", `\\files.example.com\docs\legal\2026`,
			"Credential refused", "2026-11-12 09:00 UTC", "Never tested", "Active", "Disabled", "Missing", "Saved", `href="/o/main/sources/new"`, `href="/o/main/sources/` + httpSourceID + `"`},
		"/o/main/sources/new":              {"Choose a provider", `href="/o/main/sources/new?provider=s3"`, `href="/o/main/sources/new?provider=smb"`},
		"/o/main/sources/new?provider=s3":  {`action="/o/main/sources"`, `name="provider" value="s3"`, `name="endpoint"`, `name="bucket"`, `name="secret_access_key"`, `type="password"`, `autocomplete="new-password"`, `name="intent" value="test"`, `name="intent" value="save"`, "Testing the connection saves the source first."},
		"/o/main/sources/new?provider=smb": {`name="host"`, `name="port"`, `name="share"`, `name="username"`, `name="password"`, `name="domain"`, `aria-describedby="source-port-hint"`},
		"/o/main/sources/" + httpSourceID: {"Contracts", `action="/o/main/sources/` + httpSourceID + `"`, `action="/o/main/sources/` + httpSourceID + `/test"`, `action="/o/main/sources/` + httpSourceID + `/credential"`,
			`action="/o/main/sources/` + httpSourceID + `/status"`, `href="/o/main/sources/` + httpSourceID + `/delete"`, `name="version" value="2026-11-12T10:30:00.123456Z"`, `value="contracts"`, "Replace credential", "Disable source", "Credential refused"},
		"/o/main/sources/" + httpSMBSourceID:          {"Shared drive", `value="files.example.com"`, `value="445"`, "Enable source", "No credential is saved for this source", "Save a credential to test the connection.", "Save credential"},
		"/o/main/sources/" + httpSourceID + "/delete": {"Remove Contracts?", `action="/o/main/sources/` + httpSourceID + `/delete"`, `name="confirm" value="yes"`, `href="/o/main/sources/` + httpSourceID + `"`},
	} {
		document := getSource(t, handler, path, false)
		body := document.Body.String()
		if document.Code != http.StatusOK || !strings.HasPrefix(body, "<!doctype html>") {
			t.Fatalf("GET %s document status=%d", path, document.Code)
		}
		for _, fragment := range append(want, `aria-current="page"`, `href="/o/main/sources"`) {
			if !strings.Contains(body, fragment) {
				t.Errorf("GET %s lacks %q", path, fragment)
			}
		}
		if strings.Contains(body, `type="file"`) || strings.Contains(body, "multipart") {
			t.Errorf("GET %s renders a file input", path)
		}
		fragment := getSource(t, handler, path, true)
		if fragment.Code != http.StatusOK || strings.Contains(fragment.Body.String(), "<!doctype html>") || !strings.Contains(fragment.Body.String(), "main-content") {
			t.Errorf("GET %s fragment status=%d", path, fragment.Code)
		}
	}
	if sources.scopes[0].TenantID() != httpTenantID || sources.scopes[0].OrganizationID() != httpOrganizationID {
		t.Fatalf("scope = %+v, want the resolved organization", sources.scopes[0])
	}

	sources.items = nil
	if body := getSource(t, handler, "/o/main/sources", false).Body.String(); !strings.Contains(body, "No source yet.") {
		t.Error("an empty list lacks its empty state")
	}
	if body := getSource(t, handler, "/o/main/sources/new?provider=ftp", false).Body.String(); !strings.Contains(body, "Choose a provider") {
		t.Error("an unknown provider does not fall back to the choice")
	}
}

func TestSourcePagesShowEveryTestOutcome(t *testing.T) {
	sources := newFakeSources()
	handler := newSourceTestHandler(tenantdomain.OrganizationRoleOwner, sources, nil, nil)
	want := map[sourcedomain.TestOutcome]string{
		sourcedomain.TestSucceeded: "Connection succeeded", sourcedomain.TestUnreachable: "Endpoint unreachable", sourcedomain.TestAddressRefused: "Address refused by the network policy",
		sourcedomain.TestCredentialRefused: "Credential refused", sourcedomain.TestPermissionMissing: "Permission missing", sourcedomain.TestLocationMissing: "Location not found", sourcedomain.TestFailed: "Test failed",
	}
	for _, outcome := range sourcedomain.TestOutcomes() {
		sources.items[0].LastTest.Outcome = outcome
		for _, path := range []string{"/o/main/sources", "/o/main/sources/" + httpSourceID} {
			if body := getSource(t, handler, path, false).Body.String(); !strings.Contains(body, want[outcome]) {
				t.Errorf("GET %s with outcome %s lacks %q", path, outcome, want[outcome])
			}
		}
	}
}

func TestSourceNavigationFollowsManageSources(t *testing.T) {
	for role, visible := range map[tenantdomain.OrganizationRole]bool{tenantdomain.OrganizationRoleOwner: true, tenantdomain.OrganizationRoleAdmin: true, tenantdomain.OrganizationRoleMember: false} {
		body := getSource(t, newSourceTestHandler(role, newFakeSources(), nil, nil), "/o/main/", false).Body.String()
		if got := strings.Contains(body, `href="/o/main/sources"`); got != visible {
			t.Errorf("%s sees the Sources item = %v, want %v", role, got, visible)
		}
		if got := strings.Contains(body, "Knowledge"); got != visible {
			t.Errorf("%s sees the Knowledge group = %v, want %v", role, got, visible)
		}
	}
	unwired := newSourceTestHandler(tenantdomain.OrganizationRoleOwner, nil, nil, nil)
	if body := getSource(t, unwired, "/o/main/", false).Body.String(); strings.Contains(body, `href="/o/main/sources"`) {
		t.Error("the Sources item is shown without the sources service")
	}
	if rec := getSource(t, unwired, "/o/main/sources", false); rec.Code != http.StatusNotFound {
		t.Errorf("unwired sources status = %d, want 404", rec.Code)
	}
}

func sourceRoutes() []struct{ method, path string } {
	base := "/o/main/sources"
	item := base + "/" + httpSourceID
	return []struct{ method, path string }{
		{http.MethodGet, base}, {http.MethodGet, base + "/new"}, {http.MethodPost, base}, {http.MethodGet, item}, {http.MethodPost, item},
		{http.MethodPost, item + "/credential"}, {http.MethodPost, item + "/test"}, {http.MethodPost, item + "/status"},
		{http.MethodGet, item + "/delete"}, {http.MethodPost, item + "/delete"},
	}
}

func TestSourceRoutesRefuseAMemberBeforeTheService(t *testing.T) {
	sources := newFakeSources()
	handler := newSourceTestHandler(tenantdomain.OrganizationRoleMember, sources, nil, nil)
	for _, route := range sourceRoutes() {
		var rec *httptest.ResponseRecorder
		if route.method == http.MethodGet {
			rec = getSource(t, handler, route.path, false)
		} else {
			rec = postSource(t, handler, route.path, s3Form(sourceIntentTest))
		}
		if rec.Code != http.StatusForbidden {
			t.Errorf("member %s %s status = %d, want 403", route.method, route.path, rec.Code)
		}
	}
	if len(sources.calls) != 0 || len(sources.scopes) != 0 {
		t.Fatalf("a member reached the sources service: %v", sources.calls)
	}
	other := newSourceTestHandler(tenantdomain.OrganizationRoleOwner, sources, nil, nil)
	if rec := getSource(t, other, "/o/other/sources", false); rec.Code != http.StatusNotFound {
		t.Errorf("unknown organization status = %d, want 404", rec.Code)
	}
}

// Sources are local in every mode: a control plane owning every console
// resource leaves the source screens writable.
func TestSourceWritesIgnoreConsoleOwnership(t *testing.T) {
	ownership := map[string]string{}
	for _, resource := range []string{"tenant", "tenant_domain", "organization", "member", "organization_membership", "team", "team_membership"} {
		ownership[resource] = "control_plane"
	}
	sources := newFakeSources()
	handler := newSourceTestHandler(tenantdomain.OrganizationRoleAdmin, sources, ownership, nil)
	if rec := postSource(t, handler, "/o/main/sources", s3Form(sourceIntentSave)); rec.Code != http.StatusSeeOther {
		t.Fatalf("create under managed ownership status = %d, want 303", rec.Code)
	}
	if rec := postSource(t, handler, "/o/main/sources/"+httpSourceID+"/status", url.Values{"state": {"disabled"}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("disable under managed ownership status = %d, want 303", rec.Code)
	}
}

func TestCreateSourceDeclaresAttachesThenTests(t *testing.T) {
	requestID := regexp.MustCompile(`^[0-9a-f]{32}$`)
	for name, tc := range map[string]struct {
		form  url.Values
		calls []string
	}{
		"s3 with a test":    {s3Form(sourceIntentTest), []string{"declare", "credential:00000000-0000-0000-0000-000000000399", "test:00000000-0000-0000-0000-000000000399"}},
		"s3 without a test": {s3Form(sourceIntentSave), []string{"declare", "credential:00000000-0000-0000-0000-000000000399"}},
		"smb with a test":   {smbForm(sourceIntentTest), []string{"declare", "credential:00000000-0000-0000-0000-000000000399", "test:00000000-0000-0000-0000-000000000399"}},
	} {
		sources := newFakeSources()
		logs := &bytes.Buffer{}
		form := tc.form
		form.Set("tenant_id", "00000000-0000-0000-0000-000000000999")
		form.Set("organization_id", "00000000-0000-0000-0000-000000000999")
		rec := postSource(t, newSourceTestHandler(tenantdomain.OrganizationRoleAdmin, sources, nil, logs), "/o/main/sources", form)
		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/o/main/sources/00000000-0000-0000-0000-000000000399" {
			t.Fatalf("%s: status=%d location=%q", name, rec.Code, rec.Header().Get("Location"))
		}
		if !slices.Equal(sources.calls, tc.calls) {
			t.Errorf("%s: calls = %v, want %v", name, sources.calls, tc.calls)
		}
		if !sources.version.Equal(sourceVersionAt.Add(time.Microsecond)) {
			t.Errorf("%s: credential version = %v, want the declared version", name, sources.version)
		}
		for i, scope := range sources.scopes {
			if scope.TenantID() != httpTenantID || scope.OrganizationID() != httpOrganizationID {
				t.Errorf("%s: call %d scope = %s/%s, want the resolved organization", name, i, scope.TenantID(), scope.OrganizationID())
			}
		}
		if actor := sources.actors[0]; actor.UserID != httpUserID || !requestID.MatchString(actor.RequestID) {
			t.Errorf("%s: actor = %+v", name, actor)
		}
		assertNoCredential(t, name, rec)
		if strings.Contains(logs.String(), testSecret) || strings.Contains(logs.String(), testPassword) {
			t.Errorf("%s: a credential reached the logs", name)
		}
	}

	sources := newFakeSources()
	postSource(t, newSourceTestHandler(tenantdomain.OrganizationRoleAdmin, sources, nil, nil), "/o/main/sources", smbForm(sourceIntentSave))
	if got := sources.declared; got.Provider != sourcedomain.ProviderSMB || got.Name != "Archive" || got.SMB == nil || got.SMB.Port != 1445 || got.SMB.Share != "archive" || got.State != sourcedomain.StateActive {
		t.Errorf("declared = %+v", got)
	}
	if got := sources.secret.SMB; got == nil || got.Username != testUser || got.Password != testPassword || got.Domain != testDomain {
		t.Error("the SMB credential did not reach the service")
	}
}

func TestCreateSourceRefusesInvalidInputBeforeAnyWrite(t *testing.T) {
	for name, tc := range map[string]struct {
		form   func() url.Values
		keys   bool
		status int
		want   []string
	}{
		"invalid bucket": {func() url.Values { f := s3Form(sourceIntentTest); f.Set("bucket", "Not A Bucket"); return f }, true, http.StatusBadRequest,
			[]string{"Check the name and the location", `value="Invoices"`, `value="https://s3.example.com"`, `aria-describedby="source-form-error"`}},
		"missing name": {func() url.Values { f := smbForm(sourceIntentSave); f.Set("name", " "); return f }, true, http.StatusBadRequest,
			[]string{"Check the name and the location", `value="files.example.com"`}},
		"malformed port": {func() url.Values { f := smbForm(sourceIntentSave); f.Set("port", "smb"); return f }, true, http.StatusBadRequest,
			[]string{"Enter a port between 1 and 65535.", `aria-invalid="true"`, `aria-describedby="source-port-hint source-port-error"`, `value="smb"`}},
		"port out of range": {func() url.Values { f := smbForm(sourceIntentSave); f.Set("port", "70000"); return f }, true, http.StatusBadRequest,
			[]string{"Enter a port between 1 and 65535."}},
		"missing secret": {func() url.Values { f := s3Form(sourceIntentTest); f.Del("secret_access_key"); return f }, true, http.StatusBadRequest,
			[]string{"Check the credential"}},
		"no credential key": {func() url.Values { return s3Form(sourceIntentTest) }, false, http.StatusServiceUnavailable,
			[]string{"RAG_SOURCE_CREDENTIAL_KEY", `value="Invoices"`}},
		"no credential key before an invalid credential": {func() url.Values { f := s3Form(sourceIntentTest); f.Del("secret_access_key"); return f }, false, http.StatusServiceUnavailable,
			[]string{"RAG_SOURCE_CREDENTIAL_KEY"}},
		"unknown provider": {func() url.Values { f := s3Form(sourceIntentTest); f.Set("provider", "ftp"); return f }, true, http.StatusBadRequest, nil},
	} {
		sources := newFakeSources()
		sources.keys = tc.keys
		rec := postSource(t, newSourceTestHandler(tenantdomain.OrganizationRoleAdmin, sources, nil, nil), "/o/main/sources", tc.form())
		if rec.Code != tc.status {
			t.Errorf("%s: status = %d, want %d", name, rec.Code, tc.status)
		}
		for _, fragment := range tc.want {
			if !strings.Contains(rec.Body.String(), fragment) {
				t.Errorf("%s: response lacks %q", name, fragment)
			}
		}
		if len(sources.calls) != 0 {
			t.Errorf("%s: calls = %v, want no write", name, sources.calls)
		}
		if count := strings.Count(rec.Body.String(), "RAG_SOURCE_CREDENTIAL_KEY"); count > 1 {
			t.Errorf("%s: the missing key is announced %d times", name, count)
		}
		assertNoCredential(t, name, rec)
	}

	sources := newFakeSources()
	handler := newSourceTestHandler(tenantdomain.OrganizationRoleAdmin, sources, nil, nil)
	req := httptest.NewRequest(http.MethodPost, "http://demo.localhost/o/main/sources", strings.NewReader("--x\r\nContent-Disposition: form-data; name=\"provider\"\r\n\r\ns3\r\n--x--\r\n"))
	req.Header.Set("Content-Type", "multipart/form-data; boundary=x")
	req.AddCookie(session())
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnsupportedMediaType || len(sources.calls) != 0 {
		t.Fatalf("multipart create status=%d calls=%v, want 415 and no write", rec.Code, sources.calls)
	}

	sources.errs["declare"] = sourcedomain.ErrConflict
	rec = postSource(t, handler, "/o/main/sources", s3Form(sourceIntentTest))
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "already uses this name") || !slices.Equal(sources.calls, []string{"declare"}) {
		t.Fatalf("taken name status=%d calls=%v", rec.Code, sources.calls)
	}
	assertNoCredential(t, "taken name", rec)
}

// A credential that fails to attach leaves a saved source: the person lands
// on it and completes it through the credential form, never declaring it
// twice.
func TestCreateSourceKeepsTheDeclaredSourceWhenTheCredentialFails(t *testing.T) {
	sources := newFakeSources()
	sources.errs["credential:00000000-0000-0000-0000-000000000399"] = errors.New("database unavailable")
	logs := &bytes.Buffer{}
	handler := newSourceTestHandler(tenantdomain.OrganizationRoleAdmin, sources, nil, logs)
	rec := postSource(t, handler, "/o/main/sources", s3Form(sourceIntentTest))
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/o/main/sources/00000000-0000-0000-0000-000000000399" {
		t.Fatalf("status=%d location=%q", rec.Code, rec.Header().Get("Location"))
	}
	if !slices.Equal(sources.calls, []string{"declare", "credential:00000000-0000-0000-0000-000000000399"}) {
		t.Fatalf("calls = %v, want no test after a failed credential", sources.calls)
	}
	if !strings.Contains(logs.String(), "source_id=00000000-0000-0000-0000-000000000399") || strings.Contains(logs.String(), testSecret) {
		t.Fatalf("log = %q, want the source identifier and no credential", logs.String())
	}

	sources.calls = nil
	body := getSource(t, handler, "/o/main/sources/"+httpSMBSourceID, false).Body.String()
	if !strings.Contains(body, "No credential is saved for this source") || !strings.Contains(body, `action="/o/main/sources/`+httpSMBSourceID+`/credential"`) {
		t.Fatal("a source without a credential does not offer to complete it")
	}
	rec = postSource(t, handler, "/o/main/sources/"+httpSMBSourceID+"/credential", url.Values{"version": {sourceVersionAt.Format(time.RFC3339Nano)}, "username": {testUser}, "password": {testPassword}})
	if rec.Code != http.StatusSeeOther || !slices.Equal(sources.calls, []string{"credential:" + httpSMBSourceID}) {
		t.Fatalf("completing the credential status=%d calls=%v", rec.Code, sources.calls)
	}
}

func TestSourceActions(t *testing.T) {
	item := "/o/main/sources/" + httpSourceID
	version := sourceVersionAt.Format(time.RFC3339Nano)
	edit := func() url.Values {
		return url.Values{"version": {version}, "name": {"Contracts 2026"}, "endpoint": {"https://s3.example.com"}, "bucket": {"contracts"}, "prefix": {"2026"}}
	}
	credential := url.Values{"version": {version}, "access_key_id": {testAccessKey}, "secret_access_key": {testSecret}}
	for name, tc := range map[string]struct {
		path   string
		form   url.Values
		errs   map[string]error
		status int
		calls  []string
		want   []string
	}{
		"edit":                     {item, edit(), nil, http.StatusSeeOther, []string{"edit"}, nil},
		"edit conflict":            {item, edit(), map[string]error{"edit": sourcedomain.ErrConflict}, http.StatusConflict, []string{"edit"}, []string{"Another source of this organization already uses this name.", `value="Contracts 2026"`}},
		"edit invalid":             {item, edit(), map[string]error{"edit": sourcedomain.ErrInvalidSource}, http.StatusBadRequest, []string{"edit"}, []string{"Check the name and the location"}},
		"edit owner deleted":       {item, edit(), map[string]error{"edit": sourcedomain.ErrOwnerDeleted}, http.StatusConflict, []string{"edit"}, []string{"This organization is being deleted"}},
		"edit without version":     {item, url.Values{"name": {"x"}}, nil, http.StatusBadRequest, nil, nil},
		"edit on the zero version": {item, url.Values{"version": {"0001-01-01T00:00:00Z"}, "name": {"x"}}, nil, http.StatusBadRequest, nil, nil},
		"credential":               {item + "/credential", credential, nil, http.StatusSeeOther, []string{"credential:" + httpSourceID}, nil},
		"credential invalid":       {item + "/credential", url.Values{"version": {version}, "access_key_id": {testAccessKey}}, nil, http.StatusBadRequest, []string{"credential:" + httpSourceID}, []string{"Check the credential"}},
		"credential stale":         {item + "/credential", credential, map[string]error{"credential:" + httpSourceID: sourcedomain.ErrConflict}, http.StatusConflict, []string{"credential:" + httpSourceID}, []string{"This source changed since the page was opened."}},
		"credential no key":        {item + "/credential", credential, map[string]error{"credential:" + httpSourceID: sourcedomain.ErrCredentialUnavailable}, http.StatusServiceUnavailable, []string{"credential:" + httpSourceID}, []string{"RAG_SOURCE_CREDENTIAL_KEY"}},
		"test":                     {item + "/test", url.Values{}, nil, http.StatusSeeOther, []string{"test:" + httpSourceID}, nil},
		"test missing":             {item + "/test", url.Values{}, map[string]error{"test:" + httpSourceID: sourcedomain.ErrCredentialMissing}, http.StatusConflict, []string{"test:" + httpSourceID}, []string{"No credential is saved for this source. Save one"}},
		"test unreadable":          {item + "/test", url.Values{}, map[string]error{"test:" + httpSourceID: sourcedomain.ErrCredentialUnreadable}, http.StatusConflict, []string{"test:" + httpSourceID}, []string{"can no longer be opened"}},
		"test no key":              {item + "/test", url.Values{}, map[string]error{"test:" + httpSourceID: sourcedomain.ErrCredentialUnavailable}, http.StatusServiceUnavailable, []string{"test:" + httpSourceID}, []string{"RAG_SOURCE_CREDENTIAL_KEY"}},
		"test provider":            {item + "/test", url.Values{}, map[string]error{"test:" + httpSourceID: sourcedomain.ErrProviderUnavailable}, http.StatusConflict, []string{"test:" + httpSourceID}, []string{"does not serve the provider"}},
		"test unexpected":          {item + "/test", url.Values{}, map[string]error{"test:" + httpSourceID: errors.New("boom")}, http.StatusInternalServerError, []string{"test:" + httpSourceID}, nil},
		"disable":                  {item + "/status", url.Values{"state": {"disabled"}}, nil, http.StatusSeeOther, []string{"state:" + httpSourceID}, nil},
		"unknown state":            {item + "/status", url.Values{"state": {"paused"}}, nil, http.StatusBadRequest, nil, nil},
		"remove unconfirmed":       {item + "/delete", url.Values{}, nil, http.StatusBadRequest, nil, []string{"Confirm the removal"}},
		"remove":                   {item + "/delete", url.Values{"confirm": {"yes"}}, nil, http.StatusSeeOther, []string{"remove:" + httpSourceID}, nil},
		"unknown source":           {"/o/main/sources/00000000-0000-0000-0000-000000000999/test", url.Values{}, map[string]error{"test:00000000-0000-0000-0000-000000000999": sourcedomain.ErrNotFound}, http.StatusNotFound, []string{"test:00000000-0000-0000-0000-000000000999"}, nil},
		"invalid source id":        {"/o/main/sources/not-an-id/test", url.Values{}, nil, http.StatusNotFound, nil, nil},
		"unknown source edited":    {"/o/main/sources/00000000-0000-0000-0000-000000000999", edit(), nil, http.StatusNotFound, nil, nil},
	} {
		sources := newFakeSources()
		for call, err := range tc.errs {
			sources.errs[call] = err
		}
		rec := postSource(t, newSourceTestHandler(tenantdomain.OrganizationRoleAdmin, sources, nil, nil), tc.path, tc.form)
		if rec.Code != tc.status {
			t.Errorf("%s: status = %d, want %d", name, rec.Code, tc.status)
		}
		if !slices.Equal(sources.calls, tc.calls) {
			t.Errorf("%s: calls = %v, want %v", name, sources.calls, tc.calls)
		}
		for _, fragment := range tc.want {
			if !strings.Contains(rec.Body.String(), fragment) {
				t.Errorf("%s: response lacks %q", name, fragment)
			}
		}
		assertNoCredential(t, name, rec)
	}

	sources := newFakeSources()
	handler := newSourceTestHandler(tenantdomain.OrganizationRoleAdmin, sources, nil, nil)
	if rec := postSource(t, handler, item, edit()); rec.Header().Get("Location") != item {
		t.Errorf("edit location = %q", rec.Header().Get("Location"))
	}
	if got := sources.edited; got.ID != httpSourceID || !got.UpdatedAt.Equal(sourceVersionAt) || got.Provider != sourcedomain.ProviderS3 || got.Name != "Contracts 2026" || got.S3 == nil || got.S3.Bucket != "contracts" {
		t.Errorf("edited = %+v, want the submitted change on the version shown", got)
	}
	postSource(t, handler, item+"/credential", credential)
	if !sources.version.Equal(sourceVersionAt) || sources.secret.S3 == nil || sources.secret.S3.SecretAccessKey != testSecret {
		t.Error("the credential replacement did not carry the version and the secret")
	}
	postSource(t, handler, item+"/status", url.Values{"state": {"active"}})
	if sources.state != sourcedomain.StateActive {
		t.Errorf("state = %q", sources.state)
	}
	if rec := postSource(t, handler, item+"/delete", url.Values{"confirm": {"yes"}}); rec.Header().Get("Location") != "/o/main/sources" {
		t.Errorf("remove location = %q", rec.Header().Get("Location"))
	}
	if rec := getSource(t, handler, "/o/main/sources/not-an-id", false); rec.Code != http.StatusNotFound {
		t.Errorf("invalid identifier page status = %d", rec.Code)
	}
}

// A refused edit never re-stamps typed values with the stored version: a
// stale form shows the stored configuration, and kept values keep the version
// they were based on.
func TestRefusedEditKeepsTheVersionOfTheTypedValues(t *testing.T) {
	item := "/o/main/sources/" + httpSourceID
	stale := sourceVersionAt.Add(-time.Second).Format(time.RFC3339Nano)
	current := sourceVersionAt.Format(time.RFC3339Nano)
	form := func(version, port string) url.Values {
		return url.Values{"version": {version}, "name": {"Contracts 2026"}, "endpoint": {"https://s3.example.com"}, "bucket": {"contracts"}, "port": {port}}
	}
	for name, tc := range map[string]struct {
		form    url.Values
		err     error
		status  int
		want    []string
		without []string
	}{
		"invalid on a stale version": {form(stale, ""), sourcedomain.ErrInvalidSource, http.StatusBadRequest,
			[]string{`name="version" value="` + stale + `"`, `value="Contracts 2026"`, "Check the name and the location"}, nil},
		"stale version": {form(stale, ""), sourcedomain.ErrConflict, http.StatusConflict,
			[]string{`name="version" value="` + current + `"`, `value="Contracts"`, "This source changed since the page was opened."}, []string{`value="Contracts 2026"`}},
		"name taken on the current version": {form(current, ""), sourcedomain.ErrConflict, http.StatusConflict,
			[]string{`name="version" value="` + current + `"`, `value="Contracts 2026"`, "Another source of this organization already uses this name."}, nil},
	} {
		sources := newFakeSources()
		sources.errs["edit"] = tc.err
		rec := postSource(t, newSourceTestHandler(tenantdomain.OrganizationRoleAdmin, sources, nil, nil), item, tc.form)
		if rec.Code != tc.status {
			t.Errorf("%s: status = %d, want %d", name, rec.Code, tc.status)
		}
		body := rec.Body.String()
		for _, fragment := range tc.want {
			if !strings.Contains(body, fragment) {
				t.Errorf("%s: response lacks %q", name, fragment)
			}
		}
		for _, fragment := range tc.without {
			if strings.Contains(body, fragment) {
				t.Errorf("%s: response keeps %q", name, fragment)
			}
		}
		// The credential form is empty, so it is always based on the stored version.
		if !strings.Contains(body, `action="/o/main/sources/`+httpSourceID+`/credential"`) || strings.Count(body, `name="version" value="`+current+`"`) < 1 {
			t.Errorf("%s: the credential form lost the stored version", name)
		}
	}

	sources := newFakeSources()
	sources.items[1].SMB.Port = 445
	rec := postSource(t, newSourceTestHandler(tenantdomain.OrganizationRoleAdmin, sources, nil, nil), "/o/main/sources/"+httpSMBSourceID,
		url.Values{"version": {stale}, "name": {"Shared drive"}, "host": {"files.example.com"}, "share": {"docs"}, "port": {"smb"}})
	if body := rec.Body.String(); rec.Code != http.StatusBadRequest || !strings.Contains(body, `name="version" value="`+stale+`"`) || !strings.Contains(body, "Enter a port between 1 and 65535.") || len(sources.calls) != 0 {
		t.Fatalf("port error status=%d calls=%v", rec.Code, sources.calls)
	}
}

func TestSourceListFailureIsLoggedWithIdentifiersOnly(t *testing.T) {
	sources := newFakeSources()
	sources.errs["list"] = errors.New("database unavailable")
	logs := &bytes.Buffer{}
	rec := getSource(t, newSourceTestHandler(tenantdomain.OrganizationRoleAdmin, sources, nil, logs), "/o/main/sources", false)
	if rec.Code != http.StatusInternalServerError || !strings.Contains(logs.String(), "organization_id="+httpOrganizationID) {
		t.Fatalf("status=%d log=%q", rec.Code, logs.String())
	}
}

func TestSourceFailureKey(t *testing.T) {
	for err, want := range map[error]struct {
		status int
		key    string
	}{
		sourcedomain.ErrInvalidSource:         {http.StatusBadRequest, "sources.error.invalid_source"},
		sourcedomain.ErrInvalidCredential:     {http.StatusBadRequest, "sources.error.invalid_credential"},
		sourcedomain.ErrConflict:              {http.StatusConflict, "sources.error.conflict"},
		sourcedomain.ErrOwnerDeleted:          {http.StatusConflict, "sources.error.owner_deleted"},
		sourcedomain.ErrProviderUnavailable:   {http.StatusConflict, "sources.error.provider_unavailable"},
		sourcedomain.ErrCredentialMissing:     {http.StatusConflict, "sources.error.credential_missing"},
		sourcedomain.ErrCredentialUnreadable:  {http.StatusConflict, "sources.error.credential_unreadable"},
		sourcedomain.ErrCredentialUnavailable: {http.StatusServiceUnavailable, "sources.error.credential_unavailable"},
	} {
		status, key, ok := sourceFailureKey(errors.Join(errors.New("context"), err))
		if !ok || status != want.status || key != want.key {
			t.Errorf("sourceFailureKey(%v) = %d, %q, %v", err, status, key, ok)
		}
	}
	for _, err := range []error{sourcedomain.ErrNotFound, errors.New("boom")} {
		if _, _, ok := sourceFailureKey(err); ok {
			t.Errorf("sourceFailureKey(%v) classified an error that has no form message", err)
		}
	}
}

func TestSourceLocation(t *testing.T) {
	for want, item := range map[string]sourcedomain.Source{
		"https://s3.example.com/docs":              {S3: &sourcedomain.S3Location{Endpoint: "https://s3.example.com", Bucket: "docs"}},
		"https://s3.example.com/docs/a/b":          {S3: &sourcedomain.S3Location{Endpoint: "https://s3.example.com", Bucket: "docs", Prefix: "a/b"}},
		`\\files.example.com\docs`:                 {SMB: &sourcedomain.SMBLocation{Host: "files.example.com", Port: 445, Share: "docs"}},
		`\\files.example.com:1445\docs\legal\2026`: {SMB: &sourcedomain.SMBLocation{Host: "files.example.com", Port: 1445, Share: "docs", Path: "legal/2026"}},
	} {
		if got := sourceLocation(item); got != want {
			t.Errorf("sourceLocation() = %q, want %q", got, want)
		}
	}
}
