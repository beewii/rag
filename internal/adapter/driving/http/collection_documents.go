package httpadapter

import (
	"errors"
	"net/http"
	"net/url"
	"strconv"

	"github.com/beewii/rag/internal/adapter/driving/http/components/appshell"
	collectiondomain "github.com/beewii/rag/internal/core/collections/domain"
	tenantdomain "github.com/beewii/rag/internal/core/tenancy/domain"
)

// collectionDocumentsPageLength is the length of a page of documents and of
// candidates, below the selection bound so that a whole page can be selected.
const collectionDocumentsPageLength = 50

func (h *handler) registerCollectionDocumentRoutes(mux *http.ServeMux, manage func(http.HandlerFunc) http.HandlerFunc) {
	mux.HandleFunc("GET /o/{organizationSlug}/collections/{collectionID}/documents", manage(h.collectionDocuments))
	mux.HandleFunc("POST /o/{organizationSlug}/collections/{collectionID}/documents", manage(h.addCollectionDocuments))
	mux.HandleFunc("POST /o/{organizationSlug}/collections/{collectionID}/documents/remove", manage(h.removeCollectionDocuments))
	mux.HandleFunc("GET /o/{organizationSlug}/collections/{collectionID}/documents/add", manage(h.collectionCandidates))
}

// documentFilter is the filter of the candidates as the query carries it.
type documentFilter struct {
	Source   string
	Contains string
}

func (f documentFilter) active() bool { return f.Source != "" || f.Contains != "" }

// query writes the filter, the cursor and the count of a change, URL-encoded.
func (f documentFilter) query(after string, added int) string {
	values := url.Values{}
	if f.Source != "" {
		values.Set("source", f.Source)
	}
	if f.Contains != "" {
		values.Set("q", f.Contains)
	}
	if after != "" {
		values.Set("after", after)
	}
	if added > 0 {
		values.Set("added", strconv.Itoa(added))
	}
	if len(values) == 0 {
		return ""
	}
	return "?" + values.Encode()
}

// changeCount reads the count a redirect after a change carries; anything
// else shows no notice.
func changeCount(value string) int {
	count, err := strconv.Atoi(value)
	if err != nil || count < 1 || count > collectiondomain.MaxSelection {
		return 0
	}
	return count
}

// documentSelection reads the selected entries of a change. More values than
// a change accepts is a bad request; none is a refusal the page shows.
func (h *handler) documentSelection(w http.ResponseWriter, r *http.Request) ([]string, bool) {
	selection := r.PostForm["entry_id"]
	if len(selection) > collectiondomain.MaxSelection {
		h.renderPageOrFragment(w, r, http.StatusBadRequest, invalidRequestPage(), invalidRequestMain())
		return nil, false
	}
	return selection, true
}

// collectionDocumentFailureKey classifies the refusals a documents screen
// shows on itself.
func collectionDocumentFailureKey(err error) (int, string, bool) {
	switch {
	case errors.Is(err, collectiondomain.ErrDocumentGone):
		return http.StatusConflict, "collections.error.document_gone", true
	case errors.Is(err, collectiondomain.ErrOwnerDeleted):
		return http.StatusConflict, "collections.error.owner_deleted", true
	}
	return 0, "", false
}

// documentFailure answers an error of a documents screen that no page shows:
// a malformed request, an unknown collection or anything unexpected.
func (h *handler) documentFailure(w http.ResponseWriter, r *http.Request, operation string, err error) {
	if errors.Is(err, collectiondomain.ErrInvalidSelection) {
		h.renderPageOrFragment(w, r, http.StatusBadRequest, invalidRequestPage(), invalidRequestMain())
		return
	}
	h.collectionFailure(w, r, operation, err)
}

func (h *handler) collectionDocuments(w http.ResponseWriter, r *http.Request) {
	id, ok := h.collectionID(w, r)
	if !ok {
		return
	}
	query := r.URL.Query()
	h.showCollectionDocuments(w, r, http.StatusOK, id, query.Get("after"), collectionDocumentsState{Removed: changeCount(query.Get("removed"))})
}

// showCollectionDocuments renders the documents of a collection from after.
// A cursor that left the list starts again from the first page.
func (h *handler) showCollectionDocuments(w http.ResponseWriter, r *http.Request, status int, id, after string, state collectionDocumentsState) {
	ctx, scope := r.Context(), collectionScope(r)
	item, err := h.collectionConsole.Collection(ctx, scope, id)
	if err != nil {
		h.collectionFailure(w, r, "read collection", err)
		return
	}
	query := collectiondomain.DocumentQuery{After: after, Limit: collectionDocumentsPageLength}
	page, err := h.collectionConsole.Documents(ctx, scope, id, query)
	if errors.Is(err, collectiondomain.ErrStaleCursor) {
		state.Restarted, query.After = true, ""
		page, err = h.collectionConsole.Documents(ctx, scope, id, query)
	}
	if err != nil {
		h.documentFailure(w, r, "list collection documents", err)
		return
	}
	access := organizationAccessFromRequest(r)
	state.Organization, state.Collection, state.Page, state.Paged = access.Organization, item, page, query.After != ""
	state.Shell = h.organizationShell(r, access, sectionCollections, collectionCrumbs(r, access.Organization, item, appshell.Crumb{Label: t(ctx, "collections.documents.title")})...)
	h.renderPageOrFragment(w, r, status, collectionDocumentsPage(state), collectionDocumentsMain(state))
}

func (h *handler) removeCollectionDocuments(w http.ResponseWriter, r *http.Request) {
	id, ok := h.collectionID(w, r)
	if !ok || !h.parseSourceRequest(w, r) {
		return
	}
	selection, ok := h.documentSelection(w, r)
	if !ok {
		return
	}
	if len(selection) == 0 {
		h.showCollectionDocuments(w, r, http.StatusBadRequest, id, "", collectionDocumentsState{Error: "collections.error.no_selection"})
		return
	}
	removed, err := h.collectionConsole.RemoveDocuments(r.Context(), collectionScope(r), collectionActor(r), id, selection)
	if err != nil {
		if status, key, ok := collectionDocumentFailureKey(err); ok {
			h.showCollectionDocuments(w, r, status, id, "", collectionDocumentsState{Error: key})
			return
		}
		h.documentFailure(w, r, "remove collection documents", err)
		return
	}
	target := collectionDocumentsPath(organizationAccessFromRequest(r).Organization, id)
	if removed > 0 {
		target += "?removed=" + strconv.Itoa(removed)
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

func (h *handler) collectionCandidates(w http.ResponseWriter, r *http.Request) {
	id, ok := h.collectionID(w, r)
	if !ok {
		return
	}
	query := r.URL.Query()
	filter := documentFilter{Source: query.Get("source"), Contains: query.Get("q")}
	h.showCollectionCandidates(w, r, http.StatusOK, id, filter, query.Get("after"), collectionCandidatesState{Added: changeCount(query.Get("added"))})
}

// showCollectionCandidates renders the documents a collection can receive,
// filtered, from after. A cursor that left the catalog starts again from the
// first page.
func (h *handler) showCollectionCandidates(w http.ResponseWriter, r *http.Request, status int, id string, filter documentFilter, after string, state collectionCandidatesState) {
	ctx, scope := r.Context(), collectionScope(r)
	item, err := h.collectionConsole.Collection(ctx, scope, id)
	if err != nil {
		h.collectionFailure(w, r, "read collection", err)
		return
	}
	query := collectiondomain.DocumentQuery{SourceID: filter.Source, Contains: filter.Contains, After: after, Limit: collectionDocumentsPageLength}
	page, err := h.collectionConsole.Candidates(ctx, scope, id, query)
	if errors.Is(err, collectiondomain.ErrStaleCursor) {
		state.Restarted, query.After = true, ""
		page, err = h.collectionConsole.Candidates(ctx, scope, id, query)
	}
	if err != nil {
		h.documentFailure(w, r, "list collection candidates", err)
		return
	}
	sources, err := h.collectionConsole.Sources(ctx, scope)
	if err != nil {
		h.documentFailure(w, r, "list collection sources", err)
		return
	}
	access := organizationAccessFromRequest(r)
	state.Organization, state.Collection, state.Sources, state.Filter, state.Page, state.Paged = access.Organization, item, sources, filter, page, query.After != ""
	state.Shell = h.organizationShell(r, access, sectionCollections, collectionCrumbs(r, access.Organization, item,
		appshell.Crumb{Label: t(ctx, "collections.documents.title"), Href: collectionDocumentsPath(access.Organization, item.ID)},
		appshell.Crumb{Label: t(ctx, "collections.candidates.title")})...)
	h.renderPageOrFragment(w, r, status, collectionCandidatesPage(state), collectionCandidatesMain(state))
}

// addCollectionDocuments links the selection and returns to the candidates
// with the same filter.
func (h *handler) addCollectionDocuments(w http.ResponseWriter, r *http.Request) {
	id, ok := h.collectionID(w, r)
	if !ok || !h.parseSourceRequest(w, r) {
		return
	}
	filter := documentFilter{Source: r.PostForm.Get("source"), Contains: r.PostForm.Get("q")}
	selection, ok := h.documentSelection(w, r)
	if !ok {
		return
	}
	if len(selection) == 0 {
		h.showCollectionCandidates(w, r, http.StatusBadRequest, id, filter, "", collectionCandidatesState{Error: "collections.error.no_selection"})
		return
	}
	added, err := h.collectionConsole.AddDocuments(r.Context(), collectionScope(r), collectionActor(r), id, selection)
	if err != nil {
		if status, key, ok := collectionDocumentFailureKey(err); ok {
			h.showCollectionCandidates(w, r, status, id, filter, "", collectionCandidatesState{Error: key})
			return
		}
		h.documentFailure(w, r, "add collection documents", err)
		return
	}
	http.Redirect(w, r, collectionCandidatesPath(organizationAccessFromRequest(r).Organization, id)+filter.query("", added), http.StatusSeeOther)
}

// collectionCrumbs leads from the Collections screen to a page of one
// collection.
func collectionCrumbs(r *http.Request, organization tenantdomain.Organization, item collectiondomain.Collection, last ...appshell.Crumb) []appshell.Crumb {
	crumbs := []appshell.Crumb{
		{Label: t(r.Context(), "collections.title"), Href: collectionsPath(organization)},
		{Label: item.Name, Href: collectionPath(organization, item.ID)},
	}
	return append(crumbs, last...)
}

func collectionDocumentsPath(organization tenantdomain.Organization, id string) string {
	return collectionPath(organization, id) + "/documents"
}

func collectionCandidatesPath(organization tenantdomain.Organization, id string) string {
	return collectionDocumentsPath(organization, id) + "/add"
}

// collectionDocumentsErrorID names the alert of a refused change, which the
// form it belongs to references.
const collectionDocumentsErrorID = "collection-documents-error"

type collectionDocumentsState struct {
	Shell        appshell.Props
	Organization tenantdomain.Organization
	Collection   collectiondomain.Collection
	Page         collectiondomain.DocumentPage
	// Paged is a page after the first; Restarted a cursor that was gone.
	Paged, Restarted bool
	// Removed is the number of documents the last change removed.
	Removed int
	Error   string
}

func (s collectionDocumentsState) Path() string {
	return collectionDocumentsPath(s.Organization, s.Collection.ID)
}

type collectionCandidatesState struct {
	Shell        appshell.Props
	Organization tenantdomain.Organization
	Collection   collectiondomain.Collection
	Sources      []collectiondomain.Source
	Filter       documentFilter
	Page         collectiondomain.DocumentPage
	// Paged is a page after the first; Restarted a cursor that was gone.
	Paged, Restarted bool
	// Added is the number of documents the last change added.
	Added int
	Error string
}

func (s collectionCandidatesState) Path() string {
	return collectionCandidatesPath(s.Organization, s.Collection.ID)
}
