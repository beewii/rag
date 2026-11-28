package httpadapter

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestThemeChoiceIsStoredAndReturnsToThePage(t *testing.T) {
	for _, development := range []bool{true, false} {
		auth, tenancy := defaultFakes()
		handler := newTestHandler(auth, tenancy, development)
		name := themeCookieName(development)
		for theme, want := range map[string]int{"light": 1, "dark": 1, "system": -1} {
			rec := formRequest(t, handler, "/theme", url.Values{"theme": {theme}, "return_to": {"/o/main/sources?x=1"}}.Encode())
			if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/o/main/sources?x=1" {
				t.Fatalf("theme=%s status=%d location=%q", theme, rec.Code, rec.Header().Get("Location"))
			}
			cookies := rec.Result().Cookies()
			if len(cookies) != 1 || cookies[0].Name != name || !cookies[0].HttpOnly || cookies[0].Secure == development || cookies[0].SameSite != http.SameSiteLaxMode {
				t.Fatalf("theme=%s cookies=%v", theme, cookies)
			}
			if got := cookies[0].MaxAge; (want > 0) != (got > 0) || (want < 0) != (got < 0) {
				t.Fatalf("theme=%s max age=%d", theme, got)
			}
			if want > 0 && cookies[0].Value != theme {
				t.Fatalf("theme=%s value=%q", theme, cookies[0].Value)
			}
		}
	}
}

func TestThemeRefusesAnUnknownValueAndAForeignReturn(t *testing.T) {
	auth, tenancy := defaultFakes()
	handler := newTestHandler(auth, tenancy, true)
	if rec := formRequest(t, handler, "/theme", url.Values{"theme": {"sepia"}}.Encode()); rec.Code != http.StatusBadRequest || len(rec.Result().Cookies()) != 0 {
		t.Fatalf("unknown theme status=%d cookies=%v", rec.Code, rec.Result().Cookies())
	}
	if rec := formRequest(t, handler, "/theme", url.Values{"theme": {"dark"}, "return_to": {"//evil.example"}}.Encode()); rec.Header().Get("Location") != "/" {
		t.Fatalf("foreign return location=%q", rec.Header().Get("Location"))
	}
}

func TestLayoutRendersTheChosenTheme(t *testing.T) {
	auth, tenancy := defaultFakes()
	handler := newTestHandler(auth, tenancy, true)
	for theme, want := range map[string][2]string{
		"":      {`<html lang="en">`, `content="light dark"`},
		"light": {`<html lang="en" data-theme="light">`, `content="light"`},
		"dark":  {`<html lang="en" data-theme="dark">`, `content="dark"`},
		"sepia": {`<html lang="en">`, `content="light dark"`},
	} {
		var cookies []*http.Cookie
		if theme != "" {
			cookies = append(cookies, &http.Cookie{Name: developmentThemeCookieName, Value: theme})
		}
		body := shellRequest(t, handler, "/o/main/", false, cookies...).Body.String()
		if !strings.Contains(body, want[0]) || !strings.Contains(body, want[1]) {
			t.Errorf("theme %q lacks %q or %q", theme, want[0], want[1])
		}
		pressed := theme
		if pressed != "light" && pressed != "dark" {
			pressed = "system"
		}
		if !strings.Contains(body, `name="theme" value="`+pressed+`" aria-pressed="true"`) {
			t.Errorf("theme %q does not press %s", theme, pressed)
		}
	}
	// The sign-in page offers the switch without a session.
	signIn := request(t, handler, http.MethodGet, "http://demo.localhost/sign-in", nil)
	if !strings.Contains(signIn.Body.String(), `action="/theme"`) {
		t.Fatal("sign-in page has no theme switch")
	}
}
