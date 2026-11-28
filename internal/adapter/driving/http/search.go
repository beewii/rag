package httpadapter

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/beewii/rag/internal/adapter/driving/http/components/appshell"
	indexingdomain "github.com/beewii/rag/internal/core/indexing/domain"
	searchdomain "github.com/beewii/rag/internal/core/search/domain"
	tenantdomain "github.com/beewii/rag/internal/core/tenancy/domain"
)

// searchManager is what the Search screen needs from the search context. It
// checks no permission: every member searches, and finds only what they may
// read.
type searchManager interface {
	Search(context.Context, searchdomain.Scope, string, searchdomain.Request) (searchdomain.Page, error)
	Choices(context.Context, searchdomain.Scope, string) (searchdomain.Choices, error)
}

// The Search screen is open to every member of the organization.
func (h *handler) registerSearchRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /o/{organizationSlug}/search", h.requireOrganizationMember(h.search))
}

// searchDate is the format of the date fields, as browsers send them.
const searchDate = "2006-01-02"

// searchForm holds the fields of the Search screen, as typed.
type searchForm struct {
	Keywords, Contains, ContentType, Source, Collection, From, To string
}

func searchFormFrom(query url.Values) searchForm {
	return searchForm{Keywords: query.Get("q"), Contains: query.Get("contains"), ContentType: query.Get("type"),
		Source: query.Get("source"), Collection: query.Get("collection"), From: query.Get("from"), To: query.Get("to")}
}

// empty reports a form with nothing to search by: the screen then shows its
// introduction rather than every readable document.
func (f searchForm) empty() bool { return f == searchForm{} }

// filtered reports a form that narrows the search by a filter, which keeps
// the filters open.
func (f searchForm) filtered() bool {
	f.Keywords = ""
	return !f.empty()
}

// request builds the search the form asks for. Dates are whole days in UTC:
// the start of the first, the last instant of the last. A date that does not
// parse makes the request invalid; the core validates every other field.
func (f searchForm) request(after string) (searchdomain.Request, bool) {
	// White space alone is no keyword, as the core reads it: the search is
	// then a paged catalog search.
	request := searchdomain.Request{Keywords: strings.TrimSpace(f.Keywords), Filter: searchdomain.Filter{
		Contains: f.Contains, ContentType: f.ContentType, SourceID: f.Source, CollectionID: f.Collection,
	}}
	if request.Keywords == "" {
		request.After = after
	}
	if f.From != "" {
		from, err := time.Parse(searchDate, f.From)
		if err != nil {
			return searchdomain.Request{}, false
		}
		request.Filter.ModifiedFrom = &from
	}
	if f.To != "" {
		day, err := time.Parse(searchDate, f.To)
		if err != nil {
			return searchdomain.Request{}, false
		}
		// The last microsecond of the day, the precision the database keeps.
		to := day.AddDate(0, 0, 1).Add(-time.Microsecond)
		request.Filter.ModifiedTo = &to
	}
	return request, true
}

// query writes the form, and the cursor when there is one, URL-encoded.
func (f searchForm) query(after string) string {
	values := url.Values{}
	for key, value := range map[string]string{"q": f.Keywords, "contains": f.Contains, "type": f.ContentType, "source": f.Source,
		"collection": f.Collection, "from": f.From, "to": f.To, "after": after} {
		if value != "" {
			values.Set(key, value)
		}
	}
	if len(values) == 0 {
		return ""
	}
	return "?" + values.Encode()
}

func (h *handler) search(w http.ResponseWriter, r *http.Request) {
	ctx, access := r.Context(), organizationAccessFromRequest(r)
	scope, err := searchdomain.NewScope(access.Organization.TenantID, access.Organization.ID)
	if err != nil {
		h.searchFailure(w, r, "search scope", err)
		return
	}
	account := identityFromRequest(r).ID
	query := r.URL.Query()
	state := searchState{Organization: access.Organization, Form: searchFormFrom(query)}
	status := http.StatusOK
	if state.Choices, err = h.searchConsole.Choices(ctx, scope, account); err != nil {
		h.searchFailure(w, r, "list search choices", err)
		return
	}
	if !state.Form.empty() {
		state.Searched = true
		request, ok := state.Form.request(query.Get("after"))
		if !ok {
			status, state.Error = http.StatusBadRequest, "search.error.invalid"
		} else {
			state.Keyword, state.Paged = request.Keywords != "", request.After != ""
			state.Page, err = h.searchConsole.Search(ctx, scope, account, request)
			switch {
			case err == nil:
				state.Limited = state.Keyword && state.Page.Truncated
			case errors.Is(err, searchdomain.ErrInvalidFilter):
				status, state.Error = http.StatusBadRequest, "search.error.invalid"
			case errors.Is(err, searchdomain.ErrTooManyEntries):
				status, state.Error = http.StatusUnprocessableEntity, "search.error.too_many"
			case errors.Is(err, searchdomain.ErrNotFound):
				h.notFound(w, r)
				return
			default:
				h.searchFailure(w, r, "search", err)
				return
			}
		}
	}
	state.Shell = h.organizationShell(r, access, sectionSearch, appshell.Crumb{Label: t(ctx, "search.title")})
	h.renderPageOrFragment(w, r, status, searchPage(state), searchMain(state))
}

// searchFailure logs a failed search with identifiers and a classification
// only: an error of the search stack may hold a value of the request, and no
// log line carries keywords, a name, a path or a snippet.
func (h *handler) searchFailure(w http.ResponseWriter, r *http.Request, operation string, err error) {
	cause := "unexpected"
	switch {
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		cause = "canceled"
	case errors.Is(err, indexingdomain.ErrStorageUnavailable):
		cause = "index_unavailable"
	}
	h.logger.ErrorContext(r.Context(), operation, "organization_id", organizationAccessFromRequest(r).Organization.ID, "account_id", identityFromRequest(r).ID, "cause", cause)
	http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
}

func searchPath(organization tenantdomain.Organization) string {
	return "/o/" + organization.Slug + "/search"
}

// searchErrorID names the alert of a refused search, which the form
// references.
const searchErrorID = "search-error"

type searchState struct {
	Shell        appshell.Props
	Organization tenantdomain.Organization
	Form         searchForm
	Choices      searchdomain.Choices
	Page         searchdomain.Page
	// Searched is a form with something to search by; Keyword a keyword
	// search, which is unpaged; Paged a page after the first; Limited a
	// keyword search that filled its results.
	Searched, Keyword, Paged, Limited bool
	Error                             string
}

func (s searchState) Path() string { return searchPath(s.Organization) }

// snippetPart is a piece of a snippet, a match or the text between two.
type snippetPart struct {
	Text  string
	Match bool
}

// snippetParts splits a snippet on its matches, counted in code points. The
// spans come sorted and within the text; one that is not is skipped rather
// than trusted.
func snippetParts(snippet searchdomain.Snippet) []snippetPart {
	runes := []rune(snippet.Text)
	var parts []snippetPart
	last := 0
	for _, span := range snippet.Matches {
		if span.Start < last || span.End > len(runes) || span.Start >= span.End {
			continue
		}
		if span.Start > last {
			parts = append(parts, snippetPart{Text: string(runes[last:span.Start])})
		}
		parts = append(parts, snippetPart{Text: string(runes[span.Start:span.End]), Match: true})
		last = span.End
	}
	if last < len(runes) {
		parts = append(parts, snippetPart{Text: string(runes[last:])})
	}
	return parts
}
