package httpadapter

import (
	"context"
	"errors"
	"net/http"

	"github.com/beewii/rag/internal/adapter/driving/http/components/appshell"
	indexingdomain "github.com/beewii/rag/internal/core/indexing/domain"
	"github.com/beewii/rag/internal/core/indexing/reindex"
	tenantdomain "github.com/beewii/rag/internal/core/tenancy/domain"
)

// indexingConsole is what the Indexing screen needs from the indexing
// context. It checks no permission: every route proves manage_sources first.
type indexingConsole interface {
	Snapshot(context.Context, indexingdomain.Scope) (reindex.Snapshot, error)
	Profile(storage int) string
	Failures(context.Context, indexingdomain.Scope, reindex.FailureRequest) (reindex.FailurePage, error)
	Retry(context.Context, indexingdomain.Scope) error
	Reindex(context.Context, indexingdomain.Scope) error
}

const failurePageLength = 25

// The actions of the Indexing screen, as their routes and notices name them.
const (
	indexingRetry   = "retry"
	indexingReindex = "reindex"
)

func (h *handler) registerIndexingRoutes(mux *http.ServeMux) {
	manage := func(next http.HandlerFunc) http.HandlerFunc {
		return h.requireOrganizationPermission(tenantdomain.PermissionManageSources, next)
	}
	mux.HandleFunc("GET /o/{organizationSlug}/indexing", manage(h.indexing))
	mux.HandleFunc("GET /o/{organizationSlug}/indexing/progress", manage(h.indexingProgress))
	for _, action := range []string{indexingRetry, indexingReindex} {
		mux.HandleFunc("GET /o/{organizationSlug}/indexing/"+action, manage(h.indexingConfirmation(action)))
		mux.HandleFunc("POST /o/{organizationSlug}/indexing/"+action, manage(h.indexingAction(action)))
	}
}

func indexingScope(r *http.Request) indexingdomain.Scope {
	access := organizationAccessFromRequest(r)
	scope, _ := indexingdomain.NewScope(access.Organization.TenantID, access.Organization.ID)
	return scope
}

func indexingPath(organization tenantdomain.Organization) string {
	return "/o/" + organization.Slug + "/indexing"
}

func (h *handler) indexingFailure(w http.ResponseWriter, r *http.Request, operation string, err error) {
	if errors.Is(err, reindex.ErrInvalidRequest) {
		h.renderPageOrFragment(w, r, http.StatusBadRequest, invalidRequestPage(), invalidRequestMain())
		return
	}
	h.logger.ErrorContext(r.Context(), operation, "organization_id", organizationAccessFromRequest(r).Organization.ID, "error", err)
	http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
}

func (h *handler) indexing(w http.ResponseWriter, r *http.Request) {
	ctx, scope := r.Context(), indexingScope(r)
	access := organizationAccessFromRequest(r)
	state := indexingState{Organization: access.Organization, Requested: r.URL.Query().Get("requested")}
	if state.Requested != "" && state.Requested != indexingRetry && state.Requested != indexingReindex {
		state.Requested = ""
	}
	snapshot, err := h.indexConsole.Snapshot(ctx, scope)
	if err != nil {
		h.indexingFailure(w, r, "read indexing progress", err)
		return
	}
	request := reindex.FailureRequest{After: r.URL.Query().Get("after"), Limit: failurePageLength}
	page, err := h.indexConsole.Failures(ctx, scope, request)
	if errors.Is(err, reindex.ErrStaleCursor) {
		// The document the page started after is no longer a failure: show
		// the first page rather than skip failures.
		request.After, state.Restarted = "", true
		page, err = h.indexConsole.Failures(ctx, scope, request)
	}
	if err != nil {
		h.indexingFailure(w, r, "list indexing failures", err)
		return
	}
	state.Snapshot, state.Page, state.Paged = snapshot, page, request.After != ""
	state.Profiles = h.indexConsole.Profile
	state.Shell = h.organizationShell(r, access, sectionIndexing, appshell.Crumb{Label: t(ctx, "indexing.title")})
	h.renderPageOrFragment(w, r, http.StatusOK, indexingPage(state), indexingMain(state))
}

// indexingProgress renders the progress region only: the screen polls it
// while work runs, and swaps it inside its live region.
func (h *handler) indexingProgress(w http.ResponseWriter, r *http.Request) {
	snapshot, err := h.indexConsole.Snapshot(r.Context(), indexingScope(r))
	if err != nil {
		h.indexingFailure(w, r, "read indexing progress", err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if !snapshot.Busy() {
		// 286 tells htmx to stop refreshing: the work is done.
		w.WriteHeader(286)
	}
	if err := indexingProgressRegion(indexingState{Organization: organizationAccessFromRequest(r).Organization, Snapshot: snapshot}).Render(r.Context(), w); err != nil {
		h.logger.ErrorContext(r.Context(), "render indexing progress", "error", err)
	}
}

func (h *handler) indexingConfirmation(action string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		h.renderIndexingConfirmation(w, r, http.StatusOK, action, "")
	}
}

func (h *handler) renderIndexingConfirmation(w http.ResponseWriter, r *http.Request, status int, action, errorKey string) {
	access := organizationAccessFromRequest(r)
	ctx := r.Context()
	state := indexingConfirmationState{Organization: access.Organization, Action: action, Error: errorKey}
	state.Shell = h.organizationShell(r, access, sectionIndexing,
		appshell.Crumb{Label: t(ctx, "indexing.title"), Href: indexingPath(access.Organization)},
		appshell.Crumb{Label: t(ctx, "indexing."+action+".title")})
	h.renderPageOrFragment(w, r, status, indexingConfirmationPage(state), indexingConfirmationMain(state))
}

// indexingAction runs a confirmed action and goes back to the screen, which
// says that it was requested.
func (h *handler) indexingAction(action string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !h.parseSourceRequest(w, r) {
			return
		}
		if r.PostForm.Get("confirm") != "yes" {
			h.renderIndexingConfirmation(w, r, http.StatusBadRequest, action, "indexing."+action+".unconfirmed")
			return
		}
		run := h.indexConsole.Retry
		if action == indexingReindex {
			run = h.indexConsole.Reindex
		}
		err := run(r.Context(), indexingScope(r))
		if errors.Is(err, reindex.ErrUnknownProfile) {
			// The organization has no catalog yet: there is nothing to queue.
			err = nil
		}
		if err != nil {
			h.indexingFailure(w, r, "request indexing "+action, err)
			return
		}
		http.Redirect(w, r, indexingPath(organizationAccessFromRequest(r).Organization)+"?requested="+action, http.StatusSeeOther)
	}
}

type indexingState struct {
	Shell        appshell.Props
	Organization tenantdomain.Organization
	Snapshot     reindex.Snapshot
	Page         reindex.FailurePage
	// Profiles names a storage number with its profile identifier.
	Profiles func(int) string
	// Paged is a page after the first; Restarted a cursor that was gone.
	Paged, Restarted bool
	// Requested names the action just requested, to confirm it.
	Requested string
}

func (s indexingState) Path() string { return indexingPath(s.Organization) }

func (s indexingState) ProfileName(storage int) string {
	if s.Profiles == nil {
		return ""
	}
	return s.Profiles(storage)
}

type indexingConfirmationState struct {
	Shell        appshell.Props
	Organization tenantdomain.Organization
	Action       string
	Error        string
}

func (s indexingConfirmationState) Path() string { return indexingPath(s.Organization) }
