package httpadapter

import (
	"errors"
	"net/http"
	"strings"

	authdomain "github.com/beewii/rag/internal/core/auth/domain"
	collectiondomain "github.com/beewii/rag/internal/core/collections/domain"
	indexingdomain "github.com/beewii/rag/internal/core/indexing/domain"
	searchdomain "github.com/beewii/rag/internal/core/search/domain"
	sourcedomain "github.com/beewii/rag/internal/core/sources/domain"
	tenantdomain "github.com/beewii/rag/internal/core/tenancy/domain"
	"github.com/beewii/rag/pkg/pluginsdk"
)

func (h *handler) home(w http.ResponseWriter, r *http.Request) {
	tenant, identity := tenantFromRequest(r), identityFromRequest(r)
	if tenant.ID == "" {
		if h.standalone && identity.PlatformRole == "admin:platform" {
			http.Redirect(w, r, "/platform", http.StatusSeeOther)
			return
		}
		http.Redirect(w, r, "/tenants", http.StatusSeeOther)
		return
	}
	organizations, err := h.tenancy.ListAccessibleOrganizations(r.Context(), tenant.ID, identity.ID)
	if err != nil {
		h.logger.ErrorContext(r.Context(), "list organizations", "error", err)
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	switch len(organizations) {
	case 0:
		// A tenant owner with no membership lands here too. Supervising the
		// tenant is a separate surface and never opens an organization.
		if actorFromRequest(r).TenantRole.Permits(tenantdomain.PermissionManageOrganizations) {
			http.Redirect(w, r, "/admin", http.StatusSeeOther)
			return
		}
		h.renderPageOrFragment(w, r, http.StatusForbidden, forbiddenPage(), forbiddenMain())
	case 1:
		http.Redirect(w, r, "/o/"+organizations[0].Slug+"/", http.StatusSeeOther)
	default:
		http.Redirect(w, r, "/organizations", http.StatusSeeOther)
	}
}

func (h *handler) organizations(w http.ResponseWriter, r *http.Request) {
	tenant, identity := tenantFromRequest(r), identityFromRequest(r)
	organizations, err := h.tenancy.ListAccessibleOrganizations(r.Context(), tenant.ID, identity.ID)
	if err != nil {
		h.logger.ErrorContext(r.Context(), "list organizations", "error", err)
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	if len(organizations) == 0 {
		h.renderPageOrFragment(w, r, http.StatusForbidden, forbiddenPage(), forbiddenMain())
		return
	}
	state := organizationsState{Organizations: organizations, Administrative: actorFromRequest(r).TenantRole.Permits(tenantdomain.PermissionManageOrganizations)}
	h.renderPageOrFragment(w, r, http.StatusOK, organizationsPage(state), organizationsMain(state))
}

func (h *handler) organization(w http.ResponseWriter, r *http.Request) {
	tenant, identity := tenantFromRequest(r), identityFromRequest(r)
	access, err := h.tenancy.ResolveAccessibleOrganization(r.Context(), tenant.ID, identity.ID, r.PathValue("organizationSlug"))
	if errors.Is(err, tenantdomain.ErrNotFound) {
		h.notFound(w, r)
		return
	}
	if err != nil {
		h.logger.ErrorContext(r.Context(), "resolve organization", "error", err)
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	h.rememberOrganization(w, r, access.Organization.Slug)
	state := h.homeOverview(r, access)
	state.Shell = h.organizationShell(r, access, sectionHome)
	h.renderPageOrFragment(w, r, http.StatusOK, organizationPage(state), organizationMain(state))
}

// homeOverview gathers the home of an organization from the screens the
// viewer may open, each read with the permission its own route checks. A
// part that fails to read is left out and logged, so one store error never
// takes the home page down.
func (h *handler) homeOverview(r *http.Request, access tenantdomain.OrganizationAccess) organizationState {
	ctx := r.Context()
	organization := access.Organization
	base := "/o/" + organization.Slug
	state := organizationState{Access: access, FirstName: firstName(identityFromRequest(r))}
	fail := func(operation string, err error) {
		h.logger.ErrorContext(ctx, operation, "organization_id", organization.ID, "error", err)
	}
	if h.searchConsole != nil {
		state.SearchPath = base + "/search"
	}
	if h.sourceConsole != nil && access.Role.Permits(tenantdomain.PermissionManageSources) {
		state.SourcesPath = base + "/sources"
		if scope, err := sourcedomain.NewScope(organization.TenantID, organization.ID); err != nil {
			fail("home source scope", err)
		} else if sources, err := h.sourceConsole.List(ctx, scope); err != nil {
			fail("home list sources", err)
		} else {
			state.Sources, state.SourcesRead = sources, true
		}
		if h.indexConsole != nil {
			state.IndexingPath = base + "/indexing"
			if scope, err := indexingdomain.NewScope(organization.TenantID, organization.ID); err != nil {
				fail("home indexing scope", err)
			} else if snapshot, err := h.indexConsole.Snapshot(ctx, scope); err != nil {
				fail("home indexing snapshot", err)
			} else {
				state.Indexing, state.IndexingRead = snapshot, true
			}
		}
	}
	if h.collectionConsole != nil && access.Role.Permits(tenantdomain.PermissionManageCollections) {
		state.CollectionsPath = base + "/collections"
		if scope, err := collectiondomain.NewScope(organization.TenantID, organization.ID); err != nil {
			fail("home collection scope", err)
		} else if collections, err := h.collectionConsole.List(ctx, scope); err != nil {
			fail("home list collections", err)
		} else {
			state.Collections, state.CollectionsRead = len(collections), true
		}
	}
	state.Slots = h.pluginSlots(r, pluginsdk.SlotTenantHome, organizationPluginRoles(r, access), organization.Slug)
	// Only the home of a reader lists the readable collections.
	if h.searchConsole != nil && !state.Administrative() {
		if scope, err := searchdomain.NewScope(organization.TenantID, organization.ID); err != nil {
			fail("home search scope", err)
		} else if choices, err := h.searchConsole.Choices(ctx, scope, identityFromRequest(r).ID); err != nil {
			fail("home search choices", err)
		} else {
			state.Readable, state.ReadableRead = choices.Collections, true
		}
	}
	return state
}

// firstName greets a person by the first word of their display name; without
// one the greeting names nobody.
func firstName(identity authdomain.Identity) string {
	if fields := strings.Fields(identity.DisplayName); len(fields) > 0 {
		return fields[0]
	}
	return ""
}
