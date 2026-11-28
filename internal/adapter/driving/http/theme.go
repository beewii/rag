package httpadapter

import (
	"context"
	"net/http"
	"time"

	"github.com/beewii/rag/internal/adapter/driving/http/components/preferences"
)

// The theme preference is a per-browser cookie, not account data: it holds
// light or dark, and its absence means the operating system decides. The
// layout renders it as data-theme on the html element, so the first paint
// already has the chosen colors.
const (
	developmentThemeCookieName = "theme"
	productionThemeCookieName  = "__Host-theme"
	themeCookieTTL             = 365 * 24 * time.Hour

	themeSystem = "system"
	themeLight  = "light"
	themeDark   = "dark"
)

const themeKey contextKey = "theme"

func themeCookieName(development bool) string {
	if development {
		return developmentThemeCookieName
	}
	return productionThemeCookieName
}

// withTheme puts the theme of the request in its context for the layout.
// Any cookie value other than light or dark is the system default.
func withTheme(cookieName string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		theme := themeSystem
		if cookie, err := r.Cookie(cookieName); err == nil && (cookie.Value == themeLight || cookie.Value == themeDark) {
			theme = cookie.Value
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), themeKey, theme)))
	})
}

func themeFromContext(ctx context.Context) string {
	if theme, ok := ctx.Value(themeKey).(string); ok {
		return theme
	}
	return themeSystem
}

// dataTheme is the html attribute value; empty leaves the system in charge.
func dataTheme(ctx context.Context) string {
	if theme := themeFromContext(ctx); theme != themeSystem {
		return theme
	}
	return ""
}

// colorScheme tells the browser which built-in controls to draw.
func colorScheme(ctx context.Context) string {
	if theme := themeFromContext(ctx); theme != themeSystem {
		return theme
	}
	return "light dark"
}

// setTheme stores the choice and returns to the page it was made on. It needs
// no session, so the sign-in page offers it too.
func (h *handler) setTheme(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		h.renderPageOrFragment(w, r, http.StatusBadRequest, invalidRequestPage(), invalidRequestMain())
		return
	}
	switch theme := r.PostFormValue("theme"); theme {
	case themeLight, themeDark:
		h.setCookie(w, h.themeCookieName, theme, themeCookieTTL)
	case themeSystem:
		h.clearCookie(w, h.themeCookieName)
	default:
		h.renderPageOrFragment(w, r, http.StatusBadRequest, invalidRequestPage(), invalidRequestMain())
		return
	}
	http.Redirect(w, r, localReturnPath(r.PostFormValue("return_to")), http.StatusSeeOther)
}

// themeSwitch is the theme switch, light, dark, then the system default.
func themeSwitch(ctx context.Context) preferences.Switch {
	current := themeFromContext(ctx)
	props := preferences.Switch{ID: "theme-switch", Action: "/theme", Name: "theme", ReturnTo: localizationFrom(ctx).returnTo, Label: t(ctx, "theme.label")}
	for _, value := range []string{themeLight, themeDark, themeSystem} {
		props.Options = append(props.Options, preferences.Option{Value: value, Label: t(ctx, "theme."+value), Current: value == current})
	}
	return props
}
