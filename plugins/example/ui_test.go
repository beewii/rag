package main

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
	"strings"
	"sync"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/beewii/rag/pkg/pluginsdk"
)

const testTenant = "a1b2c3d4-0000-4000-8000-00000000000f"

type memoryHost struct {
	mu        sync.Mutex
	config    map[string]string
	secrets   map[string]string
	tenants   []string
	err       error
	secretErr error
}

func newMemoryHost() *memoryHost {
	return &memoryHost{config: map[string]string{}, secrets: map[string]string{}}
}

func (h *memoryHost) seen(tenantID string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.tenants = append(h.tenants, tenantID)
}

func (h *memoryHost) GetConfig(_ context.Context, tenantID string) (string, error) {
	h.seen(tenantID)
	if config, ok := h.config[tenantID]; ok {
		return config, h.err
	}
	return "{}", h.err
}

func (h *memoryHost) SaveConfig(_ context.Context, tenantID, config string) error {
	h.seen(tenantID)
	h.config[tenantID] = config
	return h.err
}

func (h *memoryHost) GetSecret(_ context.Context, tenantID, key string) (string, bool, error) {
	h.seen(tenantID)
	value, found := h.secrets[tenantID+"/"+key]
	return value, found, h.secretErr
}

func (h *memoryHost) SetSecret(_ context.Context, tenantID, key, value string) error {
	h.seen(tenantID)
	if h.secretErr != nil {
		return h.secretErr
	}
	h.secrets[tenantID+"/"+key] = value
	return nil
}

func (h *memoryHost) DeleteSecret(_ context.Context, tenantID, key string) error {
	h.seen(tenantID)
	delete(h.secrets, tenantID+"/"+key)
	return h.secretErr
}

// The example keeps no instance settings.
func (h *memoryHost) GetInstanceConfig(context.Context) (string, error) { return "{}", nil }
func (h *memoryHost) SaveInstanceConfig(context.Context, string) error  { return nil }
func (h *memoryHost) GetInstanceSecret(context.Context, string) (string, bool, error) {
	return "", false, nil
}
func (h *memoryHost) SetInstanceSecret(context.Context, string, string) error { return nil }
func (h *memoryHost) DeleteInstanceSecret(context.Context, string) error      { return nil }

func handle(t *testing.T, host pluginsdk.HostClient, method, target string, form url.Values, locale string, fragment bool) *httptest.ResponseRecorder {
	t.Helper()
	catalogs, err := loadCatalogs()
	if err != nil {
		t.Fatal(err)
	}
	var request *http.Request
	if form != nil {
		request = httptest.NewRequest(method, target, strings.NewReader(form.Encode()))
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	} else {
		request = httptest.NewRequest(method, target, nil)
	}
	if fragment {
		request.Header.Set("HX-Request", "true")
	}
	ctx := pluginsdk.ContextWithHostClient(request.Context(), host)
	ctx = pluginsdk.ContextWithRequest(ctx, pluginsdk.Request{TenantID: testTenant, Locale: locale, BasePath: "/plugins/example/", SourceURL: "https://git.example.test/app"})
	recorder := httptest.NewRecorder()
	newUI(catalogs).ServeHTTP(recorder, request.WithContext(ctx))
	return recorder
}

var inlineStyleOrScript = regexp.MustCompile(`style=|<script(?:\s+defer)?>|<script>|<style`)

func TestPageAsDocumentAndFragment(t *testing.T) {
	host := newMemoryHost()
	document := handle(t, host, http.MethodGet, "/", nil, "en", false)
	fragment := handle(t, host, http.MethodGet, "/", nil, "en", true)
	if document.Code != http.StatusOK || !strings.Contains(document.Body.String(), "<!doctype html>") || !strings.Contains(document.Body.String(), `<html lang="en">`) {
		t.Fatalf("document: %d %s", document.Code, document.Body)
	}
	if fragment.Code != http.StatusOK || strings.Contains(fragment.Body.String(), "<!doctype html>") || !strings.Contains(fragment.Body.String(), `id="main-content"`) {
		t.Fatalf("fragment: %d %s", fragment.Code, fragment.Body)
	}
	for _, response := range []*httptest.ResponseRecorder{document, fragment} {
		body := response.Body.String()
		for _, want := range []string{"No greeting is set.", "No token is stored.", `href="https://git.example.test/app"`, ">Source code</a>", `action="/plugins/example/greeting"`, `action="/plugins/example/token"`, `href="/admin/plugins" hx-boost="false"`, `hx-history="false"`} {
			if !strings.Contains(body, want) {
				t.Errorf("page lacks %q", want)
			}
		}
		if inlineStyleOrScript.MatchString(body) {
			t.Fatalf("page has inline style or script: %s", body)
		}
	}
	if french := handle(t, host, http.MethodGet, "/", nil, "fr-CA", true); !strings.Contains(french.Body.String(), "Plugin d&#39;exemple") {
		t.Fatalf("French page: %s", french.Body)
	}
	for _, tenant := range host.tenants {
		if tenant != testTenant {
			t.Fatalf("host called for tenant %q", tenant)
		}
	}
}

func TestGreetingIsSavedAndValidated(t *testing.T) {
	host := newMemoryHost()
	saved := handle(t, host, http.MethodPost, "/greeting", url.Values{"greeting": {"  Hello <b>team</b>  "}}, "en", false)
	if saved.Code != http.StatusSeeOther || saved.Header().Get("Location") != "/?done=greeting" {
		t.Fatalf("save: %d %q", saved.Code, saved.Header().Get("Location"))
	}
	var stored map[string]string
	if err := json.Unmarshal([]byte(host.config[testTenant]), &stored); err != nil || len(stored) != 1 || stored["greeting"] != "Hello <b>team</b>" {
		t.Fatalf("stored config = %q", host.config[testTenant])
	}
	page := handle(t, host, http.MethodGet, "/?done=greeting", nil, "en", true).Body.String()
	if !strings.Contains(page, "Greeting saved.") || !strings.Contains(page, "Current greeting: Hello &lt;b&gt;team&lt;/b&gt;") {
		t.Fatalf("page after save: %s", page)
	}
	tooLong := handle(t, host, http.MethodPost, "/greeting", url.Values{"greeting": {strings.Repeat("é", maxGreeting+1)}}, "en", true)
	if tooLong.Code != http.StatusUnprocessableEntity || !strings.Contains(tooLong.Body.String(), "at most 200 characters") {
		t.Fatalf("too long: %d %s", tooLong.Code, tooLong.Body)
	}
	if handle(t, host, http.MethodPost, "/greeting", url.Values{"greeting": {strings.Repeat("é", maxGreeting)}}, "en", true).Code != http.StatusSeeOther {
		t.Fatal("a greeting at the limit was refused")
	}
}

func TestTokenIsWriteOnly(t *testing.T) {
	host := newMemoryHost()
	const token = "tok-very-secret-123"
	stored := handle(t, host, http.MethodPost, "/token", url.Values{"token": {token}}, "en", false)
	if stored.Code != http.StatusSeeOther || host.secrets[testTenant+"/token"] != token || strings.Contains(stored.Body.String(), token) {
		t.Fatalf("store: %d %v", stored.Code, host.secrets)
	}
	page := handle(t, host, http.MethodGet, "/?done=token", nil, "en", false).Body.String()
	if !strings.Contains(page, "Token stored.") || !strings.Contains(page, "A token is stored. It is never shown.") || strings.Contains(page, token) || !strings.Contains(page, `action="/plugins/example/token/clear"`) {
		t.Fatalf("page after store: %s", page)
	}
	if empty := handle(t, host, http.MethodPost, "/token", url.Values{"token": {""}}, "en", true); empty.Code != http.StatusUnprocessableEntity || !strings.Contains(empty.Body.String(), "Enter a token") || host.secrets[testTenant+"/token"] != token {
		t.Fatalf("empty token: %d %s", empty.Code, empty.Body)
	}
	cleared := handle(t, host, http.MethodPost, "/token/clear", url.Values{}, "en", false)
	if cleared.Code != http.StatusSeeOther || cleared.Header().Get("Location") != "/?done=cleared" || len(host.secrets) != 0 {
		t.Fatalf("clear: %d %v", cleared.Code, host.secrets)
	}
}

func TestHostFailures(t *testing.T) {
	disabled := newMemoryHost()
	disabled.secretErr = status.Error(codes.FailedPrecondition, "plugin secrets are disabled")
	if page := handle(t, disabled, http.MethodGet, "/", nil, "en", true); page.Code != http.StatusOK || !strings.Contains(page.Body.String(), "Secrets are disabled") || strings.Contains(page.Body.String(), `name="token"`) {
		t.Fatalf("secrets disabled: %d %s", page.Code, page.Body)
	}
	failing := newMemoryHost()
	failing.err = status.Error(codes.Internal, "internal error at postgres://user:password@db")
	page := handle(t, failing, http.MethodGet, "/", nil, "en", true)
	if page.Code != http.StatusInternalServerError || !strings.Contains(page.Body.String(), "could not complete the request") || strings.Contains(page.Body.String(), "user:password") || strings.Contains(page.Body.String(), `name="greeting"`) {
		t.Fatalf("host failure: %d %s", page.Code, page.Body)
	}
	invalid := newMemoryHost()
	invalid.err = errors.Join(pluginsdk.ErrPayloadTooLarge)
	if response := handle(t, invalid, http.MethodPost, "/greeting", url.Values{"greeting": {"hi"}}, "en", true); response.Code != http.StatusUnprocessableEntity {
		t.Fatalf("payload too large: %d", response.Code)
	}
}

// A secret the host cannot return, such as one sealed under an older key,
// must not block replacing it or the greeting.
func TestWritesDoNotNeedTheStoredSettings(t *testing.T) {
	host := newMemoryHost()
	host.secretErr = nil
	broken := &unreadableSecret{memoryHost: host}
	page := handle(t, broken, http.MethodGet, "/", nil, "en", true)
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), "cannot be read") || !strings.Contains(page.Body.String(), `action="/plugins/example/token"`) || !strings.Contains(page.Body.String(), `action="/plugins/example/token/clear"`) || !strings.Contains(page.Body.String(), `action="/plugins/example/greeting"`) {
		t.Fatalf("page with an unreadable token: %d %s", page.Code, page.Body)
	}
	if response := handle(t, broken, http.MethodPost, "/token", url.Values{"token": {"new"}}, "en", false); response.Code != http.StatusSeeOther {
		t.Fatalf("token store with an unreadable secret: %d", response.Code)
	}
	if response := handle(t, broken, http.MethodPost, "/greeting", url.Values{"greeting": {"hi"}}, "en", false); response.Code != http.StatusSeeOther {
		t.Fatalf("greeting save with an unreadable secret: %d", response.Code)
	}
}

type unreadableSecret struct{ *memoryHost }

func (unreadableSecret) GetSecret(context.Context, string, string) (string, bool, error) {
	return "", false, status.Error(codes.Internal, "internal error")
}

var (
	usedKey    = regexp.MustCompile(`\bt\(ctx, "([a-z0-9_.]+)"`)
	formatVerb = regexp.MustCompile(`%[a-z%]`)
)

// TestCatalogsCoverThePageAndTheHostLocales keeps the plugin catalogs in sync
// with the keys the page uses, with each other, and with the languages the
// host may state, read from its catalog files.
func TestCatalogsCoverThePageAndTheHostLocales(t *testing.T) {
	catalogs := map[string]map[string]string{}
	paths, err := filepath.Glob(filepath.Join("locales", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var messages map[string]string
		if err := json.Unmarshal(data, &messages); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		catalogs[strings.TrimSuffix(filepath.Base(path), ".json")] = messages
	}
	source := catalogs[pluginsdk.SourceLocale]
	template, err := os.ReadFile("ui.templ")
	if err != nil {
		t.Fatal(err)
	}
	used := map[string]bool{}
	for _, match := range usedKey.FindAllStringSubmatch(string(template), -1) {
		used[match[1]] = true
		if _, ok := source[match[1]]; !ok {
			t.Errorf("ui.templ uses %q, which en.json lacks", match[1])
		}
	}
	for key := range source {
		if !used[key] {
			t.Errorf("en.json defines %q, which ui.templ does not use", key)
		}
	}
	for tag, messages := range catalogs {
		for key, text := range source {
			translated, ok := messages[key]
			if !ok {
				t.Errorf("%s.json lacks %q", tag, key)
				continue
			}
			if got, want := formatVerb.FindAllString(translated, -1), formatVerb.FindAllString(text, -1); strings.Join(got, "") != strings.Join(want, "") {
				t.Errorf("%s.json %q has verbs %v, en.json %v", tag, key, got, want)
			}
		}
	}
	hostLocales, err := filepath.Glob(filepath.Join("..", "..", "internal", "i18n", "locales", "*.json"))
	if err != nil || len(hostLocales) == 0 {
		t.Fatalf("host locales: %v %v", hostLocales, err)
	}
	for _, path := range hostLocales {
		if tag := strings.TrimSuffix(filepath.Base(path), ".json"); catalogs[tag] == nil {
			t.Errorf("the host supports %s, which the plugin has no catalog for", tag)
		}
	}
}
