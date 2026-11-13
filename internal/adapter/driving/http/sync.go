package httpadapter

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/beewii/rag/internal/adapter/driving/http/components/appshell"
	"github.com/beewii/rag/internal/core/sources/catalog"
	sourcedomain "github.com/beewii/rag/internal/core/sources/domain"
	"github.com/beewii/rag/internal/core/sources/synchronization"
	tenantdomain "github.com/beewii/rag/internal/core/tenancy/domain"
)

// syncConsole is what the Source catalog and Sync runs screens need from the
// sources context. It checks no permission: every route proves
// manage_sources first.
type syncConsole interface {
	Catalog(context.Context, sourcedomain.Scope, string, catalog.ListRequest) (catalog.Page, error)
	History(context.Context, sourcedomain.Scope, string, synchronization.RunListRequest) (synchronization.RunPage, error)
	Run(context.Context, sourcedomain.Scope, string, string) (synchronization.RunRecord, error)
	Synchronize(context.Context, sourcedomain.Scope, string) error
}

const (
	catalogPageLength = 50
	runPageLength     = 25
)

func (h *handler) registerSyncRoutes(mux *http.ServeMux) {
	manage := func(next http.HandlerFunc) http.HandlerFunc {
		return h.requireOrganizationPermission(tenantdomain.PermissionManageSources, next)
	}
	mux.HandleFunc("GET /o/{organizationSlug}/sources/{sourceID}/catalog", manage(h.sourceCatalog))
	mux.HandleFunc("GET /o/{organizationSlug}/sources/{sourceID}/runs", manage(h.sourceRuns))
	mux.HandleFunc("GET /o/{organizationSlug}/sources/{sourceID}/runs/{runID}", manage(h.sourceRun))
	mux.HandleFunc("POST /o/{organizationSlug}/sources/{sourceID}/sync", manage(h.synchronizeSource))
}

// syncSource reads the source a screen belongs to: an unknown one is not
// found before anything else is read.
func (h *handler) syncSource(w http.ResponseWriter, r *http.Request) (sourcedomain.Source, bool) {
	id, ok := h.sourceID(w, r)
	if !ok {
		return sourcedomain.Source{}, false
	}
	item, err := h.sourceConsole.Source(r.Context(), sourceScope(r), id)
	if err != nil {
		h.sourceFailure(w, r, "read source", err)
		return sourcedomain.Source{}, false
	}
	return item, true
}

// syncFailure answers a read the screens cannot show. A malformed request is
// a bad request; other errors go the way of the Sources screens.
func (h *handler) syncFailure(w http.ResponseWriter, r *http.Request, operation string, err error) {
	if errors.Is(err, catalog.ErrInvalidEntry) || errors.Is(err, synchronization.ErrInvalidRequest) {
		h.renderPageOrFragment(w, r, http.StatusBadRequest, invalidRequestPage(), invalidRequestMain())
		return
	}
	h.sourceFailure(w, r, operation, err)
}

// catalogRequest reads the filters and the cursor of the Source catalog
// screen. An unknown filter value is a bad request.
func catalogRequest(r *http.Request) (catalogFilter, catalog.ListRequest, bool) {
	query := r.URL.Query()
	filter := catalogFilter{State: query.Get("state"), Missed: query.Get("missed")}
	request := catalog.ListRequest{After: query.Get("after"), Limit: catalogPageLength}
	if filter.State != "" {
		state, err := catalog.ParseContentState(filter.State)
		if err != nil {
			return filter, request, false
		}
		request.Filter.State = &state
	}
	switch filter.Missed {
	case "":
	case "yes", "no":
		missed := filter.Missed == "yes"
		request.Filter.Missed = &missed
	default:
		return filter, request, false
	}
	return filter, request, true
}

func (h *handler) sourceCatalog(w http.ResponseWriter, r *http.Request) {
	item, ok := h.syncSource(w, r)
	if !ok {
		return
	}
	filter, request, ok := catalogRequest(r)
	if !ok {
		h.renderPageOrFragment(w, r, http.StatusBadRequest, invalidRequestPage(), invalidRequestMain())
		return
	}
	state := catalogState{Source: item, Filter: filter}
	page, err := h.syncConsole.Catalog(r.Context(), sourceScope(r), item.ID, request)
	if errors.Is(err, catalog.ErrStaleCursor) {
		// The entry the page started after left the catalog: show the
		// first page rather than skip entries.
		request.After, state.Restarted = "", true
		page, err = h.syncConsole.Catalog(r.Context(), sourceScope(r), item.ID, request)
	}
	if err != nil {
		h.syncFailure(w, r, "list catalog", err)
		return
	}
	state.Page, state.Paged = page, request.After != ""
	access := organizationAccessFromRequest(r)
	state.Organization = access.Organization
	state.Shell = h.organizationShell(r, access, sectionSources, h.sourceCrumbs(r, item, appshell.Crumb{Label: t(r.Context(), "sync.catalog.title")})...)
	h.renderPageOrFragment(w, r, http.StatusOK, catalogPage(state), catalogMain(state))
}

func (h *handler) sourceRuns(w http.ResponseWriter, r *http.Request) {
	item, ok := h.syncSource(w, r)
	if !ok {
		return
	}
	request := synchronization.RunListRequest{After: r.URL.Query().Get("after"), Limit: runPageLength}
	state := runsState{Source: item, Requested: r.URL.Query().Get("requested") == "1"}
	page, err := h.syncConsole.History(r.Context(), sourceScope(r), item.ID, request)
	if errors.Is(err, catalog.ErrStaleCursor) {
		// The run the page started after was pruned: show the latest runs.
		request.After, state.Restarted = "", true
		page, err = h.syncConsole.History(r.Context(), sourceScope(r), item.ID, request)
	}
	if err != nil {
		h.syncFailure(w, r, "list synchronization runs", err)
		return
	}
	state.Page, state.Paged = page, request.After != ""
	access := organizationAccessFromRequest(r)
	state.Organization = access.Organization
	state.Shell = h.organizationShell(r, access, sectionSources, h.sourceCrumbs(r, item, appshell.Crumb{Label: t(r.Context(), "sync.runs.title")})...)
	h.renderPageOrFragment(w, r, http.StatusOK, runsPage(state), runsMain(state))
}

func (h *handler) sourceRun(w http.ResponseWriter, r *http.Request) {
	item, ok := h.syncSource(w, r)
	if !ok {
		return
	}
	run, err := h.syncConsole.Run(r.Context(), sourceScope(r), item.ID, r.PathValue("runID"))
	if err != nil {
		h.syncFailure(w, r, "read synchronization run", err)
		return
	}
	access := organizationAccessFromRequest(r)
	state := runState{Organization: access.Organization, Source: item, Run: run}
	ctx := r.Context()
	state.Shell = h.organizationShell(r, access, sectionSources, h.sourceCrumbs(r, item,
		appshell.Crumb{Label: t(ctx, "sync.runs.title"), Href: runsPath(access.Organization, item.ID)},
		appshell.Crumb{Label: sourceTime(run.StartedAt)})...)
	h.renderPageOrFragment(w, r, http.StatusOK, runPage(state), runMain(state))
}

// synchronizeSource makes the source due at once; the Sync runs screen it
// redirects to says so.
func (h *handler) synchronizeSource(w http.ResponseWriter, r *http.Request) {
	id, ok := h.sourceID(w, r)
	if !ok || !h.parseSourceRequest(w, r) {
		return
	}
	if err := h.syncConsole.Synchronize(r.Context(), sourceScope(r), id); err != nil {
		h.sourceActionFailure(w, r, "request synchronization", sourceSectionSync, err)
		return
	}
	http.Redirect(w, r, runsPath(organizationAccessFromRequest(r).Organization, id)+"?requested=1", http.StatusSeeOther)
}

func (h *handler) sourceCrumbs(r *http.Request, item sourcedomain.Source, tail ...appshell.Crumb) []appshell.Crumb {
	organization := organizationAccessFromRequest(r).Organization
	crumbs := []appshell.Crumb{
		{Label: t(r.Context(), "sources.title"), Href: sourcesPath(organization)},
		{Label: item.Name, Href: sourcePath(organization, item.ID)},
	}
	return append(crumbs, tail...)
}

func catalogPath(organization tenantdomain.Organization, sourceID string) string {
	return sourcePath(organization, sourceID) + "/catalog"
}

func runsPath(organization tenantdomain.Organization, sourceID string) string {
	return sourcePath(organization, sourceID) + "/runs"
}

func runPath(organization tenantdomain.Organization, sourceID, runID string) string {
	return runsPath(organization, sourceID) + "/" + runID
}

// catalogFilter is the filter of the Source catalog screen as the query
// carries it: empty values select everything.
type catalogFilter struct {
	State  string
	Missed string
}

// query writes the filter, and the cursor when there is one.
func (f catalogFilter) query(after string) string {
	values := []string{}
	if f.State != "" {
		values = append(values, "state="+f.State)
	}
	if f.Missed != "" {
		values = append(values, "missed="+f.Missed)
	}
	if after != "" {
		values = append(values, "after="+after)
	}
	query := ""
	for i, value := range values {
		if i == 0 {
			query += "?"
		} else {
			query += "&"
		}
		query += value
	}
	return query
}

type catalogState struct {
	Shell        appshell.Props
	Organization tenantdomain.Organization
	Source       sourcedomain.Source
	Filter       catalogFilter
	Page         catalog.Page
	// Paged is a page after the first; Restarted a cursor that was gone.
	Paged, Restarted bool
}

func (s catalogState) Path() string { return catalogPath(s.Organization, s.Source.ID) }

type runsState struct {
	Shell        appshell.Props
	Organization tenantdomain.Organization
	Source       sourcedomain.Source
	Page         synchronization.RunPage
	Paged        bool
	Restarted    bool
	// Requested follows a manual synchronization.
	Requested bool
}

func (s runsState) Path() string { return runsPath(s.Organization, s.Source.ID) }

type runState struct {
	Shell        appshell.Props
	Organization tenantdomain.Organization
	Source       sourcedomain.Source
	Run          synchronization.RunRecord
}

// size writes a byte count in the units of the locale.
func size(ctx context.Context, bytes int64) string {
	units := []string{"sync.size.bytes", "sync.size.kb", "sync.size.mb", "sync.size.gb", "sync.size.tb"}
	value, unit := float64(bytes), 0
	for value >= 1024 && unit < len(units)-1 {
		value /= 1024
		unit++
	}
	if unit == 0 {
		return t(ctx, units[0], bytes)
	}
	return t(ctx, units[unit], value)
}

// duration writes how long a run lasted, to the second.
func duration(ctx context.Context, d time.Duration) string {
	seconds := int64(max(d, 0).Round(time.Second) / time.Second)
	switch {
	case seconds < 60:
		return t(ctx, "sync.duration.seconds", seconds)
	case seconds < 3600:
		return t(ctx, "sync.duration.minutes", seconds/60, seconds%60)
	}
	return t(ctx, "sync.duration.hours", seconds/3600, seconds%3600/60)
}

func isoTime(value time.Time) string { return value.UTC().Format(time.RFC3339) }
