package httpadapter

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	authdomain "github.com/beewii/rag/internal/core/auth/domain"
	platformdomain "github.com/beewii/rag/internal/core/platform/domain"
	catalogdomain "github.com/beewii/rag/internal/core/sources/catalog"
	sourcedomain "github.com/beewii/rag/internal/core/sources/domain"
	"github.com/beewii/rag/internal/core/sources/synchronization"
	tenantdomain "github.com/beewii/rag/internal/core/tenancy/domain"
)

func localizedRequest(t *testing.T, handler http.Handler, rawURL, acceptLanguage string, htmx bool, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, rawURL, nil)
	if acceptLanguage != "" {
		req.Header.Set("Accept-Language", acceptLanguage)
	}
	if htmx {
		req.Header.Set("HX-Request", "true")
	}
	for _, cookie := range cookies {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestPagesRenderInTheNegotiatedLanguage(t *testing.T) {
	auth, tenancy := defaultFakes()
	tenancy.organizations = []tenantdomain.Organization{tenancy.resolveOrganization}
	handler := newTestHandler(auth, tenancy, true)
	session := &http.Cookie{Name: developmentSessionCookieName, Value: "valid"}
	for _, test := range []struct {
		name, acceptLanguage string
		cookie               *http.Cookie
		lang, heading        string
	}{
		{name: "default", lang: "en", heading: "You are working in Main"},
		{name: "french header", acceptLanguage: "fr-CA,fr;q=0.9", lang: "fr", heading: "Vous travaillez dans Main"},
		{name: "spanish header", acceptLanguage: "es-419", lang: "es", heading: "Está trabajando en Main"},
		{name: "unsupported header", acceptLanguage: "de", lang: "en", heading: "You are working in Main"},
		{name: "cookie wins", acceptLanguage: "fr", cookie: &http.Cookie{Name: developmentLocaleCookieName, Value: "es"}, lang: "es", heading: "Está trabajando en Main"},
		{name: "invalid cookie ignored", acceptLanguage: "fr", cookie: &http.Cookie{Name: developmentLocaleCookieName, Value: "de"}, lang: "fr", heading: "Vous travaillez dans Main"},
	} {
		t.Run(test.name, func(t *testing.T) {
			cookies := []*http.Cookie{session}
			if test.cookie != nil {
				cookies = append(cookies, test.cookie)
			}
			full := localizedRequest(t, handler, "http://demo.localhost/o/main/", test.acceptLanguage, false, cookies...)
			body := full.Body.String()
			if full.Code != http.StatusOK || !strings.Contains(body, `<html lang="`+test.lang+`">`) || !strings.Contains(body, test.heading) {
				t.Fatalf("status=%d body=%s", full.Code, body)
			}
			if got := full.Header().Get("Content-Language"); got != test.lang {
				t.Fatalf("Content-Language=%q", got)
			}
			if vary := full.Header().Values("Vary"); !slices.Contains(vary, "Accept-Language, Cookie") {
				t.Fatalf("Vary=%v", vary)
			}
			fragment := localizedRequest(t, handler, "http://demo.localhost/o/main/", test.acceptLanguage, true, cookies...)
			if strings.Contains(fragment.Body.String(), "<!doctype html>") || !strings.Contains(fragment.Body.String(), test.heading) {
				t.Fatalf("fragment=%s", fragment.Body.String())
			}
		})
	}
}

func TestTranslatedValuesAreEscapedAndInterpolated(t *testing.T) {
	auth, tenancy := defaultFakes()
	tenancy.resolveOrganization.Name = "<b>Main</b>"
	tenancy.organizations = []tenantdomain.Organization{tenancy.resolveOrganization}
	tenancy.membershipRole = tenantdomain.OrganizationRoleAdmin
	handler := newTestHandler(auth, tenancy, true)
	rec := localizedRequest(t, handler, "http://demo.localhost/o/main/", "fr", false, &http.Cookie{Name: developmentSessionCookieName, Value: "valid"})
	body := rec.Body.String()
	if strings.Contains(body, "<b>Main</b>") || !strings.Contains(body, "Vous travaillez dans &lt;b&gt;Main&lt;/b&gt; en tant que administrateur.") {
		t.Fatalf("body=%s", body)
	}
}

func TestSignInAndErrorPagesAreLocalized(t *testing.T) {
	auth, tenancy := defaultFakes()
	handler := newTestHandler(auth, tenancy, true)
	signIn := localizedRequest(t, handler, "http://demo.localhost/sign-in", "es", false)
	body := signIn.Body.String()
	for _, want := range []string{"Iniciar sesión", "Continuar con Example", `name="locale"`, `value="fr" lang="fr"`, `<span class="sr-only">Français</span>`, `value="/sign-in"`, `action="/theme"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("sign-in missing %q: %s", want, body)
		}
	}
	notFound := localizedRequest(t, handler, "http://demo.localhost/missing", "fr", true)
	if notFound.Code != http.StatusNotFound || !strings.Contains(notFound.Body.String(), "Page introuvable") {
		t.Fatalf("not found=%d %s", notFound.Code, notFound.Body.String())
	}
	continuation := localizedRequest(t, handler, "http://app.localhost:8080/oidc/continue", "fr", false)
	if continuation.Code != http.StatusBadRequest || !strings.Contains(continuation.Body.String(), "Cette tentative de connexion n'est pas valide.") {
		t.Fatalf("continuation=%d %s", continuation.Code, continuation.Body.String())
	}
}

func TestAssetsAndHealthAreNotVariedByLanguage(t *testing.T) {
	auth, tenancy := defaultFakes()
	handler := newTestHandler(auth, tenancy, true)
	rec := localizedRequest(t, handler, "http://demo.localhost/health/live", "fr", false)
	if rec.Header().Get("Content-Language") != "" || len(rec.Header().Values("Vary")) != 0 {
		t.Fatalf("headers=%v", rec.Header())
	}
}

func postLocale(t *testing.T, handler http.Handler, origin string, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "http://demo.localhost/locale", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestSetLocaleStoresTheChoiceAndRedirectsLocally(t *testing.T) {
	auth, tenancy := defaultFakes()
	for _, test := range []struct{ returnTo, location string }{
		{"/o/main/?tab=1", "/o/main/?tab=1"},
		{"", "/"},
		{"//evil.example/path", "/"},
		{"https://evil.example/", "/"},
		{"/\\evil.example", "/"},
		{"javascript:alert(1)", "/"},
		{"/ok\r\nSet-Cookie: x=y", "/"},
	} {
		rec := postLocale(t, newTestHandler(auth, tenancy, true), "", url.Values{"locale": {"fr"}, "return_to": {test.returnTo}})
		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != test.location {
			t.Fatalf("return_to %q: status=%d location=%q", test.returnTo, rec.Code, rec.Header().Get("Location"))
		}
		cookies := rec.Result().Cookies()
		if len(cookies) != 1 || cookies[0].Name != developmentLocaleCookieName || cookies[0].Value != "fr" || !cookies[0].HttpOnly || cookies[0].SameSite != http.SameSiteLaxMode || cookies[0].MaxAge <= 0 {
			t.Fatalf("cookies=%+v", cookies)
		}
	}
	production := postLocale(t, newTestHandler(auth, tenancy, false), "", url.Values{"locale": {"es"}})
	cookie := production.Result().Cookies()[0]
	if cookie.Name != productionLocaleCookieName || !cookie.Secure || cookie.Domain != "" || cookie.Path != "/" {
		t.Fatalf("production cookie=%+v", cookie)
	}
}

func TestSetLocaleRejectsUnsupportedLanguagesAndCrossOriginPosts(t *testing.T) {
	auth, tenancy := defaultFakes()
	handler := newTestHandler(auth, tenancy, true)
	for _, locale := range []string{"", "de", "FR", "fr-CA"} {
		rec := postLocale(t, handler, "", url.Values{"locale": {locale}})
		if rec.Code != http.StatusBadRequest || len(rec.Result().Cookies()) != 0 {
			t.Fatalf("locale %q: status=%d cookies=%v", locale, rec.Code, rec.Result().Cookies())
		}
	}
	rec := postLocale(t, handler, "https://evil.example", url.Values{"locale": {"fr"}})
	if rec.Code != http.StatusForbidden || len(rec.Result().Cookies()) != 0 {
		t.Fatalf("cross-origin status=%d", rec.Code)
	}
}

func TestLocaleSwitchReturnsToTheCurrentPage(t *testing.T) {
	auth, tenancy := defaultFakes()
	tenancy.organizations = []tenantdomain.Organization{tenancy.resolveOrganization}
	handler := newTestHandler(auth, tenancy, true)
	rec := localizedRequest(t, handler, "http://demo.localhost/organizations?x=1", "", false, &http.Cookie{Name: developmentSessionCookieName, Value: "valid"})
	if !strings.Contains(rec.Body.String(), `name="return_to" value="/organizations?x=1"`) {
		t.Fatalf("body=%s", rec.Body.String())
	}
}

// A key ending with a dot is a prefix completed at runtime and is skipped.
var messageKeyPattern = regexp.MustCompile(`\bt\((?:ctx|r\.Context\(\)), "([a-z0-9_.]*[a-z0-9_])"|"((?:notice|auth\.error|platform\.tenants|sign_in|sources|sync|indexing|collections|search)\.[a-z0-9_.]*[a-z0-9_])"`)

// TestMessageKeysExistInTheSourceCatalog keeps literal keys in sync with
// locales/en.json. Keys built at runtime use the status., role. and
// email_status. prefixes, whose values are checked against the domain enums.
func TestMessageKeysExistInTheSourceCatalog(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "i18n", "locales", "en.json"))
	if err != nil {
		t.Fatal(err)
	}
	var catalog map[string]any
	if err := json.Unmarshal(data, &catalog); err != nil {
		t.Fatal(err)
	}
	sources, err := filepath.Glob("*.templ")
	if err != nil {
		t.Fatal(err)
	}
	// Bundled plugins render the same catalogs.
	pluginSources, _ := filepath.Glob(filepath.Join("..", "..", "..", "..", "plugins", "*", "*.templ"))
	sources = append(sources, pluginSources...)
	goSources, _ := filepath.Glob("*.go")
	pluginGoSources, _ := filepath.Glob(filepath.Join("..", "..", "..", "..", "plugins", "*", "*.go"))
	goSources = append(goSources, pluginGoSources...)
	for _, source := range goSources {
		if !strings.HasSuffix(source, "_test.go") && !strings.HasSuffix(source, "_templ.go") {
			sources = append(sources, source)
		}
	}
	used := map[string]bool{}
	for _, source := range sources {
		content, err := os.ReadFile(source)
		if err != nil {
			t.Fatal(err)
		}
		for _, match := range messageKeyPattern.FindAllStringSubmatch(string(content), -1) {
			key := match[1] + match[2]
			used[key] = true
			if _, ok := catalog[key]; !ok {
				t.Errorf("%s: key %q is not in en.json", source, key)
			}
		}
	}
	// The console builds plugin.<name>.title and .description at runtime, and
	// each bundled plugin must define both.
	plugins, _ := filepath.Glob(filepath.Join("..", "..", "..", "..", "plugins", "*", "main.go"))
	for _, plugin := range plugins {
		name := filepath.Base(filepath.Dir(plugin))
		for _, key := range []string{"plugin." + name + ".title", "plugin." + name + ".description"} {
			if _, ok := catalog[key]; !ok {
				t.Errorf("bundled plugin %q has no %q key", name, key)
			}
			used[key] = true
		}
	}
	// locale. keys belong to the selector, theme. keys to the theme switch,
	// and email. keys to the SMTP adapter.
	for key := range catalog {
		dynamic := false
		for _, prefix := range []string{"status.", "role.", "email_status.", "locale.", "theme.", "email.", "sources.provider.", "sources.provider_hint.", "sources.state.", "sources.outcome.", "sync.content.", "sync.reason.", "sync.state.", "sync.trigger.", "sync.extraction.state.", "sync.extraction.reason.", "indexing.reason.", "indexing.retry.", "indexing.reindex."} {
			dynamic = dynamic || strings.HasPrefix(key, prefix)
		}
		if !dynamic && !used[key] {
			t.Errorf("key %q in en.json is unused", key)
		}
	}
	for _, status := range []tenantdomain.Status{tenantdomain.StatusActive, tenantdomain.StatusSuspended, tenantdomain.StatusDeleted} {
		if _, ok := catalog["status."+string(status)]; !ok {
			t.Errorf("missing status %q", status)
		}
	}
	for _, role := range []string{string(tenantdomain.TenantRoleOwner), string(tenantdomain.TenantRoleMember), string(tenantdomain.OrganizationRoleOwner), string(tenantdomain.OrganizationRoleAdmin), string(tenantdomain.OrganizationRoleMember)} {
		if _, ok := catalog["role."+role]; !ok {
			t.Errorf("missing role %q", role)
		}
	}
	for _, provider := range sourcedomain.Providers() {
		for _, prefix := range []string{"sources.provider.", "sources.provider_hint."} {
			if _, ok := catalog[prefix+string(provider)]; !ok {
				t.Errorf("missing source provider key %q", prefix+string(provider))
			}
		}
	}
	for _, state := range []sourcedomain.State{sourcedomain.StateActive, sourcedomain.StateDisabled} {
		if _, ok := catalog["sources.state."+string(state)]; !ok {
			t.Errorf("missing source state %q", state)
		}
	}
	for _, outcome := range sourcedomain.TestOutcomes() {
		if _, ok := catalog["sources.outcome."+string(outcome)]; !ok {
			t.Errorf("missing source test outcome %q", outcome)
		}
	}
	for _, state := range catalogdomain.ContentStates() {
		if _, ok := catalog["sync.content."+string(state)]; !ok {
			t.Errorf("missing content state %q", state)
		}
	}
	for _, state := range catalogdomain.ExtractionStates() {
		if _, ok := catalog["sync.extraction.state."+string(state)]; !ok {
			t.Errorf("missing extraction state %q", state)
		}
	}
	for _, reason := range catalogdomain.ExtractionReasons() {
		if _, ok := catalog["sync.extraction.reason."+string(reason)]; !ok {
			t.Errorf("missing extraction reason %q", reason)
		}
	}
	for _, reason := range synchronization.Reasons() {
		if _, ok := catalog["sync.reason."+string(reason)]; !ok {
			t.Errorf("missing run reason %q", reason)
		}
	}
	for _, state := range synchronization.RunStates() {
		if _, ok := catalog["sync.state."+string(state)]; !ok {
			t.Errorf("missing run state %q", state)
		}
	}
	for _, trigger := range []synchronization.Trigger{synchronization.TriggerScheduled, synchronization.TriggerManual} {
		if _, ok := catalog["sync.trigger."+string(trigger)]; !ok {
			t.Errorf("missing run trigger %q", trigger)
		}
	}
	for _, status := range []string{"pending", "processing", "sent", "failed", "not_queued"} {
		if _, ok := catalog["email_status."+status]; !ok {
			t.Errorf("missing access email status %q", status)
		}
	}
}

type notQueuedPlatform struct{ fakePlatform }

func (notQueuedPlatform) ListTenants(context.Context, platformdomain.Actor) ([]platformdomain.Tenant, error) {
	return []platformdomain.Tenant{{ID: httpTenantID, Name: "Demo", Slug: "demo", Status: platformdomain.StatusActive, InitialEmailStatus: "not_queued"}}, nil
}

// The platform store reports not_queued for a tenant without an outbox row.
func TestPlatformTranslatesAnUnqueuedAccessEmail(t *testing.T) {
	auth, tenancy := defaultFakes()
	auth.identity = authdomain.Identity{PrincipalID: "00000000-0000-0000-0000-000000000301", PlatformRole: "admin:platform"}
	handler := newStandaloneTestHandler(auth, tenancy, notQueuedPlatform{})
	rec := localizedRequest(t, handler, "http://app.localhost:8080/platform", "fr", false, &http.Cookie{Name: developmentSessionCookieName, Value: "valid"})
	if body := rec.Body.String(); rec.Code != http.StatusOK || !strings.Contains(body, "non planifié") || strings.Contains(body, "email_status.") {
		t.Fatalf("status=%d body=%s", rec.Code, body)
	}
}

func TestTheAccountLanguageWinsForASignedInPerson(t *testing.T) {
	session := &http.Cookie{Name: developmentSessionCookieName, Value: "valid"}
	choice := &http.Cookie{Name: developmentLocaleCookieName, Value: "es"}
	for _, test := range []struct{ name, stored, lang string }{
		{name: "no account choice keeps the cookie", lang: "es"},
		{name: "supported", stored: "fr", lang: "fr"},
		{name: "closest supported", stored: "fr-CA", lang: "fr"},
		{name: "unsupported falls back to the default", stored: "pt-BR", lang: "en"},
	} {
		t.Run(test.name, func(t *testing.T) {
			auth, tenancy := defaultFakes()
			tenancy.organizations = []tenantdomain.Organization{tenancy.resolveOrganization}
			auth.identity.Locale = test.stored
			handler := newTestHandler(auth, tenancy, true)
			for _, htmx := range []bool{false, true} {
				rec := localizedRequest(t, handler, "http://demo.localhost/o/main/", "es", htmx, session, choice)
				if rec.Code != http.StatusOK || rec.Header().Get("Content-Language") != test.lang {
					t.Fatalf("htmx=%v status=%d Content-Language=%q", htmx, rec.Code, rec.Header().Get("Content-Language"))
				}
				if !htmx && !strings.Contains(rec.Body.String(), `<html lang="`+test.lang+`">`) {
					t.Fatalf("body=%s", rec.Body.String())
				}
			}
		})
	}
	// Signed out, the cookie alone decides, whatever the account stored.
	auth, tenancy := defaultFakes()
	auth.identity.Locale = "fr"
	rec := localizedRequest(t, newTestHandler(auth, tenancy, true), "http://demo.localhost/sign-in", "fr", false, choice)
	if rec.Header().Get("Content-Language") != "es" {
		t.Fatalf("signed out Content-Language=%q", rec.Header().Get("Content-Language"))
	}
}

func postLocaleSignedIn(t *testing.T, handler http.Handler, locale string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "http://demo.localhost/locale", strings.NewReader(url.Values{"locale": {locale}, "return_to": {"/o/main/"}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: developmentSessionCookieName, Value: "valid"})
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

// The locale is the one member field a person changes here whoever owns the
// member family: under control-plane ownership every other account write
// stays refused, and this one still reaches the account.
func TestSetLocaleWritesTheAccountOfASignedInPerson(t *testing.T) {
	for _, consoleWrites := range []bool{false, true} {
		auth, tenancy := ownerFakes()
		handler := newTestHandlerWithConsole(auth, tenancy, true, consoleWrites)
		rec := postLocaleSignedIn(t, handler, "fr")
		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/o/main/" {
			t.Fatalf("consoleWrites=%v status=%d", consoleWrites, rec.Code)
		}
		want := authdomain.LocaleChange{TenantID: httpTenantID, UserID: httpUserID, RequestID: rec.Header().Get("X-Request-ID"), Locale: "fr"}
		if len(auth.locales) != 1 || auth.locales[0] != want || len(want.RequestID) != 32 {
			t.Fatalf("consoleWrites=%v locales=%+v want %+v", consoleWrites, auth.locales, want)
		}
		if cookies := rec.Result().Cookies(); len(cookies) != 1 || cookies[0].Name != developmentLocaleCookieName || cookies[0].Value != "fr" {
			t.Fatalf("cookies=%+v", cookies)
		}
		if !consoleWrites {
			write := consoleWriteRequests[0]
			refused := request(t, handler, http.MethodPost, "http://demo.localhost"+write.path, strings.NewReader(write.body), session())
			if refused.Code != http.StatusForbidden || tenancy.writes != 0 {
				t.Fatalf("managed console write status=%d writes=%d", refused.Code, tenancy.writes)
			}
		}
	}
}

func TestSetLocaleKeepsTheCookieOnlyWhenSignedOut(t *testing.T) {
	auth, tenancy := defaultFakes()
	rec := postLocale(t, newTestHandler(auth, tenancy, true), "", url.Values{"locale": {"es"}})
	if rec.Code != http.StatusSeeOther || len(rec.Result().Cookies()) != 1 || len(auth.locales) != 0 {
		t.Fatalf("status=%d cookies=%v locales=%+v", rec.Code, rec.Result().Cookies(), auth.locales)
	}
}

func TestSetLocaleFailsWithoutTheCookieWhenTheAccountWriteFails(t *testing.T) {
	auth, tenancy := defaultFakes()
	auth.localeErr = errors.New("database unavailable")
	rec := postLocaleSignedIn(t, newTestHandler(auth, tenancy, true), "fr")
	if rec.Code != http.StatusInternalServerError || len(rec.Result().Cookies()) != 0 {
		t.Fatalf("status=%d cookies=%v", rec.Code, rec.Result().Cookies())
	}
	if rec := postLocaleSignedIn(t, newTestHandler(auth, tenancy, true), "pt-BR"); rec.Code != http.StatusBadRequest {
		t.Fatalf("unsupported choice status=%d", rec.Code)
	}
}

func TestSetLocaleFailsWithoutTheCookieWhenTheSessionLookupFails(t *testing.T) {
	auth, tenancy := defaultFakes()
	auth.resolveErr = errors.New("database unavailable")
	rec := postLocaleSignedIn(t, newTestHandler(auth, tenancy, true), "fr")
	if rec.Code != http.StatusInternalServerError || len(rec.Result().Cookies()) != 0 || len(auth.locales) != 0 {
		t.Fatalf("status=%d cookies=%v locales=%+v", rec.Code, rec.Result().Cookies(), auth.locales)
	}
}

func TestSetLocaleKeepsTheCookieOnlyForAnUnknownSession(t *testing.T) {
	auth, tenancy := defaultFakes()
	req := httptest.NewRequest(http.MethodPost, "http://demo.localhost/locale", strings.NewReader(url.Values{"locale": {"es"}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: developmentSessionCookieName, Value: "expired"})
	rec := httptest.NewRecorder()
	newTestHandler(auth, tenancy, true).ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther || len(rec.Result().Cookies()) != 1 || len(auth.locales) != 0 {
		t.Fatalf("status=%d cookies=%v locales=%+v", rec.Code, rec.Result().Cookies(), auth.locales)
	}
}
