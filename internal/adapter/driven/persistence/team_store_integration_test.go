//go:build integration

package persistence

import (
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	authdomain "github.com/kvitrvn/go-saas/internal/core/auth/domain"
	"github.com/kvitrvn/go-saas/internal/core/tenancy/domain"
)

func TestTeamProvisioningInvariantsAndPublication(t *testing.T) {
	f := newPlatformStoreFixture(t)
	ctx := t.Context()
	provision := journalPool(t, f, "go_saas_provisioner")
	tenancy, teams, users := NewTenancyStore(provision), NewTeamStore(provision), NewUserStore(provision)
	const (
		tenantID   = "91000000-0000-0000-0000-000000000001"
		otherID    = "91000000-0000-0000-0000-000000000002"
		orgID      = "91000000-0000-0000-0000-000000000003"
		secondOrg  = "91000000-0000-0000-0000-000000000004"
		foreignOrg = "91000000-0000-0000-0000-000000000005"
		memberID   = "91000000-0000-0000-0000-000000000006"
		outsider   = "91000000-0000-0000-0000-000000000007"
		teamID     = "91000000-0000-0000-0000-000000000008"
	)
	for _, id := range []string{tenantID, otherID} {
		if _, err := tenancy.EnsureTenant(ctx, journalActor, domain.Tenant{ID: id, Slug: "teams-" + id[len(id)-1:], Name: "Teams", Status: domain.StatusActive}, nil); err != nil {
			t.Fatal(err)
		}
	}
	for _, org := range []domain.Organization{{TenantID: tenantID, ID: orgID, Slug: "main"}, {TenantID: tenantID, ID: secondOrg, Slug: "second"}, {TenantID: otherID, ID: foreignOrg, Slug: "main"}} {
		org.Name, org.Status = "Organization", domain.StatusActive
		if _, err := tenancy.EnsureOrganization(ctx, journalActor, org, nil); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{memberID, outsider} {
		if _, err := users.EnsureUser(ctx, authdomain.ProvisioningActor(journalActor), authdomain.AccountProvisioning{TenantID: tenantID, UserID: id, Email: id + "@example.test", TenantRole: "member", Status: authdomain.AccountActive}, nil); err != nil {
			t.Fatal(err)
		}
	}
	membership := domain.OrganizationMembership{TenantID: tenantID, OrganizationID: orgID, UserID: memberID, Role: domain.OrganizationRoleMember, Status: domain.StatusActive}
	if _, err := tenancy.EnsureOrganizationMembership(ctx, journalActor, membership, nil); err != nil {
		t.Fatal(err)
	}
	published := func(eventType string) int {
		t.Helper()
		var count int
		if err := provision.QueryRow(ctx, `SELECT count(*) FROM change_publication WHERE event_type=$1 AND resource_key->>'team_id'=$2`, eventType, teamID).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}

	team := domain.Team{TenantID: tenantID, OrganizationID: orgID, ID: teamID, Slug: "platform", Name: "Platform", Status: domain.StatusActive}
	created, err := teams.EnsureTeam(ctx, journalActor, team, nil)
	if err != nil || created.UpdatedAt.IsZero() {
		t.Fatalf("create team: %+v %v", created, err)
	}
	if repeated, err := teams.EnsureTeam(ctx, journalActor, team, nil); err != nil || !repeated.UpdatedAt.Equal(created.UpdatedAt) || published("team.created.v1") != 1 || published("team.updated.v1") != 0 {
		t.Fatalf("identical PUT was not a no-op: %+v %v", repeated, err)
	}
	var key, etag string
	if err := provision.QueryRow(ctx, `SELECT resource_key::text, etag FROM change_publication WHERE event_type='team.created.v1'`).Scan(&key, &etag); err != nil {
		t.Fatal(err)
	}
	if key != `{"team_id": "`+teamID+`", "tenant_id": "`+tenantID+`", "organization_id": "`+orgID+`"}` || etag != `W/"u-`+strconv.FormatInt(created.UpdatedAt.UnixMicro(), 10)+`"` {
		t.Fatalf("published team key=%s etag=%s", key, etag)
	}
	team.Name, team.Status = "Platform team", domain.StatusSuspended
	updated, err := teams.EnsureTeam(ctx, journalActor, team, &domain.WriteCondition{UpdatedAtMicros: []int64{created.UpdatedAt.UnixMicro()}})
	if err != nil || updated.Status != domain.StatusSuspended || published("team.updated.v1") != 1 {
		t.Fatalf("update team: %+v %v", updated, err)
	}
	if _, err := teams.EnsureTeam(ctx, journalActor, team, &domain.WriteCondition{UpdatedAtMicros: []int64{created.UpdatedAt.UnixMicro()}}); !errors.Is(err, domain.ErrPreconditionFailed) {
		t.Fatalf("stale condition: %v", err)
	}

	// Slugs are unique per organization; keys never move between scopes.
	for name, tc := range map[string]struct {
		item domain.Team
		want error
	}{
		"duplicate slug":         {domain.Team{TenantID: tenantID, OrganizationID: orgID, ID: "91000000-0000-0000-0000-000000000009", Slug: "platform"}, domain.ErrConflict},
		"other organization key": {domain.Team{TenantID: tenantID, OrganizationID: secondOrg, ID: teamID, Slug: "moved"}, domain.ErrConflict},
		"foreign tenant key":     {domain.Team{TenantID: otherID, OrganizationID: foreignOrg, ID: teamID, Slug: "moved"}, domain.ErrConflict},
		"missing organization":   {domain.Team{TenantID: tenantID, OrganizationID: "91000000-0000-0000-0000-000000000010", ID: "91000000-0000-0000-0000-000000000011", Slug: "orphan"}, domain.ErrNotFound},
		"missing tenant":         {domain.Team{TenantID: "91000000-0000-0000-0000-000000000012", OrganizationID: orgID, ID: "91000000-0000-0000-0000-000000000013", Slug: "orphan"}, domain.ErrNotFound},
	} {
		tc.item.Name, tc.item.Status = "Team", domain.StatusActive
		if _, err := teams.EnsureTeam(ctx, journalActor, tc.item, nil); !errors.Is(err, tc.want) {
			t.Errorf("%s: err=%v, want %v", name, err, tc.want)
		}
	}
	if _, err := teams.EnsureTeam(ctx, journalActor, domain.Team{TenantID: tenantID, OrganizationID: secondOrg, ID: "91000000-0000-0000-0000-000000000014", Slug: "platform", Name: "Same slug", Status: domain.StatusActive}, nil); err != nil {
		t.Fatalf("slug reuse in another organization: %v", err)
	}
	if _, err := teams.ReadTeam(ctx, otherID, orgID, teamID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("cross-tenant read: %v", err)
	}
	if _, err := teams.ListProvisioningTeams(ctx, tenantID, "91000000-0000-0000-0000-000000000010", domain.ReadPage{Limit: 10}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("missing parent list: %v", err)
	}

	// A team membership needs the member's organization membership, whatever
	// its status, and suspending that parent does not rewrite the child.
	link := domain.TeamMembership{TenantID: tenantID, OrganizationID: orgID, TeamID: teamID, UserID: memberID, Status: domain.StatusActive}
	for name, item := range map[string]domain.TeamMembership{
		"no organization membership": {TenantID: tenantID, OrganizationID: orgID, TeamID: teamID, UserID: outsider, Status: domain.StatusActive},
		"team of another org":        {TenantID: tenantID, OrganizationID: secondOrg, TeamID: teamID, UserID: memberID, Status: domain.StatusActive},
		"missing team":               {TenantID: tenantID, OrganizationID: orgID, TeamID: "91000000-0000-0000-0000-000000000015", UserID: memberID, Status: domain.StatusActive},
	} {
		if _, err := teams.EnsureTeamMembership(ctx, journalActor, item, nil); !errors.Is(err, domain.ErrNotFound) {
			t.Errorf("%s: err=%v", name, err)
		}
	}
	membership.Status = domain.StatusSuspended
	if _, err := tenancy.EnsureOrganizationMembership(ctx, journalActor, membership, nil); err != nil {
		t.Fatal(err)
	}
	joined, err := teams.EnsureTeamMembership(ctx, journalActor, link, nil)
	if err != nil || joined.Status != domain.StatusActive || published("team_membership.created.v1") != 1 {
		t.Fatalf("join with suspended organization membership: %+v %v", joined, err)
	}
	page, err := teams.ListProvisioningTeamMemberships(ctx, tenantID, orgID, teamID, domain.ReadPage{Limit: 10})
	if err != nil || len(page) != 1 || page[0].UserID != memberID {
		t.Fatalf("membership list: %+v %v", page, err)
	}
	if err := teams.DeleteTeam(ctx, journalActor, tenantID, orgID, teamID, nil); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("delete non-empty team: %v", err)
	}

	// Removing the organization membership removes the member from its teams
	// with an explicit fact, never a silent cascade.
	if err := tenancy.DeleteMembership(ctx, journalActor, tenantID, orgID, memberID, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := teams.ReadTeamMembership(ctx, tenantID, orgID, teamID, memberID); !errors.Is(err, domain.ErrNotFound) || published("team_membership.deleted.v1") != 1 {
		t.Fatalf("revoked team membership: %v", err)
	}
	if err := teams.DeleteTeam(ctx, journalActor, tenantID, orgID, teamID, nil); err != nil || published("team.deleted.v1") != 1 {
		t.Fatalf("delete empty team: %v", err)
	}
	if err := teams.DeleteTeam(ctx, journalActor, tenantID, orgID, teamID, nil); err != nil {
		t.Fatalf("absent team delete: %v", err)
	}
	if err := teams.DeleteTeam(ctx, journalActor, tenantID, orgID, teamID, &domain.WriteCondition{Any: true}); !errors.Is(err, domain.ErrPreconditionFailed) {
		t.Fatalf("conditional absent delete: %v", err)
	}
	var actors int
	if err := f.owner.QueryRow(`SELECT count(*) FROM tenancy_events WHERE subject_type IN ('team','team_membership') AND (actor_uri<>$1 OR actor_user_id IS NOT NULL)`, journalActor.URI).Scan(&actors); err != nil || actors != 0 {
		t.Fatalf("team facts with a wrong actor: %d %v", actors, err)
	}
}

func TestTeamConsoleFactsAndOrganizationPurge(t *testing.T) {
	f := newPlatformStoreFixture(t)
	ctx := t.Context()
	provision := journalPool(t, f, "go_saas_provisioner")
	app := journalPool(t, f, "go_saas_app")
	worker := journalPool(t, f, "go_saas_webhook")
	owner := journalPool(t, f, "go_saas")
	tenancy, users := NewTenancyStore(provision), NewUserStore(provision)
	console := NewTeamStore(app)
	const (
		tenantID = "92000000-0000-0000-0000-000000000001"
		orgID    = "92000000-0000-0000-0000-000000000002"
		userID   = "92000000-0000-0000-0000-000000000003"
	)
	if _, err := tenancy.EnsureTenant(ctx, journalActor, domain.Tenant{ID: tenantID, Slug: "console-teams", Name: "Console teams", Status: domain.StatusActive}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := tenancy.EnsureOrganization(ctx, journalActor, domain.Organization{TenantID: tenantID, ID: orgID, Slug: "main", Name: "Main", Status: domain.StatusActive}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := users.EnsureUser(ctx, authdomain.ProvisioningActor(journalActor), authdomain.AccountProvisioning{TenantID: tenantID, UserID: userID, Email: "lead@example.test", TenantRole: "member", Status: authdomain.AccountActive}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := tenancy.EnsureOrganizationMembership(ctx, journalActor, domain.OrganizationMembership{TenantID: tenantID, OrganizationID: orgID, UserID: userID, Role: domain.OrganizationRoleAdmin, Status: domain.StatusActive}, nil); err != nil {
		t.Fatal(err)
	}
	actor := domain.Actor{TenantID: tenantID, UserID: userID, RequestID: "fedcba9876543210fedcba9876543210", TenantRole: domain.TenantRoleMember}
	team, err := console.CreateTeam(ctx, actor, domain.Team{TenantID: tenantID, OrganizationID: orgID, Slug: "platform", Name: "Platform", Status: domain.StatusActive})
	if err != nil || team.ID == "" {
		t.Fatalf("console create: %+v %v", team, err)
	}
	if _, err := console.CreateTeam(ctx, actor, domain.Team{TenantID: tenantID, OrganizationID: orgID, Slug: "platform", Name: "Again", Status: domain.StatusActive}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("duplicate console slug: %v", err)
	}
	team.Slug, team.Name, team.Status = "infra", "Infrastructure", domain.StatusSuspended
	saved, err := console.SaveTeam(ctx, actor, team)
	if err != nil {
		t.Fatal(err)
	}
	if resolved, err := console.ResolveTeam(ctx, tenantID, orgID, "infra"); err != nil || resolved.ID != team.ID || resolved.Status != domain.StatusSuspended {
		t.Fatalf("resolve renamed team: %+v %v", resolved, err)
	}
	if again, err := console.SaveTeam(ctx, actor, saved); err != nil || !again.UpdatedAt.Equal(saved.UpdatedAt) {
		t.Fatalf("console no-op changed the version: %v", err)
	}
	var facts, versions int
	if err := owner.QueryRow(ctx, `SELECT count(*), count(DISTINCT resource_etag) FROM tenancy_events WHERE tenant_id=$1 AND action IN ('team.updated','team.status_changed') AND actor_user_id=$2`, tenantID, userID).Scan(&facts, &versions); err != nil {
		t.Fatal(err)
	}
	if facts != 2 || versions != 1 {
		t.Fatalf("rename and suspension facts=%d versions=%d", facts, versions)
	}
	candidates, err := console.ListTeamCandidates(ctx, tenantID, orgID, team.ID)
	if err != nil || len(candidates) != 1 || candidates[0].UserID != userID || candidates[0].Email != "lead@example.test" {
		t.Fatalf("team candidates: %+v %v", candidates, err)
	}
	if _, err := console.SetTeamMembership(ctx, actor, domain.TeamMembership{TenantID: tenantID, OrganizationID: orgID, TeamID: team.ID, UserID: userID, Status: domain.StatusActive}); err != nil {
		t.Fatal(err)
	}
	if _, err := console.SetTeamMembership(ctx, actor, domain.TeamMembership{TenantID: tenantID, OrganizationID: orgID, TeamID: team.ID, UserID: userID, Status: domain.StatusSuspended}); err != nil {
		t.Fatal(err)
	}
	if candidates, err := console.ListTeamCandidates(ctx, tenantID, orgID, team.ID); err != nil || len(candidates) != 0 {
		t.Fatalf("member already in the team is still a candidate: %+v %v", candidates, err)
	}
	members, err := console.ListTeamMembers(ctx, tenantID, orgID, team.ID)
	if err != nil || len(members) != 1 || members[0].Email != "lead@example.test" || members[0].Status != domain.StatusSuspended {
		t.Fatalf("team members: %+v %v", members, err)
	}
	var grants int
	if err := provision.QueryRow(ctx, `SELECT count(*) FROM change_publication WHERE event_type IN ('team_membership.granted.v1','team_membership.status_changed.v1') AND resource_key->>'member_id'=$1`, userID).Scan(&grants); err != nil || grants != 2 {
		t.Fatalf("console membership facts=%d %v", grants, err)
	}
	if err := console.RemoveTeam(ctx, actor, tenantID, orgID, team.ID); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("remove non-empty team: %v", err)
	}

	// A pending organization deletion freezes its teams; purge removes them and
	// their published history with the organization.
	life := NewLifecycleStore(provision)
	deletion, err := life.ScheduleDeletion(ctx, journalActor, "organization", tenantID, orgID, nil, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := console.SetTeamMembership(ctx, actor, domain.TeamMembership{TenantID: tenantID, OrganizationID: orgID, TeamID: team.ID, UserID: userID, Status: domain.StatusActive}); !errors.Is(err, domain.ErrDeleted) {
		t.Fatalf("frozen team membership write: %v", err)
	}
	if _, err := NewTeamStore(provision).EnsureTeam(ctx, journalActor, domain.Team{TenantID: tenantID, OrganizationID: orgID, ID: team.ID, Slug: "infra", Name: "Changed", Status: domain.StatusActive}, nil); !errors.Is(err, domain.ErrDeleted) {
		t.Fatalf("frozen team write: %v", err)
	}
	if _, err := life.ConfirmExport(ctx, journalActor, "organization", tenantID, orgID, &domain.WriteCondition{UpdatedAtMicros: []int64{deletion.DeletedAt.UnixMicro()}}, strings.Repeat("c", 64)); err != nil {
		t.Fatal(err)
	}
	if _, err := owner.Exec(ctx, `UPDATE resource_deletions SET deleted_at=clock_timestamp()-interval '2 hours',purge_after=clock_timestamp()-interval '1 hour' WHERE resource_id=$1`, orgID); err != nil {
		t.Fatal(err)
	}
	if count, err := NewLifecycleStore(worker).PurgeDue(ctx); err != nil || count != 1 {
		t.Fatalf("organization purge=%d %v", count, err)
	}
	var remaining int
	if err := owner.QueryRow(ctx, `SELECT (SELECT count(*) FROM teams) + (SELECT count(*) FROM team_memberships) + (SELECT count(*) FROM change_publication WHERE resource_type IN ('team','team_membership')) + (SELECT count(*) FROM tenancy_events WHERE subject_type IN ('team','team_membership'))`).Scan(&remaining); err != nil || remaining != 0 {
		t.Fatalf("team rows survived the purge: %d %v", remaining, err)
	}
}
