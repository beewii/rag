package httpadapter

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	collectiondomain "github.com/beewii/rag/internal/core/collections/domain"
	tenantdomain "github.com/beewii/rag/internal/core/tenancy/domain"
)

const (
	httpCollectionID      = "00000000-0000-0000-0000-000000000501"
	httpOtherCollectionID = "00000000-0000-0000-0000-000000000502"
)

var collectionVersionAt = time.Date(2026, 11, 14, 10, 30, 0, 123456000, time.UTC)

// fakeCollections stands in for the collections use cases and records the
// calls it receives, with the scope and the actor of each write.
type fakeCollections struct {
	items   []collectiondomain.Collection
	calls   []string
	scopes  []collectiondomain.Scope
	actors  []collectiondomain.Actor
	errs    map[string]error
	created collectiondomain.Collection
	edited  collectiondomain.Collection

	linked, candidates collectiondomain.DocumentPage
	queries            []collectiondomain.DocumentQuery
	selection          []string
	unlinked           int
	// stale answers ErrStaleCursor to any listing that names a cursor.
	stale bool

	grants   []collectiondomain.Grant
	grantees []collectiondomain.Grantee
	subject  string
	// unchanged makes a grant or a revocation report no change.
	unchanged bool
}

func newFakeCollections() *fakeCollections {
	return &fakeCollections{errs: map[string]error{}, items: []collectiondomain.Collection{
		{ID: httpCollectionID, Name: "Contracts", Description: "Signed contracts\nof 2026", UpdatedAt: collectionVersionAt},
		{ID: httpOtherCollectionID, Name: "Board", UpdatedAt: collectionVersionAt},
	}}
}

func (f *fakeCollections) record(call string, scope collectiondomain.Scope, actor *collectiondomain.Actor) error {
	f.calls = append(f.calls, call)
	f.scopes = append(f.scopes, scope)
	if actor != nil {
		f.actors = append(f.actors, *actor)
	}
	return f.errs[strings.SplitN(call, ":", 2)[0]]
}

func (f *fakeCollections) List(_ context.Context, scope collectiondomain.Scope) ([]collectiondomain.Collection, error) {
	if err := f.record("list", scope, nil); err != nil {
		return nil, err
	}
	return f.items, nil
}

func (f *fakeCollections) Collection(_ context.Context, scope collectiondomain.Scope, id string) (collectiondomain.Collection, error) {
	if err := f.record("read:"+id, scope, nil); err != nil {
		return collectiondomain.Collection{}, err
	}
	for _, item := range f.items {
		if item.ID == id {
			return item, nil
		}
	}
	return collectiondomain.Collection{}, collectiondomain.ErrNotFound
}

func (f *fakeCollections) Create(_ context.Context, scope collectiondomain.Scope, actor collectiondomain.Actor, item collectiondomain.Collection) (collectiondomain.Collection, error) {
	if err := f.record("create", scope, &actor); err != nil {
		return collectiondomain.Collection{}, err
	}
	f.created = item
	item.ID, item.UpdatedAt = "00000000-0000-0000-0000-000000000599", collectionVersionAt
	return item, nil
}

func (f *fakeCollections) Edit(_ context.Context, scope collectiondomain.Scope, actor collectiondomain.Actor, item collectiondomain.Collection) (collectiondomain.Collection, error) {
	if err := f.record("edit:"+item.ID, scope, &actor); err != nil {
		return collectiondomain.Collection{}, err
	}
	f.edited = item
	return item, nil
}

func (f *fakeCollections) Remove(_ context.Context, scope collectiondomain.Scope, actor collectiondomain.Actor, id string) error {
	return f.record("remove:"+id, scope, &actor)
}

func newCollectionTestHandler(role tenantdomain.OrganizationRole, collections *fakeCollections, ownership map[string]string, logs *bytes.Buffer) http.Handler {
	auth, tenancy := defaultFakes()
	tenancy.membershipRole = role
	if logs == nil {
		logs = &bytes.Buffer{}
	}
	options := Options{Logger: slog.New(slog.NewTextHandler(logs, nil)), Readiness: fakeReadiness{}, Auth: auth, Tenancy: tenancy, Teams: &fakeTeams{}, Ownership: ownership, BaseURL: "http://app.localhost:8080", SessionTTL: time.Hour, AuthRequestTTL: 10 * time.Minute, AuthHandoffTTL: time.Minute, AuthRateLimitPerClient: 30, AuthRateLimitGlobal: 100, TenantConsoleWrites: true, Development: true}
	if collections != nil {
		options.Collections = collections
	}
	return NewHandler(options)
}

func collectionRoutes() []struct{ method, path string } {
	base := "/o/main/collections"
	item := base + "/" + httpCollectionID
	return []struct{ method, path string }{
		{http.MethodGet, base}, {http.MethodGet, base + "/new"}, {http.MethodPost, base}, {http.MethodGet, item}, {http.MethodPost, item},
		{http.MethodGet, item + "/delete"}, {http.MethodPost, item + "/delete"},
		{http.MethodGet, item + "/documents"}, {http.MethodGet, item + "/documents/add"}, {http.MethodPost, item + "/documents"}, {http.MethodPost, item + "/documents/remove"},
		{http.MethodGet, item + "/access"}, {http.MethodPost, item + "/access"}, {http.MethodPost, item + "/access/revoke"},
	}
}

func TestCollectionPagesRenderDocumentAndFragment(t *testing.T) {
	collections := newFakeCollections()
	handler := newCollectionTestHandler(tenantdomain.OrganizationRoleAdmin, collections, nil, nil)
	item := "/o/main/collections/" + httpCollectionID
	for path, want := range map[string][]string{
		"/o/main/collections": {"Contracts", "Board", "Signed contracts\nof 2026", "No description", `href="/o/main/collections/new"`, `href="` + item + `"`},
		"/o/main/collections/new": {`action="/o/main/collections"`, `name="name"`, `maxlength="100"`, `name="description"`, `maxlength="500"`,
			`aria-describedby="new-collection-description-hint"`, "Create collection"},
		item:             {"Contracts", `action="` + item + `"`, `name="version" value="2026-11-14T10:30:00.123456Z"`, `value="Contracts"`, "Signed contracts\nof 2026</textarea>", `href="` + item + `/delete"`, "Remove collection"},
		item + "/delete": {"Remove Contracts?", `action="` + item + `/delete"`, `name="confirm" value="yes"`, `href="` + item + `"`},
	} {
		document := getSource(t, handler, path, false)
		body := document.Body.String()
		if document.Code != http.StatusOK || !strings.HasPrefix(body, "<!doctype html>") {
			t.Fatalf("GET %s document status=%d", path, document.Code)
		}
		for _, fragment := range append(want, `aria-current="page"`, `href="/o/main/collections"`, "Knowledge") {
			if !strings.Contains(body, fragment) {
				t.Errorf("GET %s lacks %q", path, fragment)
			}
		}
		fragment := getSource(t, handler, path, true)
		if fragment.Code != http.StatusOK || strings.Contains(fragment.Body.String(), "<!doctype html>") || !strings.Contains(fragment.Body.String(), "main-content") {
			t.Errorf("GET %s fragment status=%d", path, fragment.Code)
		}
	}
	if collections.scopes[0].TenantID() != httpTenantID || collections.scopes[0].OrganizationID() != httpOrganizationID {
		t.Fatalf("scope = %+v, want the resolved organization", collections.scopes[0])
	}

	collections.items = []collectiondomain.Collection{{ID: httpCollectionID, Name: `<script>alert("name")</script>`, Description: `<img src=x onerror=alert(1)>`, UpdatedAt: collectionVersionAt}}
	for _, path := range []string{"/o/main/collections", item, item + "/delete"} {
		if body := getSource(t, handler, path, false).Body.String(); strings.Contains(body, `<script>alert(`) || strings.Contains(body, `<img src=x`) {
			t.Errorf("GET %s renders collection metadata unescaped", path)
		}
	}
	collections.items = nil
	if body := getSource(t, handler, "/o/main/collections", false).Body.String(); !strings.Contains(body, "No collection yet.") {
		t.Error("an empty list lacks its empty state")
	}
}

func TestCollectionNavigationFollowsManageCollections(t *testing.T) {
	for role, visible := range map[tenantdomain.OrganizationRole]bool{tenantdomain.OrganizationRoleOwner: true, tenantdomain.OrganizationRoleAdmin: true, tenantdomain.OrganizationRoleMember: false} {
		body := getSource(t, newCollectionTestHandler(role, newFakeCollections(), nil, nil), "/o/main/", false).Body.String()
		if got := strings.Contains(body, `href="/o/main/collections"`); got != visible {
			t.Errorf("%s sees the Collections item = %v, want %v", role, got, visible)
		}
		// Without the sources service, the item alone fills the group.
		if got := strings.Contains(body, "Knowledge"); got != visible {
			t.Errorf("%s sees the Knowledge group = %v, want %v", role, got, visible)
		}
	}
	unwired := newCollectionTestHandler(tenantdomain.OrganizationRoleOwner, nil, nil, nil)
	if body := getSource(t, unwired, "/o/main/", false).Body.String(); strings.Contains(body, `href="/o/main/collections"`) {
		t.Error("the Collections item is shown without the collections service")
	}
	if rec := getSource(t, unwired, "/o/main/collections", false); rec.Code != http.StatusNotFound {
		t.Errorf("unwired collections status = %d, want 404", rec.Code)
	}
}

func TestCollectionRoutesRefuseAMemberBeforeTheService(t *testing.T) {
	collections := newFakeCollections()
	handler := newCollectionTestHandler(tenantdomain.OrganizationRoleMember, collections, nil, nil)
	for _, route := range collectionRoutes() {
		var status int
		if route.method == http.MethodGet {
			status = getSource(t, handler, route.path, false).Code
		} else {
			status = postSource(t, handler, route.path, url.Values{"name": {"Taken"}, "confirm": {"yes"}, "version": {collectionVersionAt.Format(time.RFC3339Nano)}, "entry_id": {"00000000-0000-0000-0000-000000000601"}, "subject": {"team:00000000-0000-0000-0000-000000000701"}}).Code
		}
		if status != http.StatusForbidden {
			t.Errorf("member %s %s status = %d, want 403", route.method, route.path, status)
		}
	}
	if len(collections.calls) != 0 {
		t.Fatalf("a member reached the collections service: %v", collections.calls)
	}
	owner := newCollectionTestHandler(tenantdomain.OrganizationRoleOwner, collections, nil, nil)
	if rec := getSource(t, owner, "/o/other/collections", false); rec.Code != http.StatusNotFound {
		t.Errorf("unknown organization status = %d, want 404", rec.Code)
	}
}

// Collections are local in every mode: a control plane owning every console
// resource leaves the collection screens writable.
func TestCollectionWritesIgnoreConsoleOwnership(t *testing.T) {
	ownership := map[string]string{}
	for _, resource := range []string{"tenant", "tenant_domain", "organization", "member", "organization_membership", "team", "team_membership"} {
		ownership[resource] = "control_plane"
	}
	handler := newCollectionTestHandler(tenantdomain.OrganizationRoleAdmin, newFakeCollectionDocuments(), ownership, nil)
	item := "/o/main/collections/" + httpCollectionID
	for path, form := range map[string]url.Values{
		"/o/main/collections":      {"name": {"Invoices"}},
		item:                       {"name": {"Renamed"}, "version": {collectionVersionAt.Format(time.RFC3339Nano)}},
		item + "/delete":           {"confirm": {"yes"}},
		item + "/documents":        {"entry_id": {httpEntryA}},
		item + "/documents/remove": {"entry_id": {httpEntryA}},
		item + "/access":           {"subject": {"team:" + httpGrantTeam}},
		item + "/access/revoke":    {"subject": {"team:" + httpGrantTeam}},
	} {
		if rec := postSource(t, handler, path, form); rec.Code != http.StatusSeeOther {
			t.Errorf("POST %s under managed ownership status = %d, want 303", path, rec.Code)
		}
	}
}

func TestCreateCollectionTakesTheScopeAndTheActorFromTheRequest(t *testing.T) {
	collections := newFakeCollections()
	form := url.Values{"name": {" Invoices "}, "description": {"Paid invoices"}, "tenant_id": {"00000000-0000-0000-0000-000000000999"}, "organization_id": {"00000000-0000-0000-0000-000000000999"}, "id": {httpCollectionID}}
	rec := postSource(t, newCollectionTestHandler(tenantdomain.OrganizationRoleAdmin, collections, nil, nil), "/o/main/collections", form)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/o/main/collections/00000000-0000-0000-0000-000000000599" {
		t.Fatalf("status=%d location=%q", rec.Code, rec.Header().Get("Location"))
	}
	if collections.created != (collectiondomain.Collection{Name: " Invoices ", Description: "Paid invoices"}) {
		t.Fatalf("created = %+v", collections.created)
	}
	if scope := collections.scopes[0]; scope.TenantID() != httpTenantID || scope.OrganizationID() != httpOrganizationID {
		t.Fatalf("scope = %+v, want the resolved organization", scope)
	}
	if actor := collections.actors[0]; actor.UserID != httpUserID || !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(actor.RequestID) {
		t.Fatalf("actor = %+v", actor)
	}
}

func TestCreateCollectionShowsRefusalsWithTheTypedValues(t *testing.T) {
	for name, tc := range map[string]struct {
		err    error
		status int
		want   string
	}{
		"invalid":    {collectiondomain.ErrInvalidCollection, http.StatusBadRequest, "Check the name and the description"},
		"name taken": {collectiondomain.ErrConflict, http.StatusConflict, "Another collection of this organization already uses this name."},
		"deleted":    {collectiondomain.ErrOwnerDeleted, http.StatusConflict, "This organization is being deleted"},
	} {
		collections := newFakeCollections()
		collections.errs["create"] = tc.err
		rec := postSource(t, newCollectionTestHandler(tenantdomain.OrganizationRoleAdmin, collections, nil, nil), "/o/main/collections", url.Values{"name": {"Typed name"}, "description": {"Typed description"}})
		body := rec.Body.String()
		if rec.Code != tc.status || !strings.Contains(body, tc.want) || !strings.Contains(body, `value="Typed name"`) || !strings.Contains(body, "Typed description</textarea>") || !strings.Contains(body, `aria-describedby="collection-form-error"`) {
			t.Errorf("%s: status=%d", name, rec.Code)
		}
	}
	collections := newFakeCollections()
	rec := formRequest(t, newCollectionTestHandler(tenantdomain.OrganizationRoleAdmin, collections, nil, nil), "/o/main/collections", "name=%zz")
	if rec.Code != http.StatusBadRequest || len(collections.calls) != 0 {
		t.Fatalf("malformed form status=%d calls=%v", rec.Code, collections.calls)
	}
}

func TestEditCollection(t *testing.T) {
	item := "/o/main/collections/" + httpCollectionID
	current := collectionVersionAt.Format(time.RFC3339Nano)
	collections := newFakeCollections()
	handler := newCollectionTestHandler(tenantdomain.OrganizationRoleAdmin, collections, nil, nil)
	rec := postSource(t, handler, item, url.Values{"version": {current}, "name": {"Old contracts"}, "description": {"Archived"}})
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != item {
		t.Fatalf("edit status=%d location=%q", rec.Code, rec.Header().Get("Location"))
	}
	if collections.edited.ID != httpCollectionID || collections.edited.Name != "Old contracts" || collections.edited.Description != "Archived" || !collections.edited.UpdatedAt.Equal(collectionVersionAt) {
		t.Fatalf("edited = %+v", collections.edited)
	}
	for _, version := range []string{"", "yesterday", time.Time{}.Format(time.RFC3339Nano)} {
		collections.calls = nil
		if rec := postSource(t, handler, item, url.Values{"version": {version}, "name": {"Renamed"}}); rec.Code != http.StatusBadRequest || len(collections.calls) != 0 {
			t.Errorf("version %q: status=%d calls=%v", version, rec.Code, collections.calls)
		}
	}
}

func TestRefusedCollectionEditKeepsTheVersionOfTheTypedValues(t *testing.T) {
	item := "/o/main/collections/" + httpCollectionID
	stale := collectionVersionAt.Add(-time.Second).Format(time.RFC3339Nano)
	current := collectionVersionAt.Format(time.RFC3339Nano)
	form := func(version string) url.Values {
		return url.Values{"version": {version}, "name": {"Contracts 2026"}, "description": {"Typed"}}
	}
	for name, tc := range map[string]struct {
		form    url.Values
		err     error
		status  int
		want    []string
		without []string
	}{
		"invalid on a stale version": {form(stale), collectiondomain.ErrInvalidCollection, http.StatusBadRequest,
			[]string{`name="version" value="` + stale + `"`, `value="Contracts 2026"`, "Check the name and the description"}, nil},
		"stale version": {form(stale), collectiondomain.ErrConflict, http.StatusConflict,
			[]string{`name="version" value="` + current + `"`, `value="Contracts"`, "This collection changed since the page was opened."}, []string{`value="Contracts 2026"`}},
		"name taken on the current version": {form(current), collectiondomain.ErrConflict, http.StatusConflict,
			[]string{`name="version" value="` + current + `"`, `value="Contracts 2026"`, "Another collection of this organization already uses this name."}, nil},
	} {
		collections := newFakeCollections()
		collections.errs["edit"] = tc.err
		rec := postSource(t, newCollectionTestHandler(tenantdomain.OrganizationRoleAdmin, collections, nil, nil), item, tc.form)
		if rec.Code != tc.status {
			t.Errorf("%s: status = %d, want %d", name, rec.Code, tc.status)
		}
		body := rec.Body.String()
		for _, fragment := range tc.want {
			if !strings.Contains(body, fragment) {
				t.Errorf("%s: response lacks %q", name, fragment)
			}
		}
		for _, fragment := range tc.without {
			if strings.Contains(body, fragment) {
				t.Errorf("%s: response keeps %q", name, fragment)
			}
		}
	}
}

func TestRemoveCollectionNeedsTheConfirmation(t *testing.T) {
	item := "/o/main/collections/" + httpCollectionID
	collections := newFakeCollections()
	handler := newCollectionTestHandler(tenantdomain.OrganizationRoleAdmin, collections, nil, nil)
	rec := postSource(t, handler, item+"/delete", url.Values{})
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "Confirm the removal with the Remove button.") || slices.Contains(collections.calls, "remove:"+httpCollectionID) {
		t.Fatalf("unconfirmed removal status=%d calls=%v", rec.Code, collections.calls)
	}
	rec = postSource(t, handler, item+"/delete", url.Values{"confirm": {"yes"}})
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/o/main/collections" || !slices.Contains(collections.calls, "remove:"+httpCollectionID) {
		t.Fatalf("confirmed removal status=%d location=%q calls=%v", rec.Code, rec.Header().Get("Location"), collections.calls)
	}
	collections.errs["remove"] = collectiondomain.ErrOwnerDeleted
	if rec := postSource(t, handler, item+"/delete", url.Values{"confirm": {"yes"}}); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "This organization is being deleted") {
		t.Fatalf("removal in a deleted organization status=%d", rec.Code)
	}
}

func TestCollectionRoutesAnswerNotFoundForAnUnknownCollection(t *testing.T) {
	collections := newFakeCollections()
	handler := newCollectionTestHandler(tenantdomain.OrganizationRoleAdmin, collections, nil, nil)
	for _, id := range []string{"not-a-uuid", "00000000-0000-0000-0000-00000000050A", "00000000-0000-0000-0000-000000000598"} {
		base := "/o/main/collections/" + id
		for _, rec := range []int{
			getSource(t, handler, base, false).Code,
			getSource(t, handler, base+"/delete", false).Code,
			postSource(t, handler, base+"/delete", url.Values{}).Code,
			getSource(t, handler, base+"/documents", false).Code,
			getSource(t, handler, base+"/documents/add", false).Code,
			postSource(t, handler, base+"/documents", url.Values{"entry_id": {httpEntryA}}).Code,
			postSource(t, handler, base+"/documents/remove", url.Values{"entry_id": {httpEntryA}}).Code,
			getSource(t, handler, base+"/access", false).Code,
			postSource(t, handler, base+"/access", url.Values{"subject": {"team:" + httpGrantTeam}}).Code,
			postSource(t, handler, base+"/access/revoke", url.Values{"subject": {"team:" + httpGrantTeam}}).Code,
		} {
			if rec != http.StatusNotFound {
				t.Errorf("collection %q status = %d, want 404", id, rec)
			}
		}
	}
	for _, call := range collections.calls {
		if !strings.HasSuffix(call, ":00000000-0000-0000-0000-000000000598") {
			t.Fatalf("a malformed identifier reached the service: %v", collections.calls)
		}
	}
}

func TestCollectionFailureIsLoggedWithIdentifiersOnly(t *testing.T) {
	collections := newFakeCollections()
	collections.errs["read"] = errors.New("database unavailable")
	logs := &bytes.Buffer{}
	rec := getSource(t, newCollectionTestHandler(tenantdomain.OrganizationRoleAdmin, collections, nil, logs), "/o/main/collections/"+httpCollectionID, false)
	if rec.Code != http.StatusInternalServerError || !strings.Contains(logs.String(), "organization_id="+httpOrganizationID) || !strings.Contains(logs.String(), "collection_id="+httpCollectionID) {
		t.Fatalf("status=%d log=%q", rec.Code, logs.String())
	}
	if strings.Contains(logs.String(), "Contracts") || strings.Contains(rec.Body.String(), "database unavailable") {
		t.Fatalf("a failure exposes details: log=%q", logs.String())
	}
}

func TestCollectionFailureKey(t *testing.T) {
	for err, want := range map[error]string{
		collectiondomain.ErrInvalidCollection: "collections.error.invalid_collection",
		collectiondomain.ErrConflict:          "collections.error.conflict",
		collectiondomain.ErrOwnerDeleted:      "collections.error.owner_deleted",
	} {
		if _, key, ok := collectionFailureKey(errors.Join(errors.New("wrapped"), err)); !ok || key != want {
			t.Errorf("%v = %q %v, want %q", err, key, ok, want)
		}
	}
	for _, err := range []error{collectiondomain.ErrNotFound, collectiondomain.ErrInvalidScope, errors.New("other")} {
		if _, _, ok := collectionFailureKey(err); ok {
			t.Errorf("%v is classified", err)
		}
	}
}
