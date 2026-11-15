//go:build integration

package persistence

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/golang-migrate/migrate/v4"
	"github.com/jackc/pgx/v5"

	authdomain "github.com/beewii/rag/internal/core/auth/domain"
	collections "github.com/beewii/rag/internal/core/collections/domain"
	tenancy "github.com/beewii/rag/internal/core/tenancy/domain"
)

const (
	grantReader  = "93000000-0000-4000-8000-0000000000c1"
	grantOther   = "93000000-0000-4000-8000-0000000000c2"
	grantTeam    = "93000000-0000-4000-8000-0000000000d1"
	grantSibling = "93000000-0000-4000-8000-0000000000d2"
)

// accessFixture adds two members of A1, the reader and another member, a
// team of A1 holding the reader, and a team of A2, to the collection fixture.
type accessFixture struct {
	*collectionFixture
	tenancy *TenancyStore
	users   *UserStore
	teams   *TeamStore
}

func eachAccessCluster(t *testing.T, test func(t *testing.T, f *accessFixture)) {
	eachCollectionCluster(t, func(t *testing.T, base *collectionFixture) {
		f := &accessFixture{collectionFixture: base, tenancy: NewTenancyStore(base.provision), users: NewUserStore(base.provision), teams: NewTeamStore(base.provision)}
		for _, user := range []string{grantReader, grantOther} {
			f.account(t, user, authdomain.AccountActive)
			f.membership(t, sourceOrgA1, user, tenancy.StatusActive)
		}
		f.membership(t, sourceOrgA2, grantReader, tenancy.StatusActive)
		f.team(t, sourceOrgA1, grantTeam, tenancy.StatusActive)
		f.team(t, sourceOrgA2, grantSibling, tenancy.StatusActive)
		f.teamMember(t, sourceOrgA1, grantTeam, grantReader, tenancy.StatusActive)
		test(t, f)
	})
}

func (f *accessFixture) account(t *testing.T, user string, status authdomain.AccountStatus) {
	t.Helper()
	if _, err := f.users.EnsureUser(t.Context(), authdomain.ProvisioningActor(journalActor), authdomain.AccountProvisioning{TenantID: sourceTenantA, UserID: user, Email: user + "@example.test", TenantRole: "member", Status: status}, nil); err != nil {
		t.Fatal(err)
	}
}

func (f *accessFixture) membership(t *testing.T, organization, user string, status tenancy.Status) {
	t.Helper()
	if _, err := f.tenancy.EnsureOrganizationMembership(t.Context(), journalActor, tenancy.OrganizationMembership{TenantID: sourceTenantA, OrganizationID: organization, UserID: user, Role: tenancy.OrganizationRoleMember, Status: status}, nil); err != nil {
		t.Fatal(err)
	}
}

func (f *accessFixture) team(t *testing.T, organization, team string, status tenancy.Status) {
	t.Helper()
	if _, err := f.teams.EnsureTeam(t.Context(), journalActor, tenancy.Team{TenantID: sourceTenantA, OrganizationID: organization, ID: team, Slug: "team-" + team[len(team)-2:], Name: "Team " + team[len(team)-2:], Status: status}, nil); err != nil {
		t.Fatal(err)
	}
}

func (f *accessFixture) teamMember(t *testing.T, organization, team, user string, status tenancy.Status) {
	t.Helper()
	if _, err := f.teams.EnsureTeamMembership(t.Context(), journalActor, tenancy.TeamMembership{TenantID: sourceTenantA, OrganizationID: organization, TeamID: team, UserID: user, Status: status}, nil); err != nil {
		t.Fatal(err)
	}
}

func (f *accessFixture) grant(t *testing.T, collectionID string, kind collections.SubjectKind, subject string) {
	t.Helper()
	if _, err := f.collections.Grant(t.Context(), f.a1, f.actorA, collectionID, kind, subject); err != nil {
		t.Fatal(err)
	}
}

func (f *accessFixture) readable(t *testing.T, scope collections.Scope, account string) []string {
	t.Helper()
	ids, err := f.collections.ReadableCollections(t.Context(), scope, account)
	if err != nil {
		t.Fatal(err)
	}
	return ids
}

func (f *accessFixture) entries(t *testing.T, account, collectionID string) []string {
	t.Helper()
	ids, err := f.collections.ReadableEntries(t.Context(), f.a1, account, collectionID, 100)
	if err != nil {
		t.Fatal(err)
	}
	return ids
}

func (f *collectionFixture) grantFacts(t *testing.T, tenant, action string) int {
	t.Helper()
	var count int
	asTenant(t, f.owner, tenant, func(tx pgx.Tx) error {
		return tx.QueryRow(context.Background(), `SELECT count(*) FROM tenancy_events WHERE tenant_id=$1 AND subject_type='collection_grant' AND action=$2`, tenant, action).Scan(&count)
	})
	return count
}

func (f *collectionFixture) countGrants(t *testing.T, tenant string) int {
	t.Helper()
	var count int
	asTenant(t, f.owner, tenant, func(tx pgx.Tx) error {
		return tx.QueryRow(context.Background(), `SELECT count(*) FROM collection_grants WHERE tenant_id=$1`, tenant).Scan(&count)
	})
	return count
}

func TestCollectionGrantsStayInTheirOrganization(t *testing.T) {
	eachAccessCluster(t, func(t *testing.T, f *accessFixture) {
		ctx := t.Context()
		contracts := f.collection(t, f.a1, f.actorA, "Contracts")
		if given, err := f.collections.Grant(ctx, f.a1, f.actorA, contracts.ID, collections.SubjectMember, grantReader); err != nil || !given {
			t.Fatalf("grant = %v, %v", given, err)
		}
		if given, err := f.collections.Grant(ctx, f.a1, f.actorA, contracts.ID, collections.SubjectMember, grantReader); err != nil || given {
			t.Fatalf("repeated grant = %v, %v", given, err)
		}
		f.grant(t, contracts.ID, collections.SubjectTeam, grantTeam)
		if facts := f.grantFacts(t, sourceTenantA, collections.EventGrantGiven); facts != 2 {
			t.Fatalf("given facts = %d, want one per new grant", facts)
		}
		grants, err := f.collections.Grants(ctx, f.a1, contracts.ID)
		if err != nil || len(grants) != 2 || grants[0].Grantee.Kind != collections.SubjectMember || grants[0].Grantee.Label != grantReader+"@example.test" || grants[1].Grantee.ID != grantTeam {
			t.Fatalf("grants = %+v, %v", grants, err)
		}
		grantees, err := f.collections.Grantees(ctx, f.a1, contracts.ID)
		if err != nil || len(grantees) != 1 || grantees[0].ID != grantOther {
			t.Fatalf("grantees = %+v, %v, want the other member only", grantees, err)
		}

		// A team or a member of another organization is no subject of A1.
		if _, err := f.collections.Grant(ctx, f.a1, f.actorA, contracts.ID, collections.SubjectTeam, grantSibling); !errors.Is(err, collections.ErrSubjectGone) {
			t.Fatalf("grant to a team of A2 = %v", err)
		}
		if _, err := f.collections.Grant(ctx, f.a1, f.actorA, contracts.ID, collections.SubjectMember, sourceUserB); !errors.Is(err, collections.ErrSubjectGone) {
			t.Fatalf("grant to a member of another tenant = %v", err)
		}
		// The composite keys refuse the same grants written directly.
		for _, statement := range []string{
			`INSERT INTO collection_grants (tenant_id, organization_id, collection_id, team_id) VALUES ($1, $2, $3, '` + grantSibling + `')`,
			`INSERT INTO collection_grants (tenant_id, organization_id, collection_id, user_id, team_id) VALUES ($1, $2, $3, '` + grantOther + `', '` + grantTeam + `')`,
			`INSERT INTO collection_grants (tenant_id, organization_id, collection_id) VALUES ($1, $2, $3)`,
		} {
			if err := f.appExec(t, sourceTenantA, statement, sourceTenantA, sourceOrgA1, contracts.ID); err == nil {
				t.Errorf("%s was accepted", statement)
			}
		}
		if err := f.appExec(t, sourceTenantA, `INSERT INTO collection_grants (tenant_id, organization_id, collection_id, user_id) VALUES ($1, $2, $3, $4)`,
			sourceTenantA, sourceOrgA2, contracts.ID, grantReader); !pgCode(err, "23503") {
			t.Fatalf("a grant in another organization than its collection = %v", err)
		}

		// Another organization or tenant reads and changes nothing.
		for name, scope := range map[string]collections.Scope{"a sibling organization": f.a2, "another tenant": f.b1} {
			if _, err := f.collections.Grants(ctx, scope, contracts.ID); !errors.Is(err, collections.ErrNotFound) {
				t.Errorf("%s lists the grants: %v", name, err)
			}
			if _, err := f.collections.Revoke(ctx, scope, f.actorA, contracts.ID, collections.SubjectMember, grantReader); !errors.Is(err, collections.ErrNotFound) && !errors.Is(err, collections.ErrOwnerDeleted) {
				t.Errorf("%s revokes: %v", name, err)
			}
		}
		if revoked, err := f.collections.Revoke(ctx, f.a1, f.actorA, contracts.ID, collections.SubjectMember, grantReader); err != nil || !revoked {
			t.Fatalf("revoke = %v, %v", revoked, err)
		}
		if revoked, err := f.collections.Revoke(ctx, f.a1, f.actorA, contracts.ID, collections.SubjectMember, grantReader); err != nil || revoked {
			t.Fatalf("repeated revoke = %v, %v", revoked, err)
		}
		if facts := f.grantFacts(t, sourceTenantA, collections.EventGrantRevoked); facts != 1 {
			t.Fatalf("revoked facts = %d", facts)
		}
	})
}

func TestEffectiveAccessFollowsGrantsAndEveryLinkOfTheirPath(t *testing.T) {
	eachAccessCluster(t, func(t *testing.T, f *accessFixture) {
		ctx := t.Context()
		archives := f.source(t, f.sourceFixture.a1, f.sourceFixture.actorA, "Archives")
		entries := f.record(t, f.sourceFixture.a1, archives.ID, catalogRun1, catalogEntry("a.pdf"), catalogEntry("b.pdf"), catalogEntry("c.pdf"))
		direct := f.collection(t, f.a1, f.actorA, "Direct")
		team := f.collection(t, f.a1, f.actorA, "Team")
		closed := f.collection(t, f.a1, f.actorA, "Closed")
		// a.pdf is in two collections, b.pdf in the team one, c.pdf in none
		// readable.
		for collection, ids := range map[string][]string{direct.ID: {entries[0].ID}, team.ID: {entries[0].ID, entries[1].ID}, closed.ID: {entries[2].ID}} {
			if _, err := f.collections.AddDocuments(ctx, f.a1, f.actorA, collection, ids); err != nil {
				t.Fatal(err)
			}
		}
		want := func(name string, collectionIDs ...string) {
			t.Helper()
			slices.Sort(collectionIDs)
			if got := f.readable(t, f.a1, grantReader); !slices.Equal(got, collectionIDs) {
				t.Fatalf("%s: readable = %v, want %v", name, got, collectionIDs)
			}
		}

		want("no grant")
		if got := f.entries(t, grantReader, ""); len(got) != 0 {
			t.Fatalf("no grant reads %v", got)
		}
		f.grant(t, direct.ID, collections.SubjectMember, grantReader)
		f.grant(t, team.ID, collections.SubjectTeam, grantTeam)
		f.grant(t, direct.ID, collections.SubjectTeam, grantTeam)
		want("direct and team grants", direct.ID, team.ID)
		if got := f.entries(t, grantReader, ""); len(got) != 2 || !slices.Contains(got, entries[0].ID) || !slices.Contains(got, entries[1].ID) {
			t.Fatalf("entries = %v, want a.pdf once and b.pdf", got)
		}
		if got := f.entries(t, grantReader, direct.ID); len(got) != 1 || got[0] != entries[0].ID {
			t.Fatalf("entries of one collection = %v", got)
		}
		// An unreadable collection named reads nothing, not the rest.
		if got := f.entries(t, grantReader, closed.ID); len(got) != 0 {
			t.Fatalf("entries of an unreadable collection = %v", got)
		}

		// Grants add up: revoking the direct one leaves the team path.
		if _, err := f.collections.Revoke(ctx, f.a1, f.actorA, direct.ID, collections.SubjectMember, grantReader); err != nil {
			t.Fatal(err)
		}
		want("one path revoked", direct.ID, team.ID)
		if _, err := f.collections.Revoke(ctx, f.a1, f.actorA, direct.ID, collections.SubjectTeam, grantTeam); err != nil {
			t.Fatal(err)
		}
		want("both paths revoked", team.ID)

		// The other member and an administrator without a grant read nothing.
		if other, admin := f.readable(t, f.a1, grantOther), f.readable(t, f.a1, sourceUserA); len(other) != 0 || len(admin) != 0 {
			t.Fatalf("other member reads %v, administrator reads %v", other, admin)
		}
		// The reader is a member of A2 too, where nothing is granted.
		if got := f.readable(t, f.a2, grantReader); len(got) != 0 {
			t.Fatalf("A2 reads %v", got)
		}
		if got := f.readable(t, collectionScope(t, sourceTenantB, sourceOrgA1), grantReader); len(got) != 0 {
			t.Fatalf("another tenant naming A1 reads %v", got)
		}

		// Each suspension closes the team path on the next call, and its end
		// opens it again: the grant is kept.
		for name, toggle := range map[string]func(status tenancy.Status){
			"team":            func(status tenancy.Status) { f.team(t, sourceOrgA1, grantTeam, status) },
			"team membership": func(status tenancy.Status) { f.teamMember(t, sourceOrgA1, grantTeam, grantReader, status) },
			"membership":      func(status tenancy.Status) { f.membership(t, sourceOrgA1, grantReader, status) },
			"account": func(status tenancy.Status) {
				account := authdomain.AccountActive
				if status == tenancy.StatusSuspended {
					account = authdomain.AccountSuspended
				}
				f.account(t, grantReader, account)
			},
			"organization": func(status tenancy.Status) {
				if _, err := f.tenancy.EnsureOrganization(ctx, journalActor, tenancy.Organization{TenantID: sourceTenantA, ID: sourceOrgA1, Slug: "org-a1", Name: "Organization", Status: status}, nil); err != nil {
					t.Fatal(err)
				}
			},
		} {
			toggle(tenancy.StatusSuspended)
			if got := f.readable(t, f.a1, grantReader); len(got) != 0 {
				t.Errorf("a suspended %s reads %v", name, got)
			}
			toggle(tenancy.StatusActive)
			want("after the suspension of the "+name, team.ID)
		}
		if f.countGrants(t, sourceTenantA) != 1 {
			t.Fatal("a suspension removed grants")
		}
	})
}

func TestCollectionGrantsLeaveWithTheirSubjectOrCollection(t *testing.T) {
	eachAccessCluster(t, func(t *testing.T, f *accessFixture) {
		ctx := t.Context()
		contracts := f.collection(t, f.a1, f.actorA, "Contracts")
		board := f.collection(t, f.a1, f.actorA, "Board")
		for _, item := range []string{contracts.ID, board.ID} {
			f.grant(t, item, collections.SubjectMember, grantReader)
			f.grant(t, item, collections.SubjectMember, grantOther)
			f.grant(t, item, collections.SubjectTeam, grantTeam)
		}

		// Removing a collection removes its grants.
		if err := f.collections.Delete(ctx, f.a1, f.actorA, board.ID); err != nil {
			t.Fatal(err)
		}
		if f.countGrants(t, sourceTenantA) != 3 || f.grantFacts(t, sourceTenantA, collections.EventGrantRevoked) != 3 {
			t.Fatalf("grants=%d after the removal of a collection", f.countGrants(t, sourceTenantA))
		}

		// A team with members cannot be removed, and keeps its grants; once
		// empty, its removal takes them.
		if err := f.teams.DeleteTeam(ctx, journalActor, sourceTenantA, sourceOrgA1, grantTeam, nil); err == nil {
			t.Fatal("a team with members was removed")
		}
		if f.countGrants(t, sourceTenantA) != 3 {
			t.Fatal("a refused team removal took grants")
		}
		if err := f.teams.DeleteTeamMembership(ctx, journalActor, sourceTenantA, sourceOrgA1, grantTeam, grantReader, nil); err != nil {
			t.Fatal(err)
		}
		if err := f.teams.DeleteTeam(ctx, journalActor, sourceTenantA, sourceOrgA1, grantTeam, nil); err != nil {
			t.Fatal(err)
		}
		// Removing a membership removes the grants of its account.
		if err := f.tenancy.DeleteMembership(ctx, journalActor, sourceTenantA, sourceOrgA1, grantOther, nil); err != nil {
			t.Fatal(err)
		}
		grants, err := f.collections.Grants(ctx, f.a1, contracts.ID)
		if err != nil || len(grants) != 1 || grants[0].Grantee.ID != grantReader {
			t.Fatalf("grants = %+v, %v, want the reader only", grants, err)
		}
		var provisioned int
		asTenant(t, f.owner, sourceTenantA, func(tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT count(*) FROM tenancy_events WHERE tenant_id=$1 AND subject_type='collection_grant' AND action=$2 AND actor_uri=$3`,
				sourceTenantA, collections.EventGrantRevoked, journalActor.URI).Scan(&provisioned)
		})
		if provisioned != 2 {
			t.Fatalf("provisioning revoked %d grants with its actor, want 2", provisioned)
		}

		// Recreating the subjects restores no access.
		f.team(t, sourceOrgA1, grantTeam, tenancy.StatusActive)
		f.membership(t, sourceOrgA1, grantOther, tenancy.StatusActive)
		if got := f.readable(t, f.a1, grantOther); len(got) != 0 {
			t.Fatalf("a recreated membership reads %v", got)
		}
		if grants, _ := f.collections.Grants(ctx, f.a1, contracts.ID); len(grants) != 1 {
			t.Fatalf("recreated subjects got their grants back: %+v", grants)
		}
	})
}

func TestCollectionGrantWritesAreRefusedForADeletedOwner(t *testing.T) {
	eachAccessCluster(t, func(t *testing.T, f *accessFixture) {
		ctx := t.Context()
		contracts := f.collection(t, f.a1, f.actorA, "Contracts")
		f.grant(t, contracts.ID, collections.SubjectMember, grantReader)
		if _, err := NewLifecycleStore(f.provision).ScheduleDeletion(ctx, journalActor, "organization", sourceTenantA, sourceOrgA1, nil, time.Hour); err != nil {
			t.Fatal(err)
		}
		if _, err := f.collections.Grant(ctx, f.a1, f.actorA, contracts.ID, collections.SubjectTeam, grantTeam); !errors.Is(err, collections.ErrOwnerDeleted) {
			t.Fatalf("grant = %v", err)
		}
		if _, err := f.collections.Revoke(ctx, f.a1, f.actorA, contracts.ID, collections.SubjectMember, grantReader); !errors.Is(err, collections.ErrOwnerDeleted) {
			t.Fatalf("revoke = %v", err)
		}
		if err := f.appExec(t, sourceTenantA, `DELETE FROM collection_grants WHERE collection_id = $1`, contracts.ID); !pgCode(err, "P7501") {
			t.Fatalf("direct removal in a deleted organization = %v", err)
		}
		// A deleted organization is not active: it opens nothing.
		if got := f.readable(t, f.a1, grantReader); len(got) != 0 {
			t.Fatalf("a deleted organization reads %v", got)
		}
	})
}

func TestCollectionGrantPurgeRemovesTheGrantsOfItsOwner(t *testing.T) {
	eachAccessCluster(t, func(t *testing.T, f *accessFixture) {
		ctx := t.Context()
		contracts := f.collection(t, f.a1, f.actorA, "Contracts")
		f.grant(t, contracts.ID, collections.SubjectMember, grantReader)
		f.grant(t, contracts.ID, collections.SubjectMember, grantOther)
		f.grant(t, contracts.ID, collections.SubjectTeam, grantTeam)

		var hook string
		if err := f.owner.QueryRow(ctx, `SELECT pg_get_functiondef('public.purge_product_resources(text,uuid,uuid)'::regprocedure)`).Scan(&hook); err != nil {
			t.Fatal(err)
		}
		forgetful := strings.ReplaceAll(hook, "DELETE FROM public.collection_grants", "PERFORM 1 FROM public.collection_grants")
		if forgetful == hook {
			t.Fatal("the hook does not delete collection grants")
		}
		if _, err := f.owner.Exec(ctx, forgetful); err != nil {
			t.Fatal(err)
		}
		if err := f.purgeDue(t, "member", sourceTenantA, grantOther); err == nil {
			t.Fatal("a member purge that leaves grants behind succeeded")
		}
		if _, err := f.owner.Exec(ctx, hook); err != nil {
			t.Fatal(err)
		}
		if count, err := NewLifecycleStore(f.worker).PurgeDue(ctx); err != nil || count != 1 {
			t.Fatalf("retried member purge=%d %v", count, err)
		}
		if f.countGrants(t, sourceTenantA) != 2 {
			t.Fatal("the member purge did not remove exactly its grants")
		}
		if f.grantFacts(t, sourceTenantA, collections.EventGrantGiven) != 2 {
			t.Fatal("the member purge kept the facts that name it")
		}
		if err := f.purgeDue(t, "organization", sourceTenantA, sourceOrgA1); err != nil {
			t.Fatalf("organization purge: %v", err)
		}
		if f.countGrants(t, sourceTenantA) != 0 {
			t.Fatal("the organization purge kept grants")
		}
	})
}

func TestCollectionGrantMigrationExtendsAndRestoresThePurgeHook(t *testing.T) {
	for _, variable := range indexClusterVariables {
		t.Run(variable, func(t *testing.T) {
			databaseURL := os.Getenv(variable)
			if databaseURL == "" {
				t.Skip(variable + " is not set")
			}
			engine, owner, err := newMigrationEngine(context.Background(), databaseURL)
			if err != nil {
				t.Fatal(err)
			}
			if err := engine.Down(); err != nil && !errors.Is(err, migrate.ErrNoChange) && !errors.Is(err, migrate.ErrNilVersion) {
				t.Fatalf("clear database: %v", err)
			}
			t.Cleanup(func() {
				_, _ = owner.Exec(`UPDATE schema_migrations SET version=34, dirty=false WHERE dirty AND version=33`)
				for _, table := range []string{"collection_grants", "collections"} {
					_, _ = owner.Exec(`ALTER TABLE ` + table + ` NO FORCE ROW LEVEL SECURITY`)
					_, _ = owner.Exec(`DELETE FROM ` + table)
				}
				dropIndexSchemas(owner)
				cleanupTenantData(owner)
				if err := engine.Down(); err != nil && !errors.Is(err, migrate.ErrNoChange) && !errors.Is(err, migrate.ErrNilVersion) {
					t.Errorf("cleanup migrations: %v", err)
				}
				_, _ = engine.Close()
				_ = owner.Close()
			})
			hook := func() string {
				t.Helper()
				var body string
				if err := owner.QueryRow(`SELECT prosrc FROM pg_proc WHERE oid = 'public.purge_product_resources(text,uuid,uuid)'::regprocedure`).Scan(&body); err != nil {
					t.Fatal(err)
				}
				return body
			}
			if err := engine.Steps(33); err != nil {
				t.Fatalf("migrate to 33: %v", err)
			}
			before := hook()
			if err := engine.Steps(1); err != nil {
				t.Fatalf("migrate to 34: %v", err)
			}
			after := hook()
			if strings.Count(after, "DELETE FROM public.collection_grants") != 3 || strings.Index(after, "collection_grants") > strings.Index(after, "collection_documents") {
				t.Fatalf("hook after 000034 does not delete grants first in every branch: %q", after)
			}
			var forced, appDelete, appUpdate, provisionerDelete bool
			if err := owner.QueryRow(`SELECT relforcerowsecurity, has_table_privilege('rag_app', 'public.collection_grants', 'DELETE'),
				has_table_privilege('rag_app', 'public.collection_grants', 'UPDATE'), has_table_privilege('rag_provisioner', 'public.collection_grants', 'DELETE')
				FROM pg_class WHERE oid = 'public.collection_grants'::regclass`).Scan(&forced, &appDelete, &appUpdate, &provisionerDelete); err != nil || !forced || !appDelete || appUpdate || !provisionerDelete {
				t.Fatalf("forced RLS=%t, rag_app DELETE=%t UPDATE=%t, rag_provisioner DELETE=%t, %v", forced, appDelete, appUpdate, provisionerDelete, err)
			}

			const tenant, organization, user = "94000000-0000-4000-8000-000000000031", "94000000-0000-4000-8000-000000000032", "94000000-0000-4000-8000-000000000033"
			for _, statement := range []string{
				`INSERT INTO tenants (id, slug, name) VALUES ('` + tenant + `', 'grants-rollback', 'Rollback')`,
				`SELECT set_config('app.tenant_id', '` + tenant + `', false)`,
				`INSERT INTO organizations (id, tenant_id, slug, name) VALUES ('` + organization + `', '` + tenant + `', 'main', 'Main')`,
				`INSERT INTO users (id, tenant_id, email) VALUES ('` + user + `', '` + tenant + `', 'grants@example.test')`,
				`INSERT INTO organization_memberships (tenant_id, organization_id, user_id) VALUES ('` + tenant + `', '` + organization + `', '` + user + `')`,
				`INSERT INTO collections (tenant_id, organization_id, name) VALUES ('` + tenant + `', '` + organization + `', 'Kept')`,
				`INSERT INTO collection_grants (tenant_id, organization_id, collection_id, user_id) SELECT '` + tenant + `', '` + organization + `', id, '` + user + `' FROM collections`,
				`SELECT set_config('app.tenant_id', '', false)`,
			} {
				if _, err := owner.Exec(statement); err != nil {
					t.Fatalf("%s: %v", statement, err)
				}
			}
			if err := engine.Steps(-1); err == nil || !strings.Contains(err.Error(), "collection grants exist; migration 000034 cannot be rolled back") {
				t.Fatalf("rollback over a grant = %v", err)
			}
			if _, err := owner.Exec(`UPDATE schema_migrations SET version=34, dirty=false WHERE dirty AND version=33`); err != nil {
				t.Fatal(err)
			}
			if body := hook(); body != after {
				t.Fatal("a refused rollback replaced the hook")
			}
			if _, err := owner.Exec(`ALTER TABLE collection_grants NO FORCE ROW LEVEL SECURITY`); err != nil {
				t.Fatal(err)
			}
			if _, err := owner.Exec(`DELETE FROM collection_grants`); err != nil {
				t.Fatal(err)
			}
			if err := engine.Steps(-1); err != nil {
				t.Fatalf("roll back 000034: %v", err)
			}
			if body := hook(); strings.TrimSpace(body) != strings.TrimSpace(before) {
				t.Fatalf("hook after rollback = %q, want the 000033 hook %q", body, before)
			}
			if err := engine.Steps(1); err != nil {
				t.Fatalf("migrate to 34 again: %v", err)
			}
		})
	}
}

// Documents indexed before the entry key match no search filter: 000035
// queues their tasks again, so the worker writes them with the key.
func TestIndexEntryKeyMigrationQueuesEveryTaskAgain(t *testing.T) {
	for _, variable := range indexClusterVariables {
		t.Run(variable, func(t *testing.T) {
			databaseURL := os.Getenv(variable)
			if databaseURL == "" {
				t.Skip(variable + " is not set")
			}
			engine, owner, err := newMigrationEngine(context.Background(), databaseURL)
			if err != nil {
				t.Fatal(err)
			}
			if err := engine.Down(); err != nil && !errors.Is(err, migrate.ErrNoChange) && !errors.Is(err, migrate.ErrNilVersion) {
				t.Fatalf("clear database: %v", err)
			}
			t.Cleanup(func() {
				_, _ = owner.Exec(`DELETE FROM indexing_tasks`)
				_, _ = owner.Exec(`ALTER TABLE catalog_entries NO FORCE ROW LEVEL SECURITY`)
				_, _ = owner.Exec(`DELETE FROM catalog_entries`)
				dropIndexSchemas(owner)
				cleanupTenantData(owner)
				if err := engine.Down(); err != nil && !errors.Is(err, migrate.ErrNoChange) && !errors.Is(err, migrate.ErrNilVersion) {
					t.Errorf("cleanup migrations: %v", err)
				}
				_, _ = engine.Close()
				_ = owner.Close()
			})
			if err := engine.Steps(34); err != nil {
				t.Fatalf("migrate to 34: %v", err)
			}
			const tenant, organization, source = "94000000-0000-4000-8000-000000000041", "94000000-0000-4000-8000-000000000042", "94000000-0000-4000-8000-000000000043"
			for _, statement := range []string{
				`INSERT INTO tenants (id, slug, name) VALUES ('` + tenant + `', 'entry-key', 'Entry key')`,
				`SELECT set_config('app.tenant_id', '` + tenant + `', false)`,
				`INSERT INTO organizations (id, tenant_id, slug, name) VALUES ('` + organization + `', '` + tenant + `', 'main', 'Main')`,
				`INSERT INTO catalog_entries (tenant_id, organization_id, source_id, provider_id, name, path, size, modified_at, content_state, last_seen_run_id)
					SELECT '` + tenant + `', '` + organization + `', '` + source + `', p, p, p, 1, now(), 'unchanged', gen_random_uuid() FROM unnest(ARRAY['indexed', 'failed', 'changed']) p`,
				`INSERT INTO indexing_tasks (tenant_id, organization_id, source_id, entry_id, storage_number, revision, state, reason, priority, attempts, passages)
					SELECT '` + tenant + `', '` + organization + `', '` + source + `', e.id, (SELECT min(storage_number) FROM index_profiles), 1,
						CASE e.provider_id WHEN 'changed' THEN 'pending' ELSE e.provider_id END,
						CASE e.provider_id WHEN 'failed' THEN 'corrupted' END, 0, 3,
						CASE e.provider_id WHEN 'indexed' THEN 4 END
					FROM catalog_entries e`,
			} {
				if _, err := owner.Exec(statement); err != nil {
					t.Fatalf("%s: %v", statement, err)
				}
			}
			if err := engine.Steps(1); err != nil {
				t.Fatalf("migrate to 35: %v", err)
			}
			// The session keeps the tenant context, under which the
			// restricted owner reads the entries.
			rows, err := owner.Query(`SELECT e.provider_id, t.state, COALESCE(t.reason, ''), t.priority, t.attempts, t.passages IS NULL
				FROM indexing_tasks t JOIN catalog_entries e ON e.id = t.entry_id ORDER BY e.provider_id`)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = rows.Close() }()
			var got []string
			for rows.Next() {
				var provider, state, reason string
				var priority, attempts int
				var cleared bool
				if err := rows.Scan(&provider, &state, &reason, &priority, &attempts, &cleared); err != nil {
					t.Fatal(err)
				}
				got = append(got, fmt.Sprintf("%s %s %q %d %d %t", provider, state, reason, priority, attempts, cleared))
			}
			// Only the indexed document is written again; a pending one is
			// written with the key when it runs, a failed one has no passage.
			want := []string{`changed pending "" 0 3 true`, `failed failed "corrupted" 0 3 true`, `indexed pending "" 1 0 true`}
			if !slices.Equal(got, want) {
				t.Fatalf("tasks = %v, want %v", got, want)
			}
			if err := engine.Steps(-1); err != nil {
				t.Fatalf("roll back 000035: %v", err)
			}
			if err := engine.Steps(1); err != nil {
				t.Fatalf("migrate to 35 again: %v", err)
			}
		})
	}
}
