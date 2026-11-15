package httpadapter

import (
	"errors"
	"net/http"
	"strings"

	"github.com/beewii/rag/internal/adapter/driving/http/components/appshell"
	collectiondomain "github.com/beewii/rag/internal/core/collections/domain"
	tenantdomain "github.com/beewii/rag/internal/core/tenancy/domain"
)

func (h *handler) registerCollectionAccessRoutes(mux *http.ServeMux, manage func(http.HandlerFunc) http.HandlerFunc) {
	mux.HandleFunc("GET /o/{organizationSlug}/collections/{collectionID}/access", manage(h.collectionAccess))
	mux.HandleFunc("POST /o/{organizationSlug}/collections/{collectionID}/access", manage(h.grantCollection))
	mux.HandleFunc("POST /o/{organizationSlug}/collections/{collectionID}/access/revoke", manage(h.revokeCollectionGrant))
}

// grantSubjectValue is how a form names a subject: its kind and its
// identifier, joined by a colon.
func grantSubjectValue(item collectiondomain.Grantee) string {
	return string(item.Kind) + ":" + item.ID
}

// grantSubjectFromRequest reads the subject a form names. A missing one is a
// refusal the page shows; a malformed one is left to the use case, which
// refuses it.
func grantSubjectFromRequest(r *http.Request) (collectiondomain.SubjectKind, string, bool) {
	value := r.PostForm.Get("subject")
	if value == "" {
		return "", "", false
	}
	kind, id, _ := strings.Cut(value, ":")
	return collectiondomain.SubjectKind(kind), id, true
}

// accessChange is the outcome a redirect after a change carries.
var accessChanges = map[string]string{
	"granted": "collections.access.granted",
	"revoked": "collections.access.revoked",
}

func (h *handler) collectionAccess(w http.ResponseWriter, r *http.Request) {
	id, ok := h.collectionID(w, r)
	if !ok {
		return
	}
	h.showCollectionAccess(w, r, http.StatusOK, id, collectionAccessState{Notice: accessChanges[r.URL.Query().Get("changed")]})
}

func (h *handler) showCollectionAccess(w http.ResponseWriter, r *http.Request, status int, id string, state collectionAccessState) {
	ctx, scope := r.Context(), collectionScope(r)
	item, err := h.collectionConsole.Collection(ctx, scope, id)
	if err != nil {
		h.collectionFailure(w, r, "read collection", err)
		return
	}
	grants, err := h.collectionConsole.Grants(ctx, scope, id)
	if err != nil {
		h.collectionFailure(w, r, "list collection grants", err)
		return
	}
	grantees, err := h.collectionConsole.Grantees(ctx, scope, id)
	if err != nil {
		h.collectionFailure(w, r, "list collection grantees", err)
		return
	}
	access := organizationAccessFromRequest(r)
	state.Organization, state.Collection, state.Grants, state.Grantees = access.Organization, item, grants, grantees
	state.Shell = h.organizationShell(r, access, sectionCollections, collectionCrumbs(r, access.Organization, item, appshell.Crumb{Label: t(ctx, "collections.access.title")})...)
	h.renderPageOrFragment(w, r, status, collectionAccessPage(state), collectionAccessMain(state))
}

// accessFailure answers a refused grant or revocation: a subject that left
// and a deleted owner are shown on the page, a malformed request is a bad
// one, and anything else is a collection failure.
func (h *handler) accessFailure(w http.ResponseWriter, r *http.Request, id, operation string, err error) {
	switch {
	case errors.Is(err, collectiondomain.ErrSubjectGone):
		h.showCollectionAccess(w, r, http.StatusConflict, id, collectionAccessState{Error: "collections.error.subject_gone"})
	case errors.Is(err, collectiondomain.ErrOwnerDeleted):
		h.showCollectionAccess(w, r, http.StatusConflict, id, collectionAccessState{Error: "collections.error.owner_deleted"})
	case errors.Is(err, collectiondomain.ErrInvalidGrant):
		h.renderPageOrFragment(w, r, http.StatusBadRequest, invalidRequestPage(), invalidRequestMain())
	default:
		h.collectionFailure(w, r, operation, err)
	}
}

func (h *handler) grantCollection(w http.ResponseWriter, r *http.Request) {
	id, ok := h.collectionID(w, r)
	if !ok || !h.parseSourceRequest(w, r) {
		return
	}
	kind, subject, ok := grantSubjectFromRequest(r)
	if !ok {
		h.showCollectionAccess(w, r, http.StatusBadRequest, id, collectionAccessState{Error: "collections.error.no_subject"})
		return
	}
	given, err := h.collectionConsole.Grant(r.Context(), collectionScope(r), collectionActor(r), id, kind, subject)
	if err != nil {
		h.accessFailure(w, r, id, "grant collection", err)
		return
	}
	h.redirectAfterAccessChange(w, r, id, given, "granted")
}

// revokeCollectionGrant removes a grant. Revoking an absent grant succeeds,
// so a repeated submission lands on the page too.
func (h *handler) revokeCollectionGrant(w http.ResponseWriter, r *http.Request) {
	id, ok := h.collectionID(w, r)
	if !ok || !h.parseSourceRequest(w, r) {
		return
	}
	kind, subject, ok := grantSubjectFromRequest(r)
	if !ok {
		h.renderPageOrFragment(w, r, http.StatusBadRequest, invalidRequestPage(), invalidRequestMain())
		return
	}
	revoked, err := h.collectionConsole.Revoke(r.Context(), collectionScope(r), collectionActor(r), id, kind, subject)
	if err != nil {
		h.accessFailure(w, r, id, "revoke collection grant", err)
		return
	}
	h.redirectAfterAccessChange(w, r, id, revoked, "revoked")
}

// redirectAfterAccessChange returns to the access page, announcing the change
// only when there was one: a repeated submission changes nothing.
func (h *handler) redirectAfterAccessChange(w http.ResponseWriter, r *http.Request, id string, changed bool, outcome string) {
	target := collectionAccessPath(organizationAccessFromRequest(r).Organization, id)
	if changed {
		target += "?changed=" + outcome
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

func collectionAccessPath(organization tenantdomain.Organization, id string) string {
	return collectionPath(organization, id) + "/access"
}

// collectionAccessErrorID names the alert of a refused change, which the
// grant form references.
const collectionAccessErrorID = "collection-access-error"

type collectionAccessState struct {
	Shell        appshell.Props
	Organization tenantdomain.Organization
	Collection   collectiondomain.Collection
	Grants       []collectiondomain.Grant
	Grantees     []collectiondomain.Grantee
	// Notice is the message key of the last change, Error of a refused one.
	Notice, Error string
}

func (s collectionAccessState) Path() string {
	return collectionAccessPath(s.Organization, s.Collection.ID)
}

// granteesOf keeps the subjects of one kind, in the order of the store.
func granteesOf(items []collectiondomain.Grantee, kind collectiondomain.SubjectKind) []collectiondomain.Grantee {
	var kept []collectiondomain.Grantee
	for _, item := range items {
		if item.Kind == kind {
			kept = append(kept, item)
		}
	}
	return kept
}
