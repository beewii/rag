//go:build integration

package amoxtli

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/beewii/rag/internal/core/indexing/domain"
)

// secondProfile is a synthetic profile of another dimension, registered by
// registerProfile only for the test that needs it.
func secondProfile() domain.Profile {
	profile := testProfile
	profile.Name, profile.Version, profile.Storage = "test-768", 1, 2
	profile.Model = domain.EmbeddingModel{Name: "test-768-model", Dimension: 768}
	return profile
}

// registerProfile registers profile as a migration would: the registration
// creates its schema for every tenant. The cleanup drops those schemas and
// the registration.
func (f *indexFixture) registerProfile(t *testing.T, profile domain.Profile) {
	t.Helper()
	ctx := context.Background()
	if _, err := f.owner.Exec(ctx, `INSERT INTO index_profiles (storage_number, id, dimension) VALUES ($1, $2, $3)`, profile.Storage, profile.ID(), profile.Model.Dimension); err != nil {
		t.Fatalf("register profile %s: %v", profile.ID(), err)
	}
	t.Cleanup(func() {
		for _, statement := range []string{
			`UPDATE index_target SET storage_number = 1 WHERE storage_number = $1`,
			`DELETE FROM indexing_tasks WHERE storage_number = $1`,
			`DELETE FROM organization_index_profiles WHERE serving_storage = $1 OR building_storage = $1`,
		} {
			if _, err := f.owner.Exec(ctx, statement, profile.Storage); err != nil {
				t.Errorf("%s: %v", statement, err)
			}
		}
		rows, err := f.owner.Query(ctx, `SELECT nspname FROM pg_namespace WHERE nspname ~ ('^idx_[0-9a-f]{32}_p' || $1::integer::text || '$')`, profile.Storage)
		if err != nil {
			t.Errorf("list the schemas of %s: %v", profile.ID(), err)
			return
		}
		var schemas []string
		for rows.Next() {
			var schema string
			if rows.Scan(&schema) == nil {
				schemas = append(schemas, schema)
			}
		}
		rows.Close()
		for _, schema := range schemas {
			if _, err := f.owner.Exec(ctx, fmt.Sprintf(`DROP SCHEMA %s CASCADE`, schema)); err != nil {
				t.Errorf("drop %s: %v", schema, err)
			}
		}
		if _, err := f.owner.Exec(ctx, `DELETE FROM index_profiles WHERE storage_number = $1`, profile.Storage); err != nil {
			t.Errorf("unregister %s: %v", profile.ID(), err)
		}
	})
}

func (f *indexFixture) schemaExists(t *testing.T, tenantID string, profile domain.Profile) bool {
	t.Helper()
	schema, err := SchemaName(tenantID, profile)
	if err != nil {
		t.Fatal(err)
	}
	var exists bool
	if err := f.owner.QueryRow(context.Background(), `SELECT EXISTS (SELECT 1 FROM pg_namespace WHERE nspname = $1)`, schema).Scan(&exists); err != nil {
		t.Fatal(err)
	}
	return exists
}

// chunksUnder counts the chunks of an organization in the schema of a
// profile.
func (f *indexFixture) chunksUnder(t *testing.T, scope domain.Scope, profile domain.Profile) int {
	t.Helper()
	schema, err := SchemaName(scope.TenantID(), profile)
	if err != nil {
		t.Fatal(err)
	}
	var chunks int
	if err := f.owner.QueryRow(context.Background(), fmt.Sprintf(`SELECT count(*) FROM %s.amoxtli_chunks WHERE starts_with(source, $1)`, schema),
		"rag://"+scope.OrganizationID()+"/").Scan(&chunks); err != nil {
		t.Fatal(err)
	}
	return chunks
}

func searchUnder(t *testing.T, adapter *Adapter, scope domain.Scope, profile domain.Profile, query string) []string {
	t.Helper()
	found, err := adapter.Search(context.Background(), scope, profile, query, 10, indexed(t, adapter, scope, profile))
	if err != nil {
		t.Fatalf("search %q under %s: %v", query, profile.ID(), err)
	}
	var ids []string
	for _, result := range found {
		ids = append(ids, result.DocumentID)
	}
	return ids
}

func TestProfilesNeverMixTheirPassages(t *testing.T) {
	eachCluster(t, func(t *testing.T, fixture *indexFixture) {
		ctx := context.Background()
		second := secondProfile()
		fixture.registerProfile(t, second)
		tenantID := fixture.newTenant(t)
		scope := mustScope(t, tenantID, fixture.newOrganization(t, tenantID))

		// One document identifier, indexed under both profiles with other
		// passages.
		first := domain.Document{ID: "handbook", Passages: []domain.Passage{{ID: "1-p1", Text: "A cobalt compass."}}}
		other := domain.Document{ID: "handbook", Passages: []domain.Passage{{ID: "1-p1", Text: "A saffron sextant."}}}
		if err := fixture.adapter.Replace(ctx, scope, testProfile, vectored(first)); err != nil {
			t.Fatal(err)
		}
		if err := fixture.adapter.Replace(ctx, scope, second, vectoredFor(second, other)); err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct {
			profile domain.Profile
			query   string
			want    []string
		}{
			{testProfile, "cobalt", []string{"handbook"}},
			{testProfile, "saffron", nil},
			{second, "saffron", []string{"handbook"}},
			{second, "cobalt", nil},
		} {
			if got := searchUnder(t, fixture.adapter, scope, tc.profile, tc.query); !slices.Equal(got, tc.want) {
				t.Fatalf("search %q under %s = %v, want %v", tc.query, tc.profile.ID(), got, tc.want)
			}
		}

		// Each schema stores vectors of its own dimension.
		for _, profile := range []domain.Profile{testProfile, second} {
			schema, err := SchemaName(tenantID, profile)
			if err != nil {
				t.Fatal(err)
			}
			var dimensions []int32
			rows, err := fixture.owner.Query(ctx, fmt.Sprintf(`SELECT DISTINCT vector_dims(embedding) FROM %s.amoxtli_chunks`, schema))
			if err != nil {
				t.Fatal(err)
			}
			for rows.Next() {
				var dimension *int32
				if err := rows.Scan(&dimension); err != nil {
					t.Fatal(err)
				}
				if dimension == nil {
					t.Fatalf("%s holds a chunk without a vector", schema)
				}
				dimensions = append(dimensions, *dimension)
			}
			rows.Close()
			if len(dimensions) != 1 || int(dimensions[0]) != profile.Model.Dimension {
				t.Fatalf("%s holds vectors of %v dimensions, want %d", schema, dimensions, profile.Model.Dimension)
			}
		}

		// A vector of another dimension is refused before the write, which
		// keeps the earlier passages.
		replacement := domain.Document{ID: "handbook", Passages: []domain.Passage{{ID: "1-p1", Text: "A vermilion vane."}}}
		if err := fixture.adapter.Replace(ctx, scope, testProfile, vectoredFor(second, replacement)); !errors.Is(err, domain.ErrInvalidDocument) {
			t.Fatalf("replace with 768-dimension vectors under %s = %v, want ErrInvalidDocument", testProfile.ID(), err)
		}
		if got := searchUnder(t, fixture.adapter, scope, testProfile, "cobalt"); len(got) != 1 {
			t.Fatalf("a refused write removed the earlier passages: %v", got)
		}

		// A delete names its profile and leaves the other.
		if err := fixture.adapter.Delete(ctx, scope, second, "handbook"); err != nil {
			t.Fatal(err)
		}
		if got := searchUnder(t, fixture.adapter, scope, second, "saffron"); len(got) != 0 {
			t.Fatalf("the deleted document is still found under %s: %v", second.ID(), got)
		}
		if got := searchUnder(t, fixture.adapter, scope, testProfile, "cobalt"); len(got) != 1 {
			t.Fatalf("a delete under %s removed the passages of %s: %v", second.ID(), testProfile.ID(), got)
		}
	})
}

func TestEveryProfileHasItsSchemaInEveryTenant(t *testing.T) {
	eachCluster(t, func(t *testing.T, fixture *indexFixture) {
		ctx := context.Background()
		before := fixture.newTenant(t)
		second := secondProfile()
		fixture.registerProfile(t, second)
		after := fixture.newTenant(t)
		// Registering a profile provisions the tenants that exist, and a new
		// tenant gets the schema of every profile.
		for _, tenantID := range []string{before, after} {
			for _, profile := range []domain.Profile{testProfile, second} {
				if !fixture.schemaExists(t, tenantID, profile) {
					t.Fatalf("tenant %s has no schema for %s", tenantID, profile.ID())
				}
			}
		}
		// A retired profile gets no schema in a new tenant.
		if _, err := fixture.owner.Exec(ctx, `UPDATE index_profiles SET retired_at = now() WHERE storage_number = $1`, second.Storage); err != nil {
			t.Fatal(err)
		}
		late := fixture.newTenant(t)
		if !fixture.schemaExists(t, late, testProfile) || fixture.schemaExists(t, late, second) {
			t.Fatal("a new tenant must get the schemas of the profiles not retired only")
		}
	})
}

func TestIndexPurgeCoversEveryProfile(t *testing.T) {
	eachCluster(t, func(t *testing.T, fixture *indexFixture) {
		second := secondProfile()
		fixture.registerProfile(t, second)
		tenantID := fixture.newTenant(t)
		purged := mustScope(t, tenantID, fixture.newOrganization(t, tenantID))
		neighbour := mustScope(t, tenantID, fixture.newOrganization(t, tenantID))
		document := domain.Document{ID: "handbook", Passages: []domain.Passage{{ID: "1-p1", Text: "A teal theodolite."}}}
		for _, scope := range []domain.Scope{purged, neighbour} {
			for _, profile := range []domain.Profile{testProfile, second} {
				if err := fixture.adapter.Replace(context.Background(), scope, profile, vectoredFor(profile, document)); err != nil {
					t.Fatal(err)
				}
			}
		}

		fixture.scheduleDeletion(t, "organization", tenantID, purged.OrganizationID())
		if err := fixture.purge("organization", tenantID, purged.OrganizationID()); err != nil {
			t.Fatalf("purge the organization: %v", err)
		}
		for _, profile := range []domain.Profile{testProfile, second} {
			if chunks := fixture.chunksUnder(t, purged, profile); chunks != 0 {
				t.Fatalf("the purged organization keeps %d chunks under %s", chunks, profile.ID())
			}
			if chunks := fixture.chunksUnder(t, neighbour, profile); chunks != 1 {
				t.Fatalf("the neighbouring organization holds %d chunks under %s, want 1", chunks, profile.ID())
			}
		}

		fixture.scheduleDeletion(t, "tenant", tenantID, tenantID)
		if err := fixture.purge("tenant", tenantID, tenantID); err != nil {
			t.Fatalf("purge the tenant: %v", err)
		}
		for _, profile := range []domain.Profile{testProfile, second} {
			if fixture.schemaExists(t, tenantID, profile) {
				t.Fatalf("a purged tenant keeps its schema for %s", profile.ID())
			}
		}
	})
}
