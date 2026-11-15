package httpadapter

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"

	collectiondomain "github.com/beewii/rag/internal/core/collections/domain"
	tenantdomain "github.com/beewii/rag/internal/core/tenancy/domain"
)

const (
	httpGrantMember = "00000000-0000-0000-0000-000000000711"
	httpGrantTeam   = "00000000-0000-0000-0000-000000000701"
	httpOtherTeam   = "00000000-0000-0000-0000-000000000702"
)

func (f *fakeCollections) Grants(_ context.Context, scope collectiondomain.Scope, id string) ([]collectiondomain.Grant, error) {
	if err := errors.Join(f.record("grants:"+id, scope, nil), f.known(id)); err != nil {
		return nil, err
	}
	return f.grants, nil
}

func (f *fakeCollections) Grantees(_ context.Context, scope collectiondomain.Scope, id string) ([]collectiondomain.Grantee, error) {
	if err := errors.Join(f.record("grantees:"+id, scope, nil), f.known(id)); err != nil {
		return nil, err
	}
	return f.grantees, nil
}

func (f *fakeCollections) Grant(_ context.Context, scope collectiondomain.Scope, actor collectiondomain.Actor, id string, kind collectiondomain.SubjectKind, subject string) (bool, error) {
	if err := errors.Join(f.record("grant:"+id, scope, &actor), f.known(id), collectiondomain.ValidateSubject(kind, subject)); err != nil {
		return false, err
	}
	f.subject = string(kind) + ":" + subject
	return !f.unchanged, nil
}

func (f *fakeCollections) Revoke(_ context.Context, scope collectiondomain.Scope, actor collectiondomain.Actor, id string, kind collectiondomain.SubjectKind, subject string) (bool, error) {
	if err := errors.Join(f.record("revoke-grant:"+id, scope, &actor), f.known(id), collectiondomain.ValidateSubject(kind, subject)); err != nil {
		return false, err
	}
	f.subject = string(kind) + ":" + subject
	return !f.unchanged, nil
}

func newFakeCollectionAccess() *fakeCollections {
	collections := newFakeCollectionDocuments()
	collections.grants = []collectiondomain.Grant{
		{Grantee: collectiondomain.Grantee{Kind: collectiondomain.SubjectMember, ID: httpGrantMember, Label: "ada@example.com", Suspended: true}},
		{Grantee: collectiondomain.Grantee{Kind: collectiondomain.SubjectTeam, ID: httpGrantTeam, Label: "Legal"}},
	}
	collections.grantees = []collectiondomain.Grantee{
		{Kind: collectiondomain.SubjectMember, ID: httpUserID, Label: "grace@example.com"},
		{Kind: collectiondomain.SubjectTeam, ID: httpOtherTeam, Label: "Board", Suspended: true},
	}
	return collections
}

func TestCollectionAccessPageRendersDocumentAndFragment(t *testing.T) {
	collections := newFakeCollectionAccess()
	handler := newCollectionTestHandler(tenantdomain.OrganizationRoleAdmin, collections, nil, nil)
	item := "/o/main/collections/" + httpCollectionID
	for path, want := range map[string][]string{
		item: {`href="` + item + `/access"`, "Manage access"},
		item + "/access": {"ada@example.com", "Suspended: no access while it lasts", "Legal", "Member", "Team",
			`name="subject" value="member:` + httpGrantMember + `"`, `name="subject" value="team:` + httpGrantTeam + `"`, `aria-label="Revoke the access of Legal"`,
			`action="` + item + `/access/revoke"`, `action="` + item + `/access"`, `<optgroup label="Members">`, `<option value="member:` + httpUserID + `">grace@example.com</option>`,
			`<optgroup label="Teams">`, `Board (suspended)`, "Members and teams with access to Contracts", `href="` + item + `"`},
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
	}

	collections.grants[1].Grantee.Label = `<script>alert("team")</script>`
	collections.grantees[0].Label = `<img src=x onerror=alert(1)>`
	if body := getSource(t, handler, item+"/access", false).Body.String(); strings.Contains(body, `<script>alert(`) || strings.Contains(body, `<img src=x`) {
		t.Error("the access page renders labels unescaped")
	}
	collections.grants, collections.grantees = nil, nil
	body := getSource(t, handler, item+"/access", false).Body.String()
	if !strings.Contains(body, "Nobody has access to this collection yet.") || !strings.Contains(body, "Every member and every team of the organization already has access.") {
		t.Error("the access page lacks its empty states")
	}
	for change, want := range map[string]string{"granted": "Access granted.", "revoked": "Access revoked."} {
		if body := getSource(t, handler, item+"/access?changed="+change, false).Body.String(); !strings.Contains(body, want) {
			t.Errorf("changed=%s lacks %q", change, want)
		}
	}
	if body := getSource(t, handler, item+"/access?changed=other", false).Body.String(); strings.Contains(body, "Access granted.") || strings.Contains(body, "Access revoked.") {
		t.Error("an unknown change shows a notice")
	}
}

func TestGrantAndRevokeCollectionAccess(t *testing.T) {
	item := "/o/main/collections/" + httpCollectionID
	collections := newFakeCollectionAccess()
	handler := newCollectionTestHandler(tenantdomain.OrganizationRoleAdmin, collections, nil, nil)
	for path, want := range map[string]string{item + "/access": "granted", item + "/access/revoke": "revoked"} {
		for _, subject := range []string{"member:" + httpUserID, "team:" + httpOtherTeam} {
			rec := postSource(t, handler, path, url.Values{"subject": {subject}})
			if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != item+"/access?changed="+want || collections.subject != subject {
				t.Fatalf("POST %s %s status=%d location=%q subject=%q", path, subject, rec.Code, rec.Header().Get("Location"), collections.subject)
			}
		}
	}
	if scope := collections.scopes[len(collections.scopes)-1]; scope.TenantID() != httpTenantID || scope.OrganizationID() != httpOrganizationID {
		t.Fatalf("scope = %+v", scope)
	}
	if actor := collections.actors[len(collections.actors)-1]; actor.UserID != httpUserID || len(actor.RequestID) != 32 {
		t.Fatalf("actor = %+v", actor)
	}
	// A repeated grant or revocation changes nothing and announces nothing.
	collections.unchanged = true
	for _, path := range []string{item + "/access", item + "/access/revoke"} {
		if rec := postSource(t, handler, path, url.Values{"subject": {"team:" + httpOtherTeam}}); rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != item+"/access" {
			t.Errorf("repeated POST %s status=%d location=%q", path, rec.Code, rec.Header().Get("Location"))
		}
	}
}

func TestCollectionAccessChangesShowRefusals(t *testing.T) {
	item := "/o/main/collections/" + httpCollectionID
	for name, tc := range map[string]struct {
		err    error
		status int
		want   string
	}{
		"subject gone": {collectiondomain.ErrSubjectGone, http.StatusConflict, "This member or team is no longer part of the organization."},
		"deleted":      {collectiondomain.ErrOwnerDeleted, http.StatusConflict, "This organization is being deleted"},
		"unknown":      {collectiondomain.ErrNotFound, http.StatusNotFound, ""},
	} {
		for _, change := range []struct{ path, call string }{{item + "/access", "grant"}, {item + "/access/revoke", "revoke-grant"}} {
			collections := newFakeCollectionAccess()
			collections.errs[change.call] = tc.err
			rec := postSource(t, newCollectionTestHandler(tenantdomain.OrganizationRoleAdmin, collections, nil, nil), change.path, url.Values{"subject": {"team:" + httpGrantTeam}})
			if rec.Code != tc.status || !strings.Contains(rec.Body.String(), tc.want) {
				t.Errorf("%s %s: status=%d", name, change.path, rec.Code)
			}
		}
	}

	collections := newFakeCollectionAccess()
	handler := newCollectionTestHandler(tenantdomain.OrganizationRoleAdmin, collections, nil, nil)
	if rec := postSource(t, handler, item+"/access", url.Values{}); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "Choose a member or a team.") || !strings.Contains(rec.Body.String(), `aria-describedby="collection-access-error"`) {
		t.Errorf("grant without a subject: status=%d", rec.Code)
	}
	if rec := postSource(t, handler, item+"/access/revoke", url.Values{}); rec.Code != http.StatusBadRequest {
		t.Errorf("revoke without a subject: status=%d", rec.Code)
	}
	for _, subject := range []string{"organization:" + httpGrantTeam, "team:legal", "team", ":" + httpGrantTeam} {
		for _, path := range []string{item + "/access", item + "/access/revoke"} {
			if rec := postSource(t, handler, path, url.Values{"subject": {subject}}); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "The submitted values are not valid.") {
				t.Errorf("POST %s with %q: status=%d", path, subject, rec.Code)
			}
		}
	}
	if rec := formRequest(t, handler, item+"/access", "subject=%zz"); rec.Code != http.StatusBadRequest {
		t.Errorf("malformed form: status=%d", rec.Code)
	}
}
