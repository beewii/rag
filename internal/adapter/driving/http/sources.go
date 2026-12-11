package httpadapter

import (
	"context"
	"errors"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/a-h/templ"

	"github.com/beewii/rag/internal/adapter/driving/http/components/appshell"
	sourcedomain "github.com/beewii/rag/internal/core/sources/domain"
	"github.com/beewii/rag/internal/core/sources/synchronization"
	tenantdomain "github.com/beewii/rag/internal/core/tenancy/domain"
)

// sourceManager is what the Sources screens need from the sources context. It
// checks no permission: every route proves manage_sources first.
type sourceManager interface {
	Providers() []sourcedomain.Provider
	PluginConnectors(context.Context, sourcedomain.Scope) ([]sourcedomain.PluginConnector, error)
	CredentialsAvailable() bool
	List(context.Context, sourcedomain.Scope) ([]sourcedomain.Source, error)
	Source(context.Context, sourcedomain.Scope, string) (sourcedomain.Source, error)
	Declare(context.Context, sourcedomain.Scope, sourcedomain.Actor, sourcedomain.Source) (sourcedomain.Source, error)
	Edit(context.Context, sourcedomain.Scope, sourcedomain.Actor, sourcedomain.Source) (sourcedomain.Source, error)
	SetState(context.Context, sourcedomain.Scope, sourcedomain.Actor, string, sourcedomain.State) (sourcedomain.Source, error)
	Remove(context.Context, sourcedomain.Scope, sourcedomain.Actor, string) error
	SetCredential(context.Context, sourcedomain.Scope, sourcedomain.Actor, string, time.Time, sourcedomain.Credential) (sourcedomain.Source, error)
	TestConnection(context.Context, sourcedomain.Scope, string) (sourcedomain.TestResult, error)
}

// Sources are local to RAG in every deployment mode, so no route takes the
// console write gate: manage_sources alone decides.
func (h *handler) registerSourceRoutes(mux *routeMux) {
	manage := func(next http.HandlerFunc) http.HandlerFunc {
		return h.requireOrganizationPermission(tenantdomain.PermissionManageSources, next)
	}
	mux.HandleFunc("GET /o/{organizationSlug}/sources", manage(h.sources))
	mux.HandleFunc("GET /o/{organizationSlug}/sources/new", manage(h.newSource))
	mux.HandleFunc("POST /o/{organizationSlug}/sources", manage(h.createSource))
	mux.HandleFunc("GET /o/{organizationSlug}/sources/{sourceID}", manage(h.source))
	mux.HandleFunc("POST /o/{organizationSlug}/sources/{sourceID}", manage(h.editSource))
	mux.HandleFunc("POST /o/{organizationSlug}/sources/{sourceID}/credential", manage(h.replaceSourceCredential))
	mux.HandleFunc("POST /o/{organizationSlug}/sources/{sourceID}/test", manage(h.testSource))
	mux.HandleFunc("POST /o/{organizationSlug}/sources/{sourceID}/status", manage(h.setSourceState))
	mux.HandleFunc("GET /o/{organizationSlug}/sources/{sourceID}/delete", manage(h.confirmSourceRemoval))
	mux.HandleFunc("POST /o/{organizationSlug}/sources/{sourceID}/delete", manage(h.removeSource))
}

// Intents of the Add source form.
const (
	sourceIntentSave = "save"
	sourceIntentTest = "test"
)

// sourceScope cannot fail once requireOrganizationPermission has resolved the
// organization: both identifiers come from the database.
func sourceScope(r *http.Request) sourcedomain.Scope {
	access := organizationAccessFromRequest(r)
	scope, _ := sourcedomain.NewScope(access.Organization.TenantID, access.Organization.ID)
	return scope
}

func sourceActor(r *http.Request) sourcedomain.Actor {
	actor := actorFromRequest(r)
	return sourcedomain.Actor{UserID: actor.UserID, RequestID: actor.RequestID}
}

// sourceFailureKey classifies an error of the sources context into a status
// and a message key. The English message an error carries is never shown.
func sourceFailureKey(err error) (int, string, bool) {
	switch {
	case errors.Is(err, sourcedomain.ErrInvalidCredential):
		return http.StatusBadRequest, "sources.error.invalid_credential", true
	case errors.Is(err, sourcedomain.ErrInvalidSource):
		return http.StatusBadRequest, "sources.error.invalid_source", true
	case errors.Is(err, sourcedomain.ErrConflict):
		return http.StatusConflict, "sources.error.conflict", true
	case errors.Is(err, sourcedomain.ErrOwnerDeleted):
		return http.StatusConflict, "sources.error.owner_deleted", true
	case errors.Is(err, sourcedomain.ErrProviderUnavailable):
		return http.StatusConflict, "sources.error.provider_unavailable", true
	case errors.Is(err, sourcedomain.ErrCredentialMissing):
		return http.StatusConflict, "sources.error.credential_missing", true
	case errors.Is(err, sourcedomain.ErrCredentialUnreadable):
		return http.StatusConflict, "sources.error.credential_unreadable", true
	case errors.Is(err, sourcedomain.ErrCredentialUnavailable):
		return http.StatusServiceUnavailable, "sources.error.credential_unavailable", true
	case errors.Is(err, synchronization.ErrInactive):
		return http.StatusConflict, "sync.error.inactive", true
	}
	return 0, "", false
}

// sourceFailure answers an error no form can show: an unknown source is not
// found, a classified error gets its notice, anything else is logged with
// identifiers only.
func (h *handler) sourceFailure(w http.ResponseWriter, r *http.Request, operation string, err error) {
	if errors.Is(err, sourcedomain.ErrNotFound) {
		h.notFound(w, r)
		return
	}
	if status, key, ok := sourceFailureKey(err); ok {
		h.renderPageOrFragment(w, r, status, noticePage("sources.notice.title", "sources.notice.title", key), noticeMain("sources.notice.title", "sources.notice.title", key))
		return
	}
	h.logSourceError(r, operation, err)
	http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
}

func (h *handler) logSourceError(r *http.Request, operation string, err error) {
	h.logger.ErrorContext(r.Context(), operation, "organization_id", organizationAccessFromRequest(r).Organization.ID, "source_id", r.PathValue("sourceID"), "error", err)
}

// parseSourceRequest accepts URL-encoded forms only, so no source route ever
// reads a file.
func (h *handler) parseSourceRequest(w http.ResponseWriter, r *http.Request) bool {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/x-www-form-urlencoded" {
		h.renderPageOrFragment(w, r, http.StatusUnsupportedMediaType, invalidRequestPage(), invalidRequestMain())
		return false
	}
	if err := r.ParseForm(); err != nil {
		h.renderPageOrFragment(w, r, http.StatusBadRequest, invalidRequestPage(), invalidRequestMain())
		return false
	}
	return true
}

// sourceID reads the path identifier, answering not found for one that cannot
// name a source.
func (h *handler) sourceID(w http.ResponseWriter, r *http.Request) (string, bool) {
	id := r.PathValue("sourceID")
	if sourcedomain.ValidateID(id) != nil {
		h.notFound(w, r)
		return "", false
	}
	return id, true
}

func (h *handler) sources(w http.ResponseWriter, r *http.Request) {
	access := organizationAccessFromRequest(r)
	items, err := h.sourceConsole.List(r.Context(), sourceScope(r))
	if err != nil {
		h.sourceFailure(w, r, "list sources", err)
		return
	}
	state := sourcesState{Organization: access.Organization, Sources: items}
	state.Shell = h.organizationShell(r, access, sectionSources, appshell.Crumb{Label: t(r.Context(), "sources.title")})
	h.renderPageOrFragment(w, r, http.StatusOK, sourcesPage(state), sourcesMain(state))
}

func (h *handler) newSource(w http.ResponseWriter, r *http.Request) {
	state, ok := h.newSourceState(w, r, sourcedomain.Provider(r.URL.Query().Get("provider")))
	if !ok {
		return
	}
	state.Form = sourceForm{Provider: state.Provider}
	h.renderNewSource(w, r, http.StatusOK, state)
}

// newSourceState keeps the provider only when the deployment serves it; the
// page otherwise offers the choice. The plugin provider is served only while
// a connector plugin serves the organization.
func (h *handler) newSourceState(w http.ResponseWriter, r *http.Request, provider sourcedomain.Provider) (newSourceState, bool) {
	access := organizationAccessFromRequest(r)
	state := newSourceState{Organization: access.Organization, CredentialsAvailable: h.sourceConsole.CredentialsAvailable()}
	connectors, err := h.sourceConsole.PluginConnectors(r.Context(), sourceScope(r))
	if err != nil {
		h.sourceFailure(w, r, "list connector plugins", err)
		return newSourceState{}, false
	}
	state.Connectors = connectors
	for _, served := range h.sourceConsole.Providers() {
		if served == sourcedomain.ProviderPlugin && len(connectors) == 0 {
			continue
		}
		state.Providers = append(state.Providers, served)
		if served == provider {
			state.Provider = provider
		}
	}
	return state, true
}

func (h *handler) renderNewSource(w http.ResponseWriter, r *http.Request, status int, state newSourceState) {
	access := organizationAccessFromRequest(r)
	ctx := r.Context()
	state.Shell = h.organizationShell(r, access, sectionSources, appshell.Crumb{Label: t(ctx, "sources.title"), Href: sourcesPath(access.Organization)}, appshell.Crumb{Label: t(ctx, "sources.new.title")})
	h.renderPageOrFragment(w, r, status, newSourcePage(state), newSourceMain(state))
}

// createSource validates the source and its credential before any write,
// declares the source, attaches the credential, and tests the connection on
// request. The two writes are separate transactions: a credential that fails
// to attach leaves a saved source without one, which its page reports and
// whose credential form completes, so a retry never declares it twice.
// Attaching the credential advances the version of the source; every form is
// rendered from the source page, which reads the version anew.
func (h *handler) createSource(w http.ResponseWriter, r *http.Request) {
	if !h.parseSourceRequest(w, r) {
		return
	}
	state, ok := h.newSourceState(w, r, sourcedomain.Provider(r.PostForm.Get("provider")))
	if !ok {
		return
	}
	if state.Provider == "" {
		h.renderPageOrFragment(w, r, http.StatusBadRequest, invalidRequestPage(), invalidRequestMain())
		return
	}
	form := sourceFormFromRequest(r, state.Provider)
	state.Form = form
	// A plugin keeps the credential of its sources: RAG asks for none.
	credentialed := state.Provider != sourcedomain.ProviderPlugin
	if credentialed && !state.CredentialsAvailable {
		state.Error = "sources.error.credential_unavailable"
		h.renderNewSource(w, r, http.StatusServiceUnavailable, state)
		return
	}
	draft, fields := form.source()
	if len(fields) > 0 {
		state.FieldErrors, state.Error = fields, "sources.error.invalid_source"
		h.renderNewSource(w, r, http.StatusBadRequest, state)
		return
	}
	draft.State = sourcedomain.StateActive
	var secret sourcedomain.Credential
	if credentialed {
		if _, err := sourcedomain.Normalize(draft); err != nil {
			state.Error = "sources.error.invalid_source"
			h.renderNewSource(w, r, http.StatusBadRequest, state)
			return
		}
		var err error
		if secret, err = sourcedomain.NormalizeCredential(state.Provider, credentialFromRequest(r, state.Provider)); err != nil {
			state.Error = "sources.error.invalid_credential"
			h.renderNewSource(w, r, http.StatusBadRequest, state)
			return
		}
	}
	scope, actor := sourceScope(r), sourceActor(r)
	created, err := h.sourceConsole.Declare(r.Context(), scope, actor, draft)
	if err != nil {
		status, key, ok := sourceFailureKey(err)
		if !ok {
			h.sourceFailure(w, r, "declare source", err)
			return
		}
		if errors.Is(err, sourcedomain.ErrConflict) {
			key = "sources.error.name_taken"
		}
		state.Error = key
		h.renderNewSource(w, r, status, state)
		return
	}
	path := sourcePath(organizationAccessFromRequest(r).Organization, created.ID)
	if credentialed {
		if _, err := h.sourceConsole.SetCredential(r.Context(), scope, actor, created.ID, created.UpdatedAt, secret); err != nil {
			h.logger.ErrorContext(r.Context(), "attach credential to declared source", "organization_id", scope.OrganizationID(), "source_id", created.ID, "error", err)
			http.Redirect(w, r, path, http.StatusSeeOther)
			return
		}
	}
	if r.PostForm.Get("intent") == sourceIntentTest {
		if _, err := h.sourceConsole.TestConnection(r.Context(), scope, created.ID); err != nil {
			h.logger.ErrorContext(r.Context(), "test declared source", "organization_id", scope.OrganizationID(), "source_id", created.ID, "error", err)
		}
	}
	http.Redirect(w, r, path, http.StatusSeeOther)
}

func (h *handler) source(w http.ResponseWriter, r *http.Request) {
	id, ok := h.sourceID(w, r)
	if !ok {
		return
	}
	item, err := h.sourceConsole.Source(r.Context(), sourceScope(r), id)
	if err != nil {
		h.sourceFailure(w, r, "read source", err)
		return
	}
	h.renderSource(w, r, http.StatusOK, sourceState{Source: item, Form: sourceFormFrom(item)})
}

func (h *handler) renderSource(w http.ResponseWriter, r *http.Request, status int, state sourceState) {
	access := organizationAccessFromRequest(r)
	state.Organization = access.Organization
	state.CredentialsAvailable = h.sourceConsole.CredentialsAvailable()
	state.Synchronization = h.syncConsole != nil
	if state.Source.Provider == sourcedomain.ProviderPlugin {
		connectors, err := h.sourceConsole.PluginConnectors(r.Context(), sourceScope(r))
		if err != nil {
			h.sourceFailure(w, r, "list connector plugins", err)
			return
		}
		state.Connectors = connectors
	}
	state.Shell = h.organizationShell(r, access, sectionSources, appshell.Crumb{Label: t(r.Context(), "sources.title"), Href: sourcesPath(access.Organization)}, appshell.Crumb{Label: state.Source.Name})
	h.renderPageOrFragment(w, r, status, sourcePage(state), sourceMain(state))
}

// sourceActionFailure shows a refused action on the page of its source, read
// again so the page reflects the stored state and its current version.
func (h *handler) sourceActionFailure(w http.ResponseWriter, r *http.Request, operation, section string, err error) {
	status, key, ok := sourceFailureKey(err)
	if !ok {
		h.sourceFailure(w, r, operation, err)
		return
	}
	item, readErr := h.sourceConsole.Source(r.Context(), sourceScope(r), r.PathValue("sourceID"))
	if readErr != nil {
		h.sourceFailure(w, r, "read source", readErr)
		return
	}
	h.renderSource(w, r, status, sourceState{Source: item, Form: sourceFormFrom(item), Error: key, ErrorSection: section})
}

// editFailure shows a refused edit. A source changed since the form was
// rendered shows its stored configuration and version, so the change is
// applied again on what is stored. Otherwise the form keeps what the person
// typed with the version it was based on, so a retry still fails if the source
// changes meanwhile; a conflict on that version is a name already taken.
func (h *handler) editFailure(w http.ResponseWriter, r *http.Request, form sourceForm, version time.Time, fields map[string]string, err error) {
	status, key, ok := sourceFailureKey(err)
	if !ok {
		h.sourceFailure(w, r, "edit source", err)
		return
	}
	item, readErr := h.sourceConsole.Source(r.Context(), sourceScope(r), r.PathValue("sourceID"))
	if readErr != nil {
		h.sourceFailure(w, r, "read source", readErr)
		return
	}
	state := sourceState{Source: item, Form: sourceFormFrom(item), Error: key, ErrorSection: sourceSectionEdit}
	if !errors.Is(err, sourcedomain.ErrConflict) || item.UpdatedAt.Equal(version) {
		state.Form, state.FormVersion, state.FieldErrors = form, version, fields
		if errors.Is(err, sourcedomain.ErrConflict) {
			state.Error = "sources.error.name_taken"
		}
	}
	h.renderSource(w, r, status, state)
}

// sourceVersion reads the version a form is based on. It is only ever
// produced by the page, which never renders the zero time, so a malformed or
// zero one is an invalid request.
func sourceVersion(r *http.Request) (time.Time, bool) {
	version, err := time.Parse(time.RFC3339Nano, r.PostForm.Get("version"))
	return version, err == nil && !version.IsZero()
}

func (h *handler) editSource(w http.ResponseWriter, r *http.Request) {
	id, ok := h.sourceID(w, r)
	if !ok || !h.parseSourceRequest(w, r) {
		return
	}
	version, ok := sourceVersion(r)
	if !ok {
		h.renderPageOrFragment(w, r, http.StatusBadRequest, invalidRequestPage(), invalidRequestMain())
		return
	}
	scope := sourceScope(r)
	current, err := h.sourceConsole.Source(r.Context(), scope, id)
	if err != nil {
		h.sourceFailure(w, r, "read source", err)
		return
	}
	form := sourceFormFromRequest(r, current.Provider)
	change, fields := form.source()
	if len(fields) > 0 {
		h.editFailure(w, r, form, version, fields, sourcedomain.ErrInvalidSource)
		return
	}
	change.ID, change.UpdatedAt = id, version
	if _, err := h.sourceConsole.Edit(r.Context(), scope, sourceActor(r), change); err != nil {
		h.editFailure(w, r, form, version, nil, err)
		return
	}
	http.Redirect(w, r, sourcePath(organizationAccessFromRequest(r).Organization, id), http.StatusSeeOther)
}

func (h *handler) replaceSourceCredential(w http.ResponseWriter, r *http.Request) {
	id, ok := h.sourceID(w, r)
	if !ok || !h.parseSourceRequest(w, r) {
		return
	}
	version, ok := sourceVersion(r)
	if !ok {
		h.renderPageOrFragment(w, r, http.StatusBadRequest, invalidRequestPage(), invalidRequestMain())
		return
	}
	scope := sourceScope(r)
	current, err := h.sourceConsole.Source(r.Context(), scope, id)
	if err != nil {
		h.sourceFailure(w, r, "read source", err)
		return
	}
	if _, err := h.sourceConsole.SetCredential(r.Context(), scope, sourceActor(r), id, version, credentialFromRequest(r, current.Provider)); err != nil {
		h.sourceActionFailure(w, r, "replace source credential", sourceSectionCredential, err)
		return
	}
	http.Redirect(w, r, sourcePath(organizationAccessFromRequest(r).Organization, id), http.StatusSeeOther)
}

// testSource runs the connection test; the page it redirects to shows the
// classified result the test recorded.
func (h *handler) testSource(w http.ResponseWriter, r *http.Request) {
	id, ok := h.sourceID(w, r)
	if !ok || !h.parseSourceRequest(w, r) {
		return
	}
	if _, err := h.sourceConsole.TestConnection(r.Context(), sourceScope(r), id); err != nil {
		h.sourceActionFailure(w, r, "test source", sourceSectionTest, err)
		return
	}
	http.Redirect(w, r, sourcePath(organizationAccessFromRequest(r).Organization, id), http.StatusSeeOther)
}

func (h *handler) setSourceState(w http.ResponseWriter, r *http.Request) {
	id, ok := h.sourceID(w, r)
	if !ok || !h.parseSourceRequest(w, r) {
		return
	}
	state, err := sourcedomain.ParseState(r.PostForm.Get("state"))
	if err != nil {
		h.renderPageOrFragment(w, r, http.StatusBadRequest, invalidRequestPage(), invalidRequestMain())
		return
	}
	if _, err := h.sourceConsole.SetState(r.Context(), sourceScope(r), sourceActor(r), id, state); err != nil {
		h.sourceActionFailure(w, r, "change source state", sourceSectionStatus, err)
		return
	}
	http.Redirect(w, r, sourcePath(organizationAccessFromRequest(r).Organization, id), http.StatusSeeOther)
}

func (h *handler) confirmSourceRemoval(w http.ResponseWriter, r *http.Request) {
	id, ok := h.sourceID(w, r)
	if !ok {
		return
	}
	item, err := h.sourceConsole.Source(r.Context(), sourceScope(r), id)
	if err != nil {
		h.sourceFailure(w, r, "read source", err)
		return
	}
	h.renderSourceRemoval(w, r, http.StatusOK, sourceState{Source: item})
}

func (h *handler) renderSourceRemoval(w http.ResponseWriter, r *http.Request, status int, state sourceState) {
	access := organizationAccessFromRequest(r)
	ctx := r.Context()
	state.Organization = access.Organization
	state.Shell = h.organizationShell(r, access, sectionSources,
		appshell.Crumb{Label: t(ctx, "sources.title"), Href: sourcesPath(access.Organization)},
		appshell.Crumb{Label: state.Source.Name, Href: sourcePath(access.Organization, state.Source.ID)},
		appshell.Crumb{Label: t(ctx, "sources.remove.title")})
	h.renderPageOrFragment(w, r, status, sourceRemovalPage(state), sourceRemovalMain(state))
}

// removeSource deletes the source and its credential once the confirmation
// page was submitted. Removing an absent source succeeds, so a repeated
// submission lands on the list too.
func (h *handler) removeSource(w http.ResponseWriter, r *http.Request) {
	id, ok := h.sourceID(w, r)
	if !ok || !h.parseSourceRequest(w, r) {
		return
	}
	scope := sourceScope(r)
	if r.PostForm.Get("confirm") != "yes" {
		item, err := h.sourceConsole.Source(r.Context(), scope, id)
		if err != nil {
			h.sourceFailure(w, r, "read source", err)
			return
		}
		h.renderSourceRemoval(w, r, http.StatusBadRequest, sourceState{Source: item, Error: "sources.error.remove_unconfirmed"})
		return
	}
	if err := h.sourceConsole.Remove(r.Context(), scope, sourceActor(r), id); err != nil {
		h.sourceFailure(w, r, "remove source", err)
		return
	}
	http.Redirect(w, r, sourcesPath(organizationAccessFromRequest(r).Organization), http.StatusSeeOther)
}

// Sections of the source page an error belongs to.
const (
	sourceSectionEdit       = "edit"
	sourceSectionCredential = "credential"
	sourceSectionTest       = "test"
	sourceSectionStatus     = "status"
	sourceSectionSync       = "sync"
)

// sourceForm holds the submitted name and location of a source, as typed. It
// never holds a credential: a form shown again always asks for it anew.
type sourceForm struct {
	Provider sourcedomain.Provider
	Name     string
	Endpoint string
	Region   string
	Bucket   string
	Prefix   string
	Host     string
	Port     string
	Share    string
	Path     string
	// Location is the chosen plugin location, as pluginLocationValue
	// writes it.
	Location string
}

// pluginLocationValue is the form value of a plugin location: the plugin,
// whose name holds no slash, then the reference.
func pluginLocationValue(location sourcedomain.PluginLocation) string {
	return location.Plugin + "/" + location.Reference
}

// pluginChoice is one option of the location field of a plugin source.
type pluginChoice struct {
	Value string
	Label string
}

type pluginChoiceGroup struct {
	Label   string
	Choices []pluginChoice
}

// pluginChoices groups the offered locations by plugin. current, the
// location of the edited source, stays a choice when its plugin no longer
// offers it, so the form shows what is stored.
func pluginChoices(connectors []sourcedomain.PluginConnector, current *sourcedomain.PluginLocation) []pluginChoiceGroup {
	var groups []pluginChoiceGroup
	found := current == nil
	for _, connector := range connectors {
		group := pluginChoiceGroup{Label: connector.DisplayName}
		for _, location := range connector.Locations {
			found = found || (location.Plugin == current.Plugin && location.Reference == current.Reference)
			group.Choices = append(group.Choices, pluginChoice{Value: pluginLocationValue(location), Label: location.Label})
		}
		if len(group.Choices) > 0 {
			groups = append(groups, group)
		}
	}
	if !found {
		groups = append(groups, pluginChoiceGroup{Label: current.Plugin, Choices: []pluginChoice{{Value: pluginLocationValue(*current), Label: current.Label}}})
	}
	return groups
}

func sourceFormFromRequest(r *http.Request, provider sourcedomain.Provider) sourceForm {
	form := sourceForm{Provider: provider, Name: r.PostForm.Get("name")}
	switch provider {
	case sourcedomain.ProviderS3:
		form.Endpoint, form.Region, form.Bucket, form.Prefix = r.PostForm.Get("endpoint"), r.PostForm.Get("region"), r.PostForm.Get("bucket"), r.PostForm.Get("prefix")
	case sourcedomain.ProviderSMB:
		form.Host, form.Port, form.Share, form.Path = r.PostForm.Get("host"), r.PostForm.Get("port"), r.PostForm.Get("share"), r.PostForm.Get("path")
	case sourcedomain.ProviderPlugin:
		form.Location = r.PostForm.Get("location")
	}
	return form
}

func sourceFormFrom(item sourcedomain.Source) sourceForm {
	form := sourceForm{Provider: item.Provider, Name: item.Name}
	if item.S3 != nil {
		form.Endpoint, form.Region, form.Bucket, form.Prefix = item.S3.Endpoint, item.S3.Region, item.S3.Bucket, item.S3.Prefix
	}
	if item.SMB != nil {
		form.Host, form.Port, form.Share, form.Path = item.SMB.Host, strconv.Itoa(item.SMB.Port), item.SMB.Share, item.SMB.Path
	}
	if item.Plugin != nil {
		form.Location = pluginLocationValue(*item.Plugin)
	}
	return form
}

// source builds the source the form describes. The fields the adapter parses
// itself report their own error key; the rules of the domain apply after.
func (f sourceForm) source() (sourcedomain.Source, map[string]string) {
	item := sourcedomain.Source{Provider: f.Provider, Name: f.Name}
	switch f.Provider {
	case sourcedomain.ProviderS3:
		item.S3 = &sourcedomain.S3Location{Endpoint: f.Endpoint, Region: f.Region, Bucket: f.Bucket, Prefix: f.Prefix}
	case sourcedomain.ProviderSMB:
		port := 0
		if value := strings.TrimSpace(f.Port); value != "" {
			parsed, err := strconv.Atoi(value)
			if err != nil || parsed < 1 || parsed > 65535 {
				return sourcedomain.Source{}, map[string]string{"port": "sources.error.port"}
			}
			port = parsed
		}
		item.SMB = &sourcedomain.SMBLocation{Host: f.Host, Port: port, Share: f.Share, Path: f.Path}
	case sourcedomain.ProviderPlugin:
		plugin, reference, ok := strings.Cut(f.Location, "/")
		if !ok || plugin == "" || reference == "" {
			return sourcedomain.Source{}, map[string]string{"location": "sources.error.plugin_location"}
		}
		// The sources context reads the label from the plugin.
		item.Plugin = &sourcedomain.PluginLocation{Plugin: plugin, Reference: reference}
	}
	return item, nil
}

func credentialFromRequest(r *http.Request, provider sourcedomain.Provider) sourcedomain.Credential {
	secret := sourcedomain.Credential{Provider: provider}
	switch provider {
	case sourcedomain.ProviderS3:
		secret.S3 = &sourcedomain.S3Credential{AccessKeyID: r.PostForm.Get("access_key_id"), SecretAccessKey: r.PostForm.Get("secret_access_key")}
	case sourcedomain.ProviderSMB:
		secret.SMB = &sourcedomain.SMBCredential{Username: r.PostForm.Get("username"), Password: r.PostForm.Get("password"), Domain: r.PostForm.Get("domain")}
	}
	return secret
}

func sourcesPath(organization tenantdomain.Organization) string {
	return "/o/" + organization.Slug + "/sources"
}

func sourcePath(organization tenantdomain.Organization, id string) string {
	return sourcesPath(organization) + "/" + id
}

// sourcePluginLocationDescription names what describes the location field.
func sourcePluginLocationDescription(fieldError string) string {
	if fieldError != "" {
		return "source-location-hint source-location-error"
	}
	return "source-location-hint"
}

// sourceFormErrorID names the alert of a refused submission, which the form
// it belongs to references. A page shows one such alert at most.
const sourceFormErrorID = "source-form-error"

type sourceFieldProps struct {
	ID           string
	Name         string
	Label        string
	Hint         string
	Value        string
	Type         string
	Required     bool
	MaxLength    string
	Autocomplete string
	InputMode    string
	// Error is the message key of a field the adapter checks itself.
	Error string
}

func (p sourceFieldProps) inputType() string {
	if p.Type == "" {
		return "text"
	}
	return p.Type
}

func (p sourceFieldProps) attributes() templ.Attributes {
	attributes := templ.Attributes{}
	if p.MaxLength != "" {
		attributes["maxlength"] = p.MaxLength
	}
	if p.Autocomplete != "" {
		attributes["autocomplete"] = p.Autocomplete
	}
	if p.InputMode != "" {
		attributes["inputmode"] = p.InputMode
	}
	var described []string
	if p.Hint != "" {
		described = append(described, p.ID+"-hint")
	}
	if p.Error != "" {
		described = append(described, p.ID+"-error")
		attributes["aria-invalid"] = "true"
	}
	if len(described) > 0 {
		attributes["aria-describedby"] = strings.Join(described, " ")
	}
	return attributes
}

// sourceLocation writes the location of a source the way its provider names
// it.
func sourceLocation(item sourcedomain.Source) string {
	switch {
	case item.S3 != nil:
		location := item.S3.Endpoint + "/" + item.S3.Bucket
		if item.S3.Prefix != "" {
			location += "/" + item.S3.Prefix
		}
		return location
	case item.SMB != nil:
		location := `\\` + item.SMB.Host
		if item.SMB.Port != 0 && item.SMB.Port != 445 {
			location += ":" + strconv.Itoa(item.SMB.Port)
		}
		location += `\` + item.SMB.Share
		if item.SMB.Path != "" {
			location += `\` + strings.ReplaceAll(item.SMB.Path, "/", `\`)
		}
		return location
	case item.Plugin != nil:
		return item.Plugin.Plugin + ": " + item.Plugin.Label
	}
	return ""
}

func sourceTime(value time.Time) string { return value.UTC().Format("2006-01-02 15:04 UTC") }
