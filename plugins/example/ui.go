package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/a-h/templ"
	"golang.org/x/text/message"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/beewii/rag/internal/i18n"
	"github.com/beewii/rag/pkg/pluginsdk"
)

const (
	maxGreeting = 200
	tokenKey    = "token"
)

// Notices and errors name what the page reports; the template maps each to a
// literal catalog key.
const (
	noticeGreetingSaved = "greeting"
	noticeTokenStored   = "token"
	noticeTokenCleared  = "cleared"

	errorGreetingTooLong = "greeting_too_long"
	errorTokenRequired   = "token_required"
	errorHost            = "host"
)

type pageState struct {
	Lang           string
	BasePath       string
	Greeting       string
	GreetingInput  string
	TokenStored    bool
	TokenUnknown   bool
	SecretsEnabled bool
	SourceURL      string
	// Unavailable hides the settings, which could not be read.
	Unavailable bool
	Notice      string
	Error       string
}

type printerKey struct{}

// t translates a message key in the language the host stated.
func t(ctx context.Context, key string, args ...any) string {
	printer, ok := ctx.Value(printerKey{}).(*message.Printer)
	if !ok {
		return key
	}
	return printer.Sprintf(key, args...)
}

type ui struct {
	bundle *i18n.Bundle
}

func newUI(bundle *i18n.Bundle) http.Handler {
	page := &ui{bundle: bundle}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", page.show)
	mux.HandleFunc("POST /greeting", page.saveGreeting)
	mux.HandleFunc("POST /token", page.storeToken)
	mux.HandleFunc("POST /token/clear", page.clearToken)
	return mux
}

func (u *ui) base(ctx context.Context) pageState {
	request := pluginsdk.RequestFromContext(ctx)
	tag := u.bundle.Closest(request.Locale, i18n.Source)
	return pageState{Lang: tag.String(), BasePath: request.BasePath, SourceURL: request.SourceURL, SecretsEnabled: true}
}

// state reads the settings of the tenant the host names. The token value is
// never read into the page: only whether one is stored.
func (u *ui) state(ctx context.Context) (pageState, error) {
	request := pluginsdk.RequestFromContext(ctx)
	state := u.base(ctx)
	host := pluginsdk.HostClientFromContext(ctx)
	config, err := host.GetConfig(ctx, request.TenantID)
	if err != nil {
		return state, err
	}
	var settings struct {
		Greeting string `json:"greeting"`
	}
	if err := json.Unmarshal([]byte(config), &settings); err != nil {
		return state, err
	}
	state.Greeting, state.GreetingInput = settings.Greeting, settings.Greeting
	// A token the host cannot return, such as one sealed under an older key,
	// leaves its status unknown and the forms that replace or clear it.
	_, found, err := host.GetSecret(ctx, request.TenantID, tokenKey)
	switch {
	case status.Code(err) == codes.FailedPrecondition:
		state.SecretsEnabled = false
	case err != nil:
		slog.WarnContext(ctx, "example plugin token unreadable", "error", err)
		state.TokenUnknown = true
	}
	state.TokenStored = found
	return state, nil
}

// localize carries the printer of the language the host states.
func (u *ui) localize(r *http.Request) *http.Request {
	tag := u.bundle.Closest(pluginsdk.RequestFromContext(r.Context()).Locale, i18n.Source)
	return r.WithContext(context.WithValue(r.Context(), printerKey{}, u.bundle.Printer(tag)))
}

func (u *ui) show(w http.ResponseWriter, r *http.Request) {
	r = u.localize(r)
	state, err := u.state(r.Context())
	if err != nil {
		u.fail(w, r, err)
		return
	}
	switch notice := r.URL.Query().Get("done"); notice {
	case noticeGreetingSaved, noticeTokenStored, noticeTokenCleared:
		state.Notice = notice
	}
	u.render(w, r, http.StatusOK, state)
}

// The write handlers validate and write before they read anything, so a
// setting the host cannot return, such as a secret sealed under an older
// key, can still be replaced.

func (u *ui) saveGreeting(w http.ResponseWriter, r *http.Request) {
	r = u.localize(r)
	if err := r.ParseForm(); err != nil {
		http.Error(w, http.StatusText(http.StatusBadRequest), http.StatusBadRequest)
		return
	}
	greeting := strings.TrimSpace(r.PostForm.Get("greeting"))
	if utf8.RuneCountInString(greeting) > maxGreeting || !utf8.ValidString(greeting) {
		u.invalid(w, r, func(state *pageState) { state.GreetingInput, state.Error = greeting, errorGreetingTooLong })
		return
	}
	// The example owns its whole configuration document.
	config, err := json.Marshal(map[string]string{"greeting": greeting})
	if err == nil {
		err = pluginsdk.HostClientFromContext(r.Context()).SaveConfig(r.Context(), pluginsdk.RequestFromContext(r.Context()).TenantID, string(config))
	}
	if err != nil {
		u.fail(w, r, err)
		return
	}
	u.done(w, r, noticeGreetingSaved)
}

func (u *ui) storeToken(w http.ResponseWriter, r *http.Request) {
	r = u.localize(r)
	if err := r.ParseForm(); err != nil {
		http.Error(w, http.StatusText(http.StatusBadRequest), http.StatusBadRequest)
		return
	}
	token := r.PostForm.Get("token")
	if token == "" {
		u.invalid(w, r, func(state *pageState) { state.Error = errorTokenRequired })
		return
	}
	if err := pluginsdk.HostClientFromContext(r.Context()).SetSecret(r.Context(), pluginsdk.RequestFromContext(r.Context()).TenantID, tokenKey, token); err != nil {
		u.fail(w, r, err)
		return
	}
	u.done(w, r, noticeTokenStored)
}

func (u *ui) clearToken(w http.ResponseWriter, r *http.Request) {
	r = u.localize(r)
	if err := pluginsdk.HostClientFromContext(r.Context()).DeleteSecret(r.Context(), pluginsdk.RequestFromContext(r.Context()).TenantID, tokenKey); err != nil {
		u.fail(w, r, err)
		return
	}
	u.done(w, r, noticeTokenCleared)
}

// done redirects after a write, so a reload does not repeat it. The target
// is a plugin path: the host maps it under the base path.
func (u *ui) done(w http.ResponseWriter, r *http.Request, notice string) {
	http.Redirect(w, r, "/?done="+notice, http.StatusSeeOther)
}

// invalid renders the page with a validation error.
func (u *ui) invalid(w http.ResponseWriter, r *http.Request, report func(*pageState)) {
	state, err := u.state(r.Context())
	if err != nil {
		u.fail(w, r, err)
		return
	}
	report(&state)
	u.render(w, r, http.StatusUnprocessableEntity, state)
}

// fail reports a host failure without its details, which may name the
// host's internals; the error goes to the plugin log only. The settings are
// not shown, since they may not have been read.
func (u *ui) fail(w http.ResponseWriter, r *http.Request, err error) {
	slog.ErrorContext(r.Context(), "example plugin request failed", "error", err)
	state := u.base(r.Context())
	state.Error, state.Unavailable = errorHost, true
	code := http.StatusInternalServerError
	if errors.Is(err, pluginsdk.ErrPayloadTooLarge) || status.Code(err) == codes.InvalidArgument {
		code = http.StatusUnprocessableEntity
	}
	u.render(w, r, code, state)
}

// render answers like the host: the fragment for an HTMX request, the full
// document otherwise.
func (u *ui) render(w http.ResponseWriter, r *http.Request, code int, state pageState) {
	var component templ.Component = document(state)
	if strings.EqualFold(r.Header.Get("HX-Request"), "true") {
		component = fragment(state)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(code)
	if err := component.Render(r.Context(), w); err != nil {
		slog.ErrorContext(r.Context(), "render example plugin page", "error", err)
	}
}
