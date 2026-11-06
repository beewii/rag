package provisioning

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/kvitrvn/go-saas/internal/core/tenancy/domain"
	"github.com/kvitrvn/go-saas/internal/core/tenancy/service"
)

const provisionTeam = "00000000-0000-0000-0000-000000000104"

// fakeTeamStore stands in for PostgreSQL behind the real Teams service.
type fakeTeamStore struct {
	team       domain.Team
	membership domain.TeamMembership
	actor      domain.ProvisioningActor
	condition  *domain.WriteCondition
	deleted    []string
	err        error
}

var teamVersion = time.UnixMicro(1790812800123456)

func (f *fakeTeamStore) EnsureTeam(_ context.Context, actor domain.ProvisioningActor, item domain.Team, condition *domain.WriteCondition) (domain.Team, error) {
	f.actor, f.condition, item.UpdatedAt = actor, condition, teamVersion
	f.team = item
	return item, f.err
}
func (f *fakeTeamStore) EnsureTeamMembership(_ context.Context, actor domain.ProvisioningActor, item domain.TeamMembership, condition *domain.WriteCondition) (domain.TeamMembership, error) {
	f.actor, f.condition, item.UpdatedAt = actor, condition, teamVersion
	f.membership = item
	return item, f.err
}
func (f *fakeTeamStore) DeleteTeam(_ context.Context, actor domain.ProvisioningActor, _, _, team string, condition *domain.WriteCondition) error {
	f.actor, f.condition = actor, condition
	f.deleted = append(f.deleted, "team:"+team)
	return f.err
}
func (f *fakeTeamStore) DeleteTeamMembership(_ context.Context, actor domain.ProvisioningActor, _, _, team, member string, condition *domain.WriteCondition) error {
	f.actor, f.condition = actor, condition
	f.deleted = append(f.deleted, "team_membership:"+team+":"+member)
	return f.err
}
func (f *fakeTeamStore) ReadTeam(context.Context, string, string, string) (domain.Team, error) {
	return f.team, f.err
}
func (f *fakeTeamStore) ListProvisioningTeams(context.Context, string, string, domain.ReadPage) ([]domain.Team, error) {
	return []domain.Team{f.team}, f.err
}
func (f *fakeTeamStore) ReadTeamMembership(context.Context, string, string, string, string) (domain.TeamMembership, error) {
	return f.membership, f.err
}
func (f *fakeTeamStore) ListProvisioningTeamMemberships(context.Context, string, string, string, domain.ReadPage) ([]domain.TeamMembership, error) {
	return []domain.TeamMembership{f.membership}, f.err
}
func (f *fakeTeamStore) ListOrganizationTeams(context.Context, string, string) ([]domain.Team, error) {
	return nil, nil
}
func (f *fakeTeamStore) ResolveTeam(context.Context, string, string, string) (domain.Team, error) {
	return f.team, f.err
}
func (f *fakeTeamStore) ListTeamMembers(context.Context, string, string, string) ([]domain.TeamMember, error) {
	return nil, nil
}
func (f *fakeTeamStore) ListTeamCandidates(context.Context, string, string, string) ([]domain.OrganizationMember, error) {
	return nil, nil
}
func (f *fakeTeamStore) CreateTeam(context.Context, domain.Actor, domain.Team) (domain.Team, error) {
	return f.team, f.err
}
func (f *fakeTeamStore) SaveTeam(context.Context, domain.Actor, domain.Team) (domain.Team, error) {
	return f.team, f.err
}
func (f *fakeTeamStore) RemoveTeam(context.Context, domain.Actor, string, string, string) error {
	return f.err
}
func (f *fakeTeamStore) SetTeamMembership(context.Context, domain.Actor, domain.TeamMembership) (domain.TeamMembership, error) {
	return f.membership, f.err
}
func (f *fakeTeamStore) RemoveTeamMembership(context.Context, domain.Actor, string, string, string, string) error {
	return f.err
}

func teamHandler(store *fakeTeamStore, ownership map[string]string) http.Handler {
	return NewHandler(Options{Teams: service.NewTeams(store), Ownership: ownership, CursorKey: bytes.Repeat([]byte{1}, 32), AllowedClientURIs: []string{allowedURI}})
}

func TestTeamWritesNormalizeAndReturnTheRepresentation(t *testing.T) {
	store := &fakeTeamStore{}
	h := teamHandler(store, nil)
	team := "/v1/tenants/" + provisionTenant + "/organizations/" + provisionOrganization + "/teams/" + provisionTeam
	res := authorizedRequest(t, h, "PUT", team, `{"slug":" PLATFORM ","name":" Platform team ","status":" active "}`, "application/json", allowedURI)
	if res.Code != 200 || res.Header().Get("ETag") != `W/"u-1790812800123456"` || strings.TrimSpace(res.Body.String()) != `{"slug":"platform","name":"Platform team","status":"active"}` {
		t.Fatalf("team PUT: %d %s %q", res.Code, res.Header().Get("ETag"), res.Body.String())
	}
	if store.actor.URI != allowedURI || store.team.ID != provisionTeam || store.team.OrganizationID != provisionOrganization {
		t.Fatalf("team write lost its key or actor: %+v %+v", store.actor, store.team)
	}
	membership := team + "/members/" + provisionMember
	res = authorizedRequest(t, h, "PUT", membership, `{"status":"suspended"}`, "application/json", allowedURI)
	if res.Code != 200 || strings.TrimSpace(res.Body.String()) != `{"status":"suspended"}` || store.membership.UserID != provisionMember || store.membership.TeamID != provisionTeam {
		t.Fatalf("team membership PUT: %d %s %+v", res.Code, res.Body.String(), store.membership)
	}
	for _, tc := range []struct{ path, body, code string }{
		{membership, `{"status":"active","role":"member"}`, "invalid_json"},
		{membership, `{"status":"ACTIVE"}`, "invalid_representation"},
		{team, `{"slug":"platform","name":"Platform","status":"active","unknown":1}`, "invalid_json"},
		{team, `{"slug":"bad slug","name":"Platform","status":"active"}`, "invalid_representation"},
		{strings.TrimSuffix(team, provisionTeam) + "ABCDEFAB-1234-1234-1234-ABCDEFABCDEF", `{"slug":"platform","name":"Platform","status":"active"}`, "invalid_representation"},
	} {
		res := authorizedRequest(t, h, "PUT", tc.path, tc.body, "application/json", allowedURI)
		var body struct{ Error struct{ Code string } }
		_ = json.Unmarshal(res.Body.Bytes(), &body)
		if body.Error.Code != tc.code {
			t.Fatalf("%s %s: got %d %s, want %s", tc.path, tc.body, res.Code, body.Error.Code, tc.code)
		}
	}
}

func TestTeamErrorsMapToContractCodes(t *testing.T) {
	team := "/v1/tenants/" + provisionTenant + "/organizations/" + provisionOrganization + "/teams/" + provisionTeam
	for _, tc := range []struct {
		err    error
		status int
		code   string
	}{
		{domain.ErrNotFound, 404, "parent_not_found"},
		{domain.ErrConflict, 409, "conflict"},
		{domain.ErrPreconditionFailed, 412, "precondition_failed"},
		{domain.ErrDeleted, 410, "resource_deleted"},
	} {
		store := &fakeTeamStore{err: tc.err}
		for _, path := range []string{team, team + "/members/" + provisionMember} {
			body := `{"status":"active"}`
			if path == team {
				body = `{"slug":"platform","name":"Platform","status":"active"}`
			}
			res := authorizedRequest(t, teamHandler(store, nil), "PUT", path, body, "application/json", allowedURI)
			if res.Code != tc.status || !strings.Contains(res.Body.String(), `"`+tc.code+`"`) {
				t.Fatalf("%s %v: %d %s", path, tc.err, res.Code, res.Body.String())
			}
		}
	}
}

func TestTeamReadsAndLists(t *testing.T) {
	store := &fakeTeamStore{
		team:       domain.Team{TenantID: provisionTenant, OrganizationID: provisionOrganization, ID: provisionTeam, Slug: "platform", Name: "Platform", Status: domain.StatusActive, UpdatedAt: teamVersion},
		membership: domain.TeamMembership{TenantID: provisionTenant, OrganizationID: provisionOrganization, TeamID: provisionTeam, UserID: provisionMember, Status: domain.StatusActive, UpdatedAt: teamVersion},
	}
	h := teamHandler(store, nil)
	collection := "/v1/tenants/" + provisionTenant + "/organizations/" + provisionOrganization + "/teams"
	res := authorizedRequest(t, h, "GET", collection, "", "", allowedURI)
	want := `{"items":[{"key":{"organization_id":"` + provisionOrganization + `","team_id":"` + provisionTeam + `","tenant_id":"` + provisionTenant + `"},"representation":{"slug":"platform","name":"Platform","status":"active"},"etag":"W/\"u-1790812800123456\""}],"next_cursor":null}`
	if res.Code != 200 || strings.TrimSpace(res.Body.String()) != want {
		t.Fatalf("team list: %d %s", res.Code, res.Body.String())
	}
	res = authorizedRequest(t, h, "GET", collection+"/"+provisionTeam+"/members", "", "", allowedURI)
	if res.Code != 200 || !strings.Contains(res.Body.String(), `"member_id":"`+provisionMember+`"`) || !strings.Contains(res.Body.String(), `"representation":{"status":"active"}`) {
		t.Fatalf("team membership list: %d %s", res.Code, res.Body.String())
	}
	store.err = domain.ErrNotFound
	if res := authorizedRequest(t, h, "GET", collection+"/"+provisionTeam, "", "", allowedURI); res.Code != 404 || !strings.Contains(res.Body.String(), `"not_found"`) {
		t.Fatalf("missing team read: %d %s", res.Code, res.Body.String())
	}
}

func TestTeamDeletionExtension(t *testing.T) {
	store := &fakeTeamStore{}
	h := teamHandler(store, nil)
	team := "/v1/tenants/" + provisionTenant + "/organizations/" + provisionOrganization + "/teams/" + provisionTeam
	for _, path := range []string{team + "/members/" + provisionMember, team} {
		if res := authorizedRequest(t, h, "DELETE", path, "", "", allowedURI); res.Code != 204 || res.Body.Len() != 0 {
			t.Fatalf("delete %s: %d", path, res.Code)
		}
	}
	if strings.Join(store.deleted, ",") != "team_membership:"+provisionTeam+":"+provisionMember+",team:"+provisionTeam || store.actor.URI != allowedURI {
		t.Fatalf("deletions: %v %+v", store.deleted, store.actor)
	}
	if res := authorizedRequest(t, h, "DELETE", team, "{}", "", allowedURI); res.Code != 400 {
		t.Fatalf("delete with body: %d", res.Code)
	}
	store.err = domain.ErrConflict
	if res := authorizedRequest(t, h, "DELETE", team, "", "", allowedURI); res.Code != 409 || !strings.Contains(res.Body.String(), `"conflict"`) {
		t.Fatalf("non-empty team delete: %d %s", res.Code, res.Body.String())
	}
}

func TestTeamOwnershipRefusesProvisioningWrites(t *testing.T) {
	store := &fakeTeamStore{}
	h := teamHandler(store, map[string]string{"team": "local", "team_membership": "local"})
	team := "/v1/tenants/" + provisionTenant + "/organizations/" + provisionOrganization + "/teams/" + provisionTeam
	for _, tc := range []struct{ method, path, body string }{
		{"PUT", team, `{"slug":"platform","name":"Platform","status":"active"}`},
		{"PUT", team + "/members/" + provisionMember, `{"status":"active"}`},
		{"DELETE", team, ""},
		{"DELETE", team + "/members/" + provisionMember, ""},
	} {
		res := authorizedRequest(t, h, tc.method, tc.path, tc.body, "application/json", allowedURI)
		if res.Code != 409 || !strings.Contains(res.Body.String(), "resource_owned_locally") {
			t.Fatalf("%s %s: %d %s", tc.method, tc.path, res.Code, res.Body.String())
		}
	}
	if store.team.ID != "" || len(store.deleted) != 0 {
		t.Fatal("locally owned team reached the store")
	}
	if res := authorizedRequest(t, h, "GET", team, "", "", allowedURI); res.Code != 200 {
		t.Fatalf("locally owned team read: %d", res.Code)
	}
}

func TestManifestAdvertisesTeamFamilies(t *testing.T) {
	res := authorizedRequest(t, teamHandler(&fakeTeamStore{}, nil), "GET", "/v1/manifest?profile=go-saas-v1", "", "", allowedURI)
	var manifest fullManifest
	if res.Code != 200 || json.Unmarshal(res.Body.Bytes(), &manifest) != nil {
		t.Fatalf("manifest: %d %s", res.Code, res.Body.String())
	}
	found := map[string]ResourceDescriptor{}
	for _, resource := range manifest.Resources {
		found[resource.Type] = resource
	}
	if found["team"].UnitPath != teamUnitPath || strings.Join(found["team"].Keys, ",") != "tenant_id,organization_id,team_id" ||
		strings.Join(found["team_membership"].Keys, ",") != "tenant_id,organization_id,team_id,member_id" {
		t.Fatalf("team descriptors: %+v", found)
	}
	events := strings.Join(manifest.EventTypes, ",")
	for _, event := range []string{"team.created.v1", "team.status_changed.v1", "team.deleted.v1", "team_membership.granted.v1", "team_membership.deleted.v1"} {
		if !strings.Contains(events, event) {
			t.Fatalf("missing %s in %s", event, events)
		}
	}
	if _, err := NewResource(ResourceDescriptor{Type: "team", UnitPath: "/v1/tenants/{tenantID}/things/{thingID}", CollectionPath: "/v1/tenants/{tenantID}/things", Keys: []string{"tenant_id", "thing_id"}, Ownership: "local", EventTypes: []string{"team.created.v1"}}, ResourceOperations[struct{}, struct{}]{}); err == nil {
		t.Fatal("product resource reused the team type")
	}
}
