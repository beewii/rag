package httpadapter

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"golang.org/x/text/language"
	"golang.org/x/text/message"

	"github.com/beewii/rag/internal/adapter/driving/http/components/preferences"
	authdomain "github.com/beewii/rag/internal/core/auth/domain"
	authservice "github.com/beewii/rag/internal/core/auth/service"
	"github.com/beewii/rag/internal/i18n"
)

const (
	developmentLocaleCookieName = "locale"
	productionLocaleCookieName  = "__Host-locale"
	localeCookieTTL             = 365 * 24 * time.Hour
)

const localeKey contextKey = "locale"

func localeCookieName(development bool) string {
	if development {
		return developmentLocaleCookieName
	}
	return productionLocaleCookieName
}

// localization is what views need to render in the request language.
type localization struct {
	tag     language.Tag
	printer *message.Printer
	bundle  *i18n.Bundle
	// returnTo is where the language selector sends the browser back to.
	returnTo string
}

// localize resolves the request language once: an explicit choice stored in
// the locale cookie, then Accept-Language, then the configured default. A
// signed-in person's account language then replaces it (withAccountLanguage).
func localize(bundle *i18n.Bundle, fallback language.Tag, cookieName string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tag := language.Und
		if cookie, err := r.Cookie(cookieName); err == nil {
			tag, _ = bundle.Lookup(cookie.Value)
		}
		if tag == language.Und {
			tag = bundle.Match(r.Header.Get("Accept-Language"), fallback)
		}
		if !strings.HasPrefix(r.URL.Path, "/assets/") && !strings.HasPrefix(r.URL.Path, "/health/") {
			w.Header().Set("Content-Language", tag.String())
			w.Header().Add("Vary", "Accept-Language, Cookie")
		}
		returnTo := "/"
		if r.Method == http.MethodGet {
			returnTo = localReturnPath(r.URL.RequestURI())
		}
		ctx := context.WithValue(r.Context(), localeKey, localization{tag: tag, printer: bundle.Printer(tag), bundle: bundle, returnTo: returnTo})
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// withAccountLanguage serves a signed-in person in the language stored on
// their account, which wins over the cookie and Accept-Language. A stored tag
// the interface does not offer, such as pt-BR, is kept and served in the
// closest supported language, or in the default language without a close one.
func (h *handler) withAccountLanguage(w http.ResponseWriter, r *http.Request, identity authdomain.Identity) *http.Request {
	if identity.Locale == "" {
		return r
	}
	l := localizationFrom(r.Context())
	if l.bundle == nil {
		return r
	}
	l.tag = l.bundle.Closest(identity.Locale, h.defaultLocale)
	l.printer = l.bundle.Printer(l.tag)
	w.Header().Set("Content-Language", l.tag.String())
	return r.WithContext(context.WithValue(r.Context(), localeKey, l))
}

func localizationFrom(ctx context.Context) localization {
	l, _ := ctx.Value(localeKey).(localization)
	return l
}

// t translates a message key in the request language.
func t(ctx context.Context, key string, args ...any) string {
	l := localizationFrom(ctx)
	if l.printer == nil {
		return key
	}
	return l.printer.Sprintf(key, args...)
}

// number writes an integer the way the request language groups digits.
func number(ctx context.Context, n int) string {
	l := localizationFrom(ctx)
	if l.printer == nil {
		return strconv.Itoa(n)
	}
	return l.printer.Sprint(n)
}

// lang is the request language for the html lang attribute.
func lang(ctx context.Context) string { return localizationFrom(ctx).tag.String() }

// localeSwitch is the language switch, one option per supported language.
func localeSwitch(ctx context.Context) preferences.Switch {
	l := localizationFrom(ctx)
	props := preferences.Switch{ID: "locale-switch", Action: "/locale", Name: "locale", ReturnTo: l.returnTo, Label: t(ctx, "locale.label")}
	if l.bundle == nil {
		return props
	}
	for _, tag := range l.bundle.Supported() {
		props.Options = append(props.Options, preferences.Option{Value: tag.String(), Label: l.bundle.Name(tag), Short: tag.String(), Current: tag == l.tag})
	}
	return props
}

// localReturnPath keeps a redirect target on the current origin. Anything that
// is not an absolute path without a host becomes the home page.
func localReturnPath(raw string) string {
	if !strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "//") || strings.ContainsAny(raw, "\\\r\n\t") {
		return "/"
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme != "" || parsed.Host != "" || parsed.User != nil {
		return "/"
	}
	return raw
}

// setLocale stores the choice and returns to the page it was made on. It needs
// no session, so the sign-in page offers it too: signed out, the cookie alone
// keeps it. Signed in, the account keeps it as well, so every application of
// the deployment can follow it. The locale is the one member field a person
// changes here whoever owns the member family; the account write publishes
// member.updated.v1 with this request's own ID, and choosing the stored value
// again changes nothing.
func (h *handler) setLocale(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		h.renderPageOrFragment(w, r, http.StatusBadRequest, invalidRequestPage(), invalidRequestMain())
		return
	}
	tag, ok := h.locales.Lookup(r.PostFormValue("locale"))
	if !ok {
		h.renderPageOrFragment(w, r, http.StatusBadRequest, invalidRequestPage(), invalidRequestMain())
		return
	}
	// Only a missing or unknown session means signed out: storing the cookie
	// alone after a failed lookup would let the account language win again.
	if cookie, err := r.Cookie(h.sessionCookieName); err == nil {
		identity, err := h.resolveRequestSession(r, cookie.Value)
		switch {
		case err == nil && identity.ID != "":
			requestID, _ := r.Context().Value(requestIDKey).(string)
			if err := h.auth.SetAccountLocale(r.Context(), authdomain.LocaleChange{TenantID: identity.TenantID, UserID: identity.ID, RequestID: requestID, Locale: tag.String()}); err != nil {
				h.logger.ErrorContext(r.Context(), "set account locale", "error", err)
				http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
				return
			}
		case err == nil, errors.Is(err, authservice.ErrSessionNotFound):
		default:
			h.logger.ErrorContext(r.Context(), "resolve session", "error", err)
			http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
			return
		}
	}
	h.setCookie(w, h.localeCookieName, tag.String(), localeCookieTTL)
	http.Redirect(w, r, localReturnPath(r.PostFormValue("return_to")), http.StatusSeeOther)
}
