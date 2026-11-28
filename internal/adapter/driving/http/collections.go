package httpadapter

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/beewii/rag/internal/adapter/driving/http/components/appshell"
	collectiondomain "github.com/beewii/rag/internal/core/collections/domain"
	tenantdomain "github.com/beewii/rag/internal/core/tenancy/domain"
)

// collectionManager is what the Collections screens need from the collections
// context. It checks no permission: every route proves manage_collections
// first.
type collectionManager interface {
	List(context.Context, collectiondomain.Scope) ([]collectiondomain.Collection, error)
	Collection(context.Context, collectiondomain.Scope, string) (collectiondomain.Collection, error)
	Create(context.Context, collectiondomain.Scope, collectiondomain.Actor, collectiondomain.Collection) (collectiondomain.Collection, error)
	Edit(context.Context, collectiondomain.Scope, collectiondomain.Actor, collectiondomain.Collection) (collectiondomain.Collection, error)
	Remove(context.Context, collectiondomain.Scope, collectiondomain.Actor, string) error
	Documents(context.Context, collectiondomain.Scope, string, collectiondomain.DocumentQuery) (collectiondomain.DocumentPage, error)
	Candidates(context.Context, collectiondomain.Scope, string, collectiondomain.DocumentQuery) (collectiondomain.DocumentPage, error)
	Sources(context.Context, collectiondomain.Scope) ([]collectiondomain.Source, error)
	AddDocuments(context.Context, collectiondomain.Scope, collectiondomain.Actor, string, []string) (int, error)
	RemoveDocuments(context.Context, collectiondomain.Scope, collectiondomain.Actor, string, []string) (int, error)
	Grants(context.Context, collectiondomain.Scope, string) ([]collectiondomain.Grant, error)
	Grantees(context.Context, collectiondomain.Scope, string) ([]collectiondomain.Grantee, error)
	Grant(context.Context, collectiondomain.Scope, collectiondomain.Actor, string, collectiondomain.SubjectKind, string) (bool, error)
	Revoke(context.Context, collectiondomain.Scope, collectiondomain.Actor, string, collectiondomain.SubjectKind, string) (bool, error)
}

// Collections are local to RAG in every deployment mode, so no route takes the
// console write gate: manage_collections alone decides.
func (h *handler) registerCollectionRoutes(mux *http.ServeMux) {
	manage := func(next http.HandlerFunc) http.HandlerFunc {
		return h.requireOrganizationPermission(tenantdomain.PermissionManageCollections, next)
	}
	mux.HandleFunc("GET /o/{organizationSlug}/collections", manage(h.collections))
	mux.HandleFunc("GET /o/{organizationSlug}/collections/new", manage(h.newCollection))
	mux.HandleFunc("POST /o/{organizationSlug}/collections", manage(h.createCollection))
	mux.HandleFunc("GET /o/{organizationSlug}/collections/{collectionID}", manage(h.collection))
	mux.HandleFunc("POST /o/{organizationSlug}/collections/{collectionID}", manage(h.editCollection))
	mux.HandleFunc("GET /o/{organizationSlug}/collections/{collectionID}/delete", manage(h.confirmCollectionRemoval))
	mux.HandleFunc("POST /o/{organizationSlug}/collections/{collectionID}/delete", manage(h.removeCollection))
	h.registerCollectionDocumentRoutes(mux, manage)
	h.registerCollectionAccessRoutes(mux, manage)
}

// collectionScope cannot fail once requireOrganizationPermission has resolved
// the organization: both identifiers come from the database.
func collectionScope(r *http.Request) collectiondomain.Scope {
	access := organizationAccessFromRequest(r)
	scope, _ := collectiondomain.NewScope(access.Organization.TenantID, access.Organization.ID)
	return scope
}

func collectionActor(r *http.Request) collectiondomain.Actor {
	actor := actorFromRequest(r)
	return collectiondomain.Actor{UserID: actor.UserID, RequestID: actor.RequestID}
}

// collectionFailureKey classifies an error of the collections context into a
// status and a message key. The English message an error carries is never
// shown.
func collectionFailureKey(err error) (int, string, bool) {
	switch {
	case errors.Is(err, collectiondomain.ErrInvalidCollection):
		return http.StatusBadRequest, "collections.error.invalid_collection", true
	case errors.Is(err, collectiondomain.ErrConflict):
		return http.StatusConflict, "collections.error.conflict", true
	case errors.Is(err, collectiondomain.ErrOwnerDeleted):
		return http.StatusConflict, "collections.error.owner_deleted", true
	}
	return 0, "", false
}

// collectionFailure answers an error no form can show: an unknown collection
// is not found, a classified error gets its notice, anything else is logged
// with identifiers only.
func (h *handler) collectionFailure(w http.ResponseWriter, r *http.Request, operation string, err error) {
	if errors.Is(err, collectiondomain.ErrNotFound) {
		h.notFound(w, r)
		return
	}
	if status, key, ok := collectionFailureKey(err); ok {
		h.renderPageOrFragment(w, r, status, noticePage("collections.notice.title", "collections.notice.title", key), noticeMain("collections.notice.title", "collections.notice.title", key))
		return
	}
	h.logger.ErrorContext(r.Context(), operation, "organization_id", organizationAccessFromRequest(r).Organization.ID, "collection_id", r.PathValue("collectionID"), "error", err)
	http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
}

// collectionID reads the path identifier, answering not found for one that
// cannot name a collection.
func (h *handler) collectionID(w http.ResponseWriter, r *http.Request) (string, bool) {
	id := r.PathValue("collectionID")
	if collectiondomain.ValidateID(id) != nil {
		h.notFound(w, r)
		return "", false
	}
	return id, true
}

func collectionFormFromRequest(r *http.Request) collectionForm {
	return collectionForm{Name: r.PostForm.Get("name"), Description: r.PostForm.Get("description")}
}

func (h *handler) collections(w http.ResponseWriter, r *http.Request) {
	access := organizationAccessFromRequest(r)
	items, err := h.collectionConsole.List(r.Context(), collectionScope(r))
	if err != nil {
		h.collectionFailure(w, r, "list collections", err)
		return
	}
	state := collectionsState{Organization: access.Organization, Collections: items}
	state.Shell = h.organizationShell(r, access, sectionCollections, appshell.Crumb{Label: t(r.Context(), "collections.title")})
	h.renderPageOrFragment(w, r, http.StatusOK, collectionsPage(state), collectionsMain(state))
}

func (h *handler) newCollection(w http.ResponseWriter, r *http.Request) {
	h.renderNewCollection(w, r, http.StatusOK, newCollectionState{})
}

func (h *handler) renderNewCollection(w http.ResponseWriter, r *http.Request, status int, state newCollectionState) {
	access := organizationAccessFromRequest(r)
	ctx := r.Context()
	state.Organization = access.Organization
	state.Shell = h.organizationShell(r, access, sectionCollections, appshell.Crumb{Label: t(ctx, "collections.title"), Href: collectionsPath(access.Organization)}, appshell.Crumb{Label: t(ctx, "collections.new.title")})
	h.renderPageOrFragment(w, r, status, newCollectionPage(state), newCollectionMain(state))
}

func (h *handler) createCollection(w http.ResponseWriter, r *http.Request) {
	if !h.parseSourceRequest(w, r) {
		return
	}
	form := collectionFormFromRequest(r)
	created, err := h.collectionConsole.Create(r.Context(), collectionScope(r), collectionActor(r), form.collection())
	if err != nil {
		status, key, ok := collectionFailureKey(err)
		if !ok {
			h.collectionFailure(w, r, "create collection", err)
			return
		}
		if errors.Is(err, collectiondomain.ErrConflict) {
			key = "collections.error.name_taken"
		}
		h.renderNewCollection(w, r, status, newCollectionState{Form: form, Error: key})
		return
	}
	http.Redirect(w, r, collectionPath(organizationAccessFromRequest(r).Organization, created.ID), http.StatusSeeOther)
}

func (h *handler) collection(w http.ResponseWriter, r *http.Request) {
	id, ok := h.collectionID(w, r)
	if !ok {
		return
	}
	item, err := h.collectionConsole.Collection(r.Context(), collectionScope(r), id)
	if err != nil {
		h.collectionFailure(w, r, "read collection", err)
		return
	}
	h.renderCollection(w, r, http.StatusOK, collectionState{Collection: item, Form: collectionFormFrom(item)})
}

func (h *handler) renderCollection(w http.ResponseWriter, r *http.Request, status int, state collectionState) {
	access := organizationAccessFromRequest(r)
	state.Organization = access.Organization
	state.Shell = h.organizationShell(r, access, sectionCollections, appshell.Crumb{Label: t(r.Context(), "collections.title"), Href: collectionsPath(access.Organization)}, appshell.Crumb{Label: state.Collection.Name})
	h.renderPageOrFragment(w, r, status, collectionPage(state), collectionMain(state))
}

// editCollectionFailure shows a refused edit. A collection changed since the
// form was rendered shows its stored values and version, so the change is
// made again on what is stored. Otherwise the form keeps what the person
// typed with the version it was based on, so a retry still fails if the
// collection changes meanwhile; a conflict on that version is a name already
// taken.
func (h *handler) editCollectionFailure(w http.ResponseWriter, r *http.Request, form collectionForm, version time.Time, err error) {
	status, key, ok := collectionFailureKey(err)
	if !ok {
		h.collectionFailure(w, r, "edit collection", err)
		return
	}
	item, readErr := h.collectionConsole.Collection(r.Context(), collectionScope(r), r.PathValue("collectionID"))
	if readErr != nil {
		h.collectionFailure(w, r, "read collection", readErr)
		return
	}
	state := collectionState{Collection: item, Form: collectionFormFrom(item), Error: key}
	if !errors.Is(err, collectiondomain.ErrConflict) || item.UpdatedAt.Equal(version) {
		state.Form, state.FormVersion = form, version
		if errors.Is(err, collectiondomain.ErrConflict) {
			state.Error = "collections.error.name_taken"
		}
	}
	h.renderCollection(w, r, status, state)
}

func (h *handler) editCollection(w http.ResponseWriter, r *http.Request) {
	id, ok := h.collectionID(w, r)
	if !ok || !h.parseSourceRequest(w, r) {
		return
	}
	// The version is only ever produced by the page, which never renders the
	// zero time, so a malformed or zero one is an invalid request.
	version, ok := sourceVersion(r)
	if !ok {
		h.renderPageOrFragment(w, r, http.StatusBadRequest, invalidRequestPage(), invalidRequestMain())
		return
	}
	form := collectionFormFromRequest(r)
	change := form.collection()
	change.ID, change.UpdatedAt = id, version
	if _, err := h.collectionConsole.Edit(r.Context(), collectionScope(r), collectionActor(r), change); err != nil {
		h.editCollectionFailure(w, r, form, version, err)
		return
	}
	http.Redirect(w, r, collectionPath(organizationAccessFromRequest(r).Organization, id), http.StatusSeeOther)
}

func (h *handler) confirmCollectionRemoval(w http.ResponseWriter, r *http.Request) {
	id, ok := h.collectionID(w, r)
	if !ok {
		return
	}
	item, err := h.collectionConsole.Collection(r.Context(), collectionScope(r), id)
	if err != nil {
		h.collectionFailure(w, r, "read collection", err)
		return
	}
	h.renderCollectionRemoval(w, r, http.StatusOK, collectionState{Collection: item})
}

func (h *handler) renderCollectionRemoval(w http.ResponseWriter, r *http.Request, status int, state collectionState) {
	access := organizationAccessFromRequest(r)
	ctx := r.Context()
	state.Organization = access.Organization
	state.Shell = h.organizationShell(r, access, sectionCollections,
		appshell.Crumb{Label: t(ctx, "collections.title"), Href: collectionsPath(access.Organization)},
		appshell.Crumb{Label: state.Collection.Name, Href: collectionPath(access.Organization, state.Collection.ID)},
		appshell.Crumb{Label: t(ctx, "collections.remove.title")})
	h.renderPageOrFragment(w, r, status, collectionRemovalPage(state), collectionRemovalMain(state))
}

// removeCollection deletes the collection once the confirmation page was
// submitted. Removing an absent collection succeeds, so a repeated submission
// lands on the list too.
func (h *handler) removeCollection(w http.ResponseWriter, r *http.Request) {
	id, ok := h.collectionID(w, r)
	if !ok || !h.parseSourceRequest(w, r) {
		return
	}
	scope := collectionScope(r)
	if r.PostForm.Get("confirm") != "yes" {
		item, err := h.collectionConsole.Collection(r.Context(), scope, id)
		if err != nil {
			h.collectionFailure(w, r, "read collection", err)
			return
		}
		h.renderCollectionRemoval(w, r, http.StatusBadRequest, collectionState{Collection: item, Error: "collections.error.remove_unconfirmed"})
		return
	}
	if err := h.collectionConsole.Remove(r.Context(), scope, collectionActor(r), id); err != nil {
		h.collectionFailure(w, r, "remove collection", err)
		return
	}
	http.Redirect(w, r, collectionsPath(organizationAccessFromRequest(r).Organization), http.StatusSeeOther)
}

// collectionForm holds the submitted name and description, as typed.
type collectionForm struct {
	Name        string
	Description string
}

func collectionFormFrom(item collectiondomain.Collection) collectionForm {
	return collectionForm{Name: item.Name, Description: item.Description}
}

func (f collectionForm) collection() collectiondomain.Collection {
	return collectiondomain.Collection{Name: f.Name, Description: f.Description}
}

func collectionsPath(organization tenantdomain.Organization) string {
	return "/o/" + organization.Slug + "/collections"
}

func collectionPath(organization tenantdomain.Organization, id string) string {
	return collectionsPath(organization) + "/" + id
}

// collectionFormErrorID names the alert of a refused submission, which the
// form it belongs to references.
const collectionFormErrorID = "collection-form-error"

type collectionsState struct {
	Shell        appshell.Props
	Organization tenantdomain.Organization
	Collections  []collectiondomain.Collection
}

type newCollectionState struct {
	Shell        appshell.Props
	Organization tenantdomain.Organization
	Form         collectionForm
	Error        string
}

type collectionState struct {
	Shell        appshell.Props
	Organization tenantdomain.Organization
	Collection   collectiondomain.Collection
	Form         collectionForm
	// FormVersion is the version a kept edit form was based on; zero means
	// the version of Collection.
	FormVersion time.Time
	Error       string
}

func (s collectionState) Path() string { return collectionPath(s.Organization, s.Collection.ID) }

// EditVersion is the version of the edit form, with the full precision of
// the stored timestamp: the one its kept values were based on, so a stale
// form stays a conflict.
func (s collectionState) EditVersion() string {
	version := s.FormVersion
	if version.IsZero() {
		version = s.Collection.UpdatedAt
	}
	return version.UTC().Format(time.RFC3339Nano)
}
