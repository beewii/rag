package httpadapter

import (
	"context"
	"time"

	"github.com/a-h/templ"

	"github.com/beewii/rag/internal/adapter/driving/http/components/appshell"
	authdomain "github.com/beewii/rag/internal/core/auth/domain"
	"github.com/beewii/rag/internal/core/indexing/reindex"
	platformdomain "github.com/beewii/rag/internal/core/platform/domain"
	plugindomain "github.com/beewii/rag/internal/core/plugins/domain"
	searchdomain "github.com/beewii/rag/internal/core/search/domain"
	sourcedomain "github.com/beewii/rag/internal/core/sources/domain"
	tenantdomain "github.com/beewii/rag/internal/core/tenancy/domain"
)

type tenantsState struct {
	Tenants       []authdomain.TenantAccess
	PlatformAdmin bool
	// PluginNavigation lists the granted principal pages of platform plugins.
	PluginNavigation []appshell.Item
}

// View state is passed as one value per page so a template never has to decide
// what the viewer may do. The handler answers that once, from the permissions.

type organizationsState struct {
	Organizations []tenantdomain.Organization
	// Administrative shows the tenant console entry. It follows the tenant
	// role, which is why a tenant owner sees the link on pages that are
	// otherwise organization-scoped.
	Administrative bool
}

// tab is one sub-page of an object in a tabNav.
type tab struct {
	Href    string
	Label   string
	Count   string
	Current bool
}

// organizationState is the home of an organization. A path is set when the
// viewer may open that screen; the matching Read flag reports that its data
// was read, so a part that failed is left out rather than shown empty.
type organizationState struct {
	Shell     appshell.Props
	Access    tenantdomain.OrganizationAccess
	FirstName string

	SearchPath string
	// Readable lists the collections with a document the viewer may read.
	Readable     []searchdomain.Collection
	ReadableRead bool

	SourcesPath string
	Sources     []sourcedomain.Source
	SourcesRead bool

	IndexingPath string
	Indexing     reindex.Snapshot
	IndexingRead bool

	CollectionsPath string
	Collections     int
	CollectionsRead bool

	// Slots holds what tenant plugins render on the home.
	Slots []pluginSlot
}

// Greeting says hello by first name, or plainly without a display name.
func (s organizationState) Greeting(ctx context.Context) string {
	if s.FirstName == "" {
		return t(ctx, "home.hello")
	}
	return t(ctx, "home.greeting", s.FirstName)
}

// Administrative shows the overview of a member who manages sources or
// collections; anyone else gets the search and the readable collections.
func (s organizationState) Administrative() bool {
	return s.SourcesPath != "" || s.CollectionsPath != ""
}

func (s organizationState) ActiveSources() int {
	active := 0
	for _, item := range s.Sources {
		if item.State == sourcedomain.StateActive {
			active++
		}
	}
	return active
}

// IndexTotal counts the documents of the served profile, in any state.
func (s organizationState) IndexTotal() int {
	counts := s.Indexing.Serving
	return counts.Pending + counts.Indexing + counts.Indexed + counts.Failed
}

// IndexedPercent is the share of the served profile already indexed, rounded
// down so that 100 means everything.
func (s organizationState) IndexedPercent() int {
	if total := s.IndexTotal(); total > 0 {
		return s.Indexing.Serving.Indexed * 100 / total
	}
	return 0
}

// homeAttention is one point of the home that asks for an action.
type homeAttention struct {
	Tone   string
	Title  string
	Detail string
	Action string
	Href   string
}

// maxHomeAttention bounds the list: the screens behind it show the rest.
const maxHomeAttention = 6

// Attention lists what needs an action, most severe first: sources whose
// last connection test failed, sources without a credential, documents that
// failed to index, then a profile being built.
func (s organizationState) Attention(ctx context.Context) []homeAttention {
	var items []homeAttention
	base := "/o/" + s.Access.Organization.Slug
	for _, item := range s.Sources {
		if item.LastTest != nil && item.LastTest.Outcome != sourcedomain.TestSucceeded {
			items = append(items, homeAttention{Tone: "destructive", Title: t(ctx, "home.attention.test.title", item.Name),
				Detail: t(ctx, "sources.outcome."+string(item.LastTest.Outcome)), Action: t(ctx, "home.attention.open_source"), Href: sourcePath(s.Access.Organization, item.ID)})
		}
	}
	for _, item := range s.Sources {
		if item.CredentialSetAt == nil {
			items = append(items, homeAttention{Tone: "warning", Title: t(ctx, "home.attention.credential.title", item.Name),
				Detail: t(ctx, "home.attention.credential.detail"), Action: t(ctx, "home.attention.open_source"), Href: sourcePath(s.Access.Organization, item.ID)})
		}
	}
	if s.IndexingRead {
		if failed := s.Indexing.Serving.Failed + s.Indexing.Building.Failed; failed > 0 {
			items = append(items, homeAttention{Tone: "warning", Title: t(ctx, "home.attention.failed.title", failed),
				Detail: t(ctx, "home.attention.failed.detail"), Action: t(ctx, "home.attention.open_indexing"), Href: base + "/indexing"})
		}
		if s.Indexing.State.Building != 0 {
			items = append(items, homeAttention{Tone: "info", Title: t(ctx, "home.attention.building.title"),
				Detail: t(ctx, "home.attention.building.detail"), Action: t(ctx, "home.attention.open_indexing"), Href: base + "/indexing"})
		}
	}
	if len(items) > maxHomeAttention {
		items = items[:maxHomeAttention]
	}
	return items
}

type teamsState struct {
	Shell        appshell.Props
	Organization tenantdomain.Organization
	Teams        []tenantdomain.Team
	Writable     bool
	ConsoleURL   string
}

// teamState splits writability because teams and their memberships can have
// different owners.
type teamState struct {
	Shell           appshell.Props
	Organization    tenantdomain.Organization
	Team            tenantdomain.Team
	Members         []tenantdomain.TeamMember
	Candidates      []tenantdomain.OrganizationMember
	TeamWritable    bool
	MembersWritable bool
	ConsoleURL      string
}

func (s teamState) Path() string { return teamPath(s.Organization, s.Team.Slug) }

type sourcesState struct {
	Shell        appshell.Props
	Organization tenantdomain.Organization
	Sources      []sourcedomain.Source
}

// newSourceState is the Add source page. An empty Provider shows the choice
// of the providers the deployment serves.
type newSourceState struct {
	Shell                appshell.Props
	Organization         tenantdomain.Organization
	Providers            []sourcedomain.Provider
	Provider             sourcedomain.Provider
	CredentialsAvailable bool
	// Connectors are the connector plugins that serve the organization,
	// with the locations each offers it.
	Connectors []sourcedomain.PluginConnector
	Form       sourceForm
	// Error is the message key of a refused submission, FieldErrors the keys
	// of the fields the adapter checks itself.
	Error       string
	FieldErrors map[string]string
}

// sourceState is the page of one source, and its removal confirmation.
// ErrorSection names the form a refused action came from.
type sourceState struct {
	Shell                appshell.Props
	Organization         tenantdomain.Organization
	Source               sourcedomain.Source
	CredentialsAvailable bool
	// Synchronization shows the catalog, the runs and the manual
	// synchronization of the source.
	Synchronization bool
	// Connectors are the connector plugins of a plugin source page.
	Connectors []sourcedomain.PluginConnector
	Form       sourceForm
	// FormVersion is the version a kept edit form was based on; zero means
	// the version of Source.
	FormVersion  time.Time
	Error        string
	ErrorSection string
	FieldErrors  map[string]string
}

// pluginSource reports a source whose plugin keeps the credential.
func (s sourceState) pluginSource() bool { return s.Source.Provider == sourcedomain.ProviderPlugin }

// blocked reports a form that cannot be submitted: a provider whose
// credential RAG keeps, in a deployment without a credential key.
func (s newSourceState) blocked() bool {
	return !s.CredentialsAvailable && s.Provider != sourcedomain.ProviderPlugin
}

func (s sourceState) Path() string { return sourcePath(s.Organization, s.Source.ID) }

// Version is the optimistic version a form of the page is based on, with the
// full precision of the stored timestamp.
func (s sourceState) Version() string { return s.Source.UpdatedAt.UTC().Format(time.RFC3339Nano) }

// EditVersion is the version of the edit form: the one its kept values were
// based on, so a stale form stays a conflict.
func (s sourceState) EditVersion() string {
	if s.FormVersion.IsZero() {
		return s.Version()
	}
	return s.FormVersion.UTC().Format(time.RFC3339Nano)
}

func (s sourceState) ErrorFor(section string) string {
	if s.ErrorSection == section {
		return s.Error
	}
	return ""
}

// candidateLabel names an organization member in the add-member list. A
// suspended organization membership can still join a team, so it is marked.
func candidateLabel(ctx context.Context, member tenantdomain.OrganizationMember) string {
	label := member.Email
	if member.DisplayName != "" {
		label = member.DisplayName + " (" + member.Email + ")"
	}
	if member.Status != tenantdomain.StatusActive {
		label += " - " + t(ctx, "status."+string(member.Status))
	}
	return label
}

// The pages of the tenant console carry ConsoleURL, the link of a managed
// notice, empty when the deployment names no Console.
type adminOrganizationsState struct {
	Shell         appshell.Props
	Organizations []tenantdomain.Organization
	Writable      bool
	ConsoleURL    string
	// Slots holds what tenant plugins render on the console overview.
	Slots []pluginSlot
}

type adminAccountsState struct {
	Shell      appshell.Props
	Accounts   []tenantdomain.Account
	Writable   bool
	ConsoleURL string
}

type adminPluginsState struct {
	Shell   appshell.Props
	Plugins []PluginInfo
	// Open marks the plugins whose console the viewer is granted and that
	// serve the tenant.
	Open map[string]bool
	// Activations is the state of each plugin for the tenant; a plugin
	// without one is neither offered nor enabled.
	Activations map[string]plugindomain.Activation
	// Error is the message key of a refused change.
	Error string
}

type platformPluginsState struct {
	Plugins []PluginInfo
	// Open marks the platform plugins whose console the viewer is granted.
	Open map[string]bool
	// Offers holds the offer of each tenant plugin, Tenants every tenant it
	// may be offered to; both are empty without an activation service.
	Offers  map[string]plugindomain.Offer
	Tenants []platformdomain.Tenant
	// Error is the message key of a refused change.
	Error string
	// Events holds the delivery of each plugin with an event position;
	// EventsFailed reports that it could not be read.
	Events       map[string]plugindomain.EventStatus
	EventsFailed bool
}

type adminAuditState struct {
	Shell  appshell.Props
	Events []tenantdomain.Event
}

type membersState struct {
	// Shell is the tenant shell on the tenant console, which supervises an
	// organization without opening it.
	Shell        appshell.Props
	Organization tenantdomain.Organization
	Members      []tenantdomain.OrganizationMember
	Writable     bool
	// Administrative selects the tenant console form action instead of the
	// organization one, because the two routes carry different authorization.
	Administrative bool
	ManageOwners   bool
	ConsoleURL     string
}

func (s membersState) FormAction() string {
	if s.Administrative {
		return "/admin/organizations/" + s.Organization.Slug + "/members"
	}
	return "/o/" + s.Organization.Slug + "/members"
}

func forbiddenAdminPage() templ.Component {
	return noticePage("notice.forbidden.title", "notice.forbidden.title", "notice.forbidden.message")
}
func forbiddenAdminMain() templ.Component {
	return noticeMain("notice.forbidden.title", "notice.forbidden.title", "notice.forbidden.message")
}

func controlPlanePage() templ.Component {
	return noticePage("notice.control_plane.title", "notice.control_plane.heading", "notice.control_plane.message")
}
func controlPlaneMain() templ.Component {
	return noticeMain("notice.control_plane.title", "notice.control_plane.heading", "notice.control_plane.message")
}

func lastOwnerPage() templ.Component {
	return noticePage("notice.last_owner.title", "notice.last_owner.title", "notice.last_owner.message")
}
func lastOwnerMain() templ.Component {
	return noticeMain("notice.last_owner.title", "notice.last_owner.title", "notice.last_owner.message")
}

func memberLimitPage() templ.Component {
	return noticePage("notice.member_limit.title", "notice.member_limit.title", "notice.member_limit.message")
}
func memberLimitMain() templ.Component {
	return noticeMain("notice.member_limit.title", "notice.member_limit.title", "notice.member_limit.message")
}

func conflictPage() templ.Component {
	return noticePage("notice.conflict.title", "notice.conflict.title", "notice.conflict.message")
}
func conflictMain() templ.Component {
	return noticeMain("notice.conflict.title", "notice.conflict.title", "notice.conflict.message")
}

func invalidRequestPage() templ.Component {
	return noticePage("notice.invalid_request.title", "notice.invalid_request.title", "notice.invalid_request.message")
}
func invalidRequestMain() templ.Component {
	return noticeMain("notice.invalid_request.title", "notice.invalid_request.title", "notice.invalid_request.message")
}

func pluginUnavailablePage() templ.Component {
	return noticePage("notice.plugin_unavailable.title", "notice.plugin_unavailable.title", "notice.plugin_unavailable.message")
}
func pluginUnavailableMain() templ.Component {
	return noticeMain("notice.plugin_unavailable.title", "notice.plugin_unavailable.title", "notice.plugin_unavailable.message")
}

func pluginUpstreamPage() templ.Component {
	return noticePage("notice.plugin_upstream.title", "notice.plugin_upstream.title", "notice.plugin_upstream.message")
}
func pluginUpstreamMain() templ.Component {
	return noticeMain("notice.plugin_upstream.title", "notice.plugin_upstream.title", "notice.plugin_upstream.message")
}

func invalidTenantPage() templ.Component {
	return noticePage("notice.invalid_tenant.title", "notice.invalid_tenant.title", "notice.invalid_tenant.message")
}
func invalidTenantMain() templ.Component {
	return noticeMain("notice.invalid_tenant.title", "notice.invalid_tenant.title", "notice.invalid_tenant.message")
}
