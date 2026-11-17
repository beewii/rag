package httpadapter

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	collectiondomain "github.com/beewii/rag/internal/core/collections/domain"
	tenantdomain "github.com/beewii/rag/internal/core/tenancy/domain"
)

const (
	httpEntryA  = "00000000-0000-0000-0000-000000000601"
	httpEntryB  = "00000000-0000-0000-0000-000000000602"
	httpSourceA = "00000000-0000-0000-0000-000000000611"
)

// known answers ErrNotFound for a collection the fake does not hold.
func (f *fakeCollections) known(id string) error {
	for _, item := range f.items {
		if item.ID == id {
			return nil
		}
	}
	return collectiondomain.ErrNotFound
}

func (f *fakeCollections) Documents(_ context.Context, scope collectiondomain.Scope, id string, query collectiondomain.DocumentQuery) (collectiondomain.DocumentPage, error) {
	if err := errors.Join(f.record("documents:"+id, scope, nil), f.known(id)); err != nil {
		return collectiondomain.DocumentPage{}, err
	}
	f.queries = append(f.queries, query)
	if f.stale && query.After != "" {
		return collectiondomain.DocumentPage{}, collectiondomain.ErrStaleCursor
	}
	return f.linked, nil
}

func (f *fakeCollections) Candidates(_ context.Context, scope collectiondomain.Scope, id string, query collectiondomain.DocumentQuery) (collectiondomain.DocumentPage, error) {
	if err := errors.Join(f.record("candidates:"+id, scope, nil), f.known(id)); err != nil {
		return collectiondomain.DocumentPage{}, err
	}
	if _, err := query.Validate(); err != nil {
		return collectiondomain.DocumentPage{}, err
	}
	f.queries = append(f.queries, query)
	if f.stale && query.After != "" {
		return collectiondomain.DocumentPage{}, collectiondomain.ErrStaleCursor
	}
	return f.candidates, nil
}

func (f *fakeCollections) Sources(_ context.Context, scope collectiondomain.Scope) ([]collectiondomain.Source, error) {
	if err := f.record("sources", scope, nil); err != nil {
		return nil, err
	}
	return []collectiondomain.Source{{ID: httpSourceA, Name: "Archives"}}, nil
}

func (f *fakeCollections) AddDocuments(_ context.Context, scope collectiondomain.Scope, actor collectiondomain.Actor, id string, entryIDs []string) (int, error) {
	if err := errors.Join(f.record("link:"+id, scope, &actor), f.known(id)); err != nil {
		return 0, err
	}
	f.selection = entryIDs
	return len(entryIDs), nil
}

func (f *fakeCollections) RemoveDocuments(_ context.Context, scope collectiondomain.Scope, actor collectiondomain.Actor, id string, entryIDs []string) (int, error) {
	if err := errors.Join(f.record("unlink:"+id, scope, &actor), f.known(id)); err != nil {
		return 0, err
	}
	f.selection = entryIDs
	return f.unlinked, nil
}

func newFakeCollectionDocuments() *fakeCollections {
	collections := newFakeCollections()
	collections.linked = collectiondomain.DocumentPage{Documents: []collectiondomain.Document{
		{EntryID: httpEntryA, SourceID: httpSourceA, SourceName: "Archives", Name: "contract.pdf", Path: "legal/contract.pdf", Missed: true},
	}}
	collections.candidates = collectiondomain.DocumentPage{Documents: []collectiondomain.Document{
		{EntryID: httpEntryB, SourceID: httpSourceA, SourceName: "Archives", Name: "report.pdf", Path: "reports/report.pdf"},
	}, Next: httpEntryB}
	collections.unlinked = 1
	return collections
}

// selectAll is the head checkbox of a documents table: unnamed, so it is
// never submitted, and hidden until assets/app/selection.js shows it.
const selectAll = `<input class="size-4 accent-brand" type="checkbox" data-select-all="entry_id" aria-label="Select every document of this page" hidden>`

func TestCollectionDocumentPagesRenderDocumentAndFragment(t *testing.T) {
	collections := newFakeCollectionDocuments()
	handler := newCollectionTestHandler(tenantdomain.OrganizationRoleAdmin, collections, nil, nil)
	item := "/o/main/collections/" + httpCollectionID
	for path, want := range map[string][]string{
		item: {`href="` + item + `/documents"`, "Manage documents"},
		item + "/documents": {"contract.pdf", "legal/contract.pdf", "Archives", "Missing from the last discovery", `name="entry_id" value="` + httpEntryA + `"`,
			`aria-label="Select contract.pdf"`, "Documents of Contracts", `action="` + item + `/documents/remove"`, "Remove selected", `href="` + item + `/documents/add"`, `href="` + item + `"`},
		item + "/documents/add?source=" + httpSourceA + "&q=rep": {"report.pdf", `name="entry_id" value="` + httpEntryB + `"`, `action="` + item + `/documents"`, "Add selected",
			`<option value="` + httpSourceA + `" selected>Archives</option>`, `name="q" value="rep"`, `type="hidden" name="source" value="` + httpSourceA + `"`,
			`href="` + item + `/documents/add?after=` + httpEntryB + `&amp;q=rep&amp;source=` + httpSourceA + `"`, `href="` + item + `/documents"`},
	} {
		document := getSource(t, handler, path, false)
		body := document.Body.String()
		if document.Code != http.StatusOK || !strings.HasPrefix(body, "<!doctype html>") {
			t.Fatalf("GET %s document status=%d", path, document.Code)
		}
		for _, fragment := range append(want, `aria-current="page"`, `href="/o/main/collections"`) {
			if !strings.Contains(body, fragment) {
				t.Errorf("GET %s lacks %q", path, fragment)
			}
		}
		fragment := getSource(t, handler, path, true)
		if fragment.Code != http.StatusOK || strings.Contains(fragment.Body.String(), "<!doctype html>") || !strings.Contains(fragment.Body.String(), "main-content") {
			t.Errorf("GET %s fragment status=%d", path, fragment.Code)
		}
		if path != item && (!strings.Contains(body, selectAll) || !strings.Contains(fragment.Body.String(), selectAll)) {
			t.Errorf("GET %s lacks the checkbox that selects the whole page", path)
		}
	}
	// The paths are visited in map order: find the filtered query.
	filtered := slices.ContainsFunc(collections.queries, func(query collectiondomain.DocumentQuery) bool {
		return query.SourceID == httpSourceA && query.Contains == "rep" && query.Limit == collectionDocumentsPageLength
	})
	if !filtered {
		t.Fatalf("queries = %+v, want the candidates filtered by source and text", collections.queries)
	}
	if scope := collections.scopes[0]; scope.TenantID() != httpTenantID || scope.OrganizationID() != httpOrganizationID {
		t.Fatalf("scope = %+v, want the resolved organization", scope)
	}

	collections.linked.Documents[0].Name, collections.linked.Documents[0].Path = `<script>alert("name")</script>`, `<img src=x onerror=alert(1)>`
	collections.candidates.Documents[0].SourceName = `<script>alert("source")</script>`
	for _, path := range []string{item + "/documents", item + "/documents/add?q=" + url.QueryEscape(`"><script>`)} {
		if body := getSource(t, handler, path, false).Body.String(); strings.Contains(body, `<script>alert(`) || strings.Contains(body, `<img src=x`) || strings.Contains(body, `"><script>`) {
			t.Errorf("GET %s renders document metadata unescaped", path)
		}
	}

	collections.linked, collections.candidates = collectiondomain.DocumentPage{}, collectiondomain.DocumentPage{}
	for path, want := range map[string]string{
		item + "/documents":         "This collection holds no document yet.",
		item + "/documents/add":     "No document of the catalog is left to add.",
		item + "/documents/add?q=x": "No document left to add matches this filter.",
	} {
		if body := getSource(t, handler, path, false).Body.String(); !strings.Contains(body, want) {
			t.Errorf("GET %s lacks its empty state", path)
		}
	}
}

func TestCollectionDocumentPagesShowTheOutcomeOfAChange(t *testing.T) {
	handler := newCollectionTestHandler(tenantdomain.OrganizationRoleAdmin, newFakeCollectionDocuments(), nil, nil)
	item := "/o/main/collections/" + httpCollectionID
	for path, want := range map[string]string{
		item + "/documents?removed=1":    "1 document removed from the collection.",
		item + "/documents?removed=3":    "3 documents removed from the collection.",
		item + "/documents/add?added=1":  "1 document added to the collection.",
		item + "/documents/add?added=12": "12 documents added to the collection.",
	} {
		if body := getSource(t, handler, path, false).Body.String(); !strings.Contains(body, want) {
			t.Errorf("GET %s lacks %q", path, want)
		}
	}
	for _, path := range []string{item + "/documents?removed=0", item + "/documents?removed=abc", item + "/documents/add?added=101", item + "/documents/add?added=-1"} {
		if body := getSource(t, handler, path, false).Body.String(); strings.Contains(body, "from the collection.") || strings.Contains(body, "to the collection.") {
			t.Errorf("GET %s shows a notice", path)
		}
	}
}

func TestCollectionDocumentPagesRestartAStaleCursor(t *testing.T) {
	collections := newFakeCollectionDocuments()
	collections.stale = true
	collections.linked.Next = httpEntryA
	handler := newCollectionTestHandler(tenantdomain.OrganizationRoleAdmin, collections, nil, nil)
	item := "/o/main/collections/" + httpCollectionID
	for _, path := range []string{item + "/documents?after=" + httpEntryB, item + "/documents/add?after=" + httpEntryA} {
		rec := getSource(t, handler, path, false)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "it starts again from the first page") || strings.Contains(rec.Body.String(), `id="first-page"`) {
			t.Errorf("GET %s status=%d, want the first page with a notice", path, rec.Code)
		}
	}
	collections.stale = false
	if body := getSource(t, handler, item+"/documents?after="+httpEntryB, false).Body.String(); !strings.Contains(body, `id="first-page"`) || !strings.Contains(body, `href="`+item+`/documents?after=`+httpEntryA+`"`) {
		t.Error("a later page lacks its pager")
	}
}

func TestAddCollectionDocumentsKeepsTheFilter(t *testing.T) {
	collections := newFakeCollectionDocuments()
	handler := newCollectionTestHandler(tenantdomain.OrganizationRoleAdmin, collections, nil, nil)
	item := "/o/main/collections/" + httpCollectionID
	form := url.Values{"entry_id": {httpEntryB, httpEntryA}, "source": {httpSourceA}, "q": {"annual report"}, "tenant_id": {"00000000-0000-0000-0000-000000000999"}}
	rec := postSource(t, handler, item+"/documents", form)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != item+"/documents/add?added=2&q=annual+report&source="+httpSourceA {
		t.Fatalf("add status=%d location=%q", rec.Code, rec.Header().Get("Location"))
	}
	if len(collections.selection) != 2 || collections.selection[0] != httpEntryB {
		t.Fatalf("selection = %v", collections.selection)
	}
	if scope := collections.scopes[len(collections.scopes)-1]; scope.TenantID() != httpTenantID || scope.OrganizationID() != httpOrganizationID {
		t.Fatalf("scope = %+v", scope)
	}
	if actor := collections.actors[len(collections.actors)-1]; actor.UserID != httpUserID || len(actor.RequestID) != 32 {
		t.Fatalf("actor = %+v", actor)
	}
}

// The head checkbox selects every document of a page: a whole page must fit
// in one change.
func TestAWholePageOfDocumentsFitsOneChange(t *testing.T) {
	if collectionDocumentsPageLength > collectiondomain.MaxSelection {
		t.Fatalf("a page of %d documents exceeds the %d a change accepts", collectionDocumentsPageLength, collectiondomain.MaxSelection)
	}
	item := "/o/main/collections/" + httpCollectionID
	page := url.Values{}
	for range collectionDocumentsPageLength {
		page.Add("entry_id", httpEntryB)
	}
	for path, want := range map[string]string{item + "/documents": item + "/documents/add?added=", item + "/documents/remove": item + "/documents?removed="} {
		collections := newFakeCollectionDocuments()
		collections.unlinked = collectionDocumentsPageLength
		rec := postSource(t, newCollectionTestHandler(tenantdomain.OrganizationRoleAdmin, collections, nil, nil), path, page)
		if rec.Code != http.StatusSeeOther || !strings.HasPrefix(rec.Header().Get("Location"), want) || len(collections.selection) != collectionDocumentsPageLength {
			t.Errorf("POST %s with a whole page: status=%d location=%q selected=%d", path, rec.Code, rec.Header().Get("Location"), len(collections.selection))
		}
	}
}

func TestRemoveCollectionDocuments(t *testing.T) {
	collections := newFakeCollectionDocuments()
	handler := newCollectionTestHandler(tenantdomain.OrganizationRoleAdmin, collections, nil, nil)
	item := "/o/main/collections/" + httpCollectionID
	rec := postSource(t, handler, item+"/documents/remove", url.Values{"entry_id": {httpEntryA}})
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != item+"/documents?removed=1" || len(collections.selection) != 1 {
		t.Fatalf("remove status=%d location=%q selection=%v", rec.Code, rec.Header().Get("Location"), collections.selection)
	}
	// A link already gone removes nothing and shows no count.
	collections.unlinked = 0
	if rec := postSource(t, handler, item+"/documents/remove", url.Values{"entry_id": {httpEntryA}}); rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != item+"/documents" {
		t.Fatalf("repeated remove status=%d location=%q", rec.Code, rec.Header().Get("Location"))
	}
}

func TestCollectionDocumentChangesShowRefusals(t *testing.T) {
	item := "/o/main/collections/" + httpCollectionID
	for name, tc := range map[string]struct {
		err    error
		status int
		want   string
	}{
		"gone":      {collectiondomain.ErrDocumentGone, http.StatusConflict, "A selected document left the catalog"},
		"deleted":   {collectiondomain.ErrOwnerDeleted, http.StatusConflict, "This organization is being deleted"},
		"malformed": {collectiondomain.ErrInvalidSelection, http.StatusBadRequest, "The submitted values are not valid."},
		"unknown":   {collectiondomain.ErrNotFound, http.StatusNotFound, ""},
	} {
		for _, change := range []struct{ path, call string }{{item + "/documents", "link"}, {item + "/documents/remove", "unlink"}} {
			collections := newFakeCollectionDocuments()
			collections.errs[change.call] = tc.err
			rec := postSource(t, newCollectionTestHandler(tenantdomain.OrganizationRoleAdmin, collections, nil, nil), change.path, url.Values{"entry_id": {httpEntryA}})
			if rec.Code != tc.status || !strings.Contains(rec.Body.String(), tc.want) {
				t.Errorf("%s %s: status=%d", name, change.path, rec.Code)
			}
			if tc.status == http.StatusConflict && !strings.Contains(rec.Body.String(), `aria-describedby="collection-documents-error"`) {
				t.Errorf("%s %s: the form does not reference its alert", name, change.path)
			}
		}
	}

	for _, path := range []string{item + "/documents", item + "/documents/remove"} {
		collections := newFakeCollectionDocuments()
		handler := newCollectionTestHandler(tenantdomain.OrganizationRoleAdmin, collections, nil, nil)
		if rec := postSource(t, handler, path, url.Values{}); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "Select at least one document.") {
			t.Errorf("POST %s without a selection: status=%d", path, rec.Code)
		}
		tooMany := url.Values{}
		for range collectiondomain.MaxSelection + 1 {
			tooMany.Add("entry_id", httpEntryA)
		}
		if rec := postSource(t, handler, path, tooMany); rec.Code != http.StatusBadRequest {
			t.Errorf("POST %s with too many documents: status=%d", path, rec.Code)
		}
		if rec := formRequest(t, handler, path, "entry_id=%zz"); rec.Code != http.StatusBadRequest {
			t.Errorf("POST %s with a malformed form: status=%d", path, rec.Code)
		}
		for _, call := range collections.calls {
			if strings.HasPrefix(call, "link:") || strings.HasPrefix(call, "unlink:") {
				t.Fatalf("a refused request reached the change: %v", collections.calls)
			}
		}
	}

	// A malformed filter is a bad request.
	handler := newCollectionTestHandler(tenantdomain.OrganizationRoleAdmin, newFakeCollectionDocuments(), nil, nil)
	for _, query := range []string{"?source=archives", "?after=entry", "?q=" + strings.Repeat("a", collectiondomain.MaxContainsLength+1)} {
		if rec := getSource(t, handler, item+"/documents/add"+query, false); rec.Code != http.StatusBadRequest {
			t.Errorf("GET candidates%s status=%d, want 400", query, rec.Code)
		}
	}
}

func TestCollectionDocumentFailureIsLoggedWithIdentifiersOnly(t *testing.T) {
	collections := newFakeCollectionDocuments()
	collections.errs["documents"] = errors.New("database unavailable")
	logs := &bytes.Buffer{}
	rec := getSource(t, newCollectionTestHandler(tenantdomain.OrganizationRoleAdmin, collections, nil, logs), "/o/main/collections/"+httpCollectionID+"/documents", false)
	if rec.Code != http.StatusInternalServerError || !strings.Contains(logs.String(), "collection_id="+httpCollectionID) {
		t.Fatalf("status=%d log=%q", rec.Code, logs.String())
	}
	if strings.Contains(logs.String(), "contract.pdf") || strings.Contains(rec.Body.String(), "database unavailable") {
		t.Fatalf("a failure exposes details: log=%q", logs.String())
	}
}
