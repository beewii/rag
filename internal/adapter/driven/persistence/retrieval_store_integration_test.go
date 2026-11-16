//go:build integration

package persistence

import (
	"testing"

	indexing "github.com/beewii/rag/internal/core/indexing/domain"
)

func indexScope(t *testing.T, tenant, organization string) indexing.Scope {
	t.Helper()
	scope, err := indexing.NewScope(tenant, organization)
	if err != nil {
		t.Fatal(err)
	}
	return scope
}

func TestRetrievalStoreNamesOnlyTheDocumentsOfTheCollection(t *testing.T) {
	eachCollectionCluster(t, func(t *testing.T, f *collectionFixture) {
		ctx := t.Context()
		archives := f.source(t, f.sourceFixture.a1, f.sourceFixture.actorA, "Archives")
		recorded := f.record(t, f.sourceFixture.a1, archives.ID, catalogRun1, catalogEntry("policies/travel.md"), catalogEntry("policies/security.md"), catalogEntry("notes.txt"))
		contracts := f.collection(t, f.a1, f.actorA, "Contracts")
		other := f.collection(t, f.a1, f.actorA, "Other")
		if _, err := f.collections.AddDocuments(ctx, f.a1, f.actorA, contracts.ID, entryIDs(recorded[:2])); err != nil {
			t.Fatal(err)
		}
		if _, err := f.collections.AddDocuments(ctx, f.a1, f.actorA, other.ID, entryIDs(recorded[2:])); err != nil {
			t.Fatal(err)
		}
		store := NewRetrievalStore(f.app)
		scope := indexScope(t, sourceTenantA, sourceOrgA1)

		collection, documents, err := store.Describe(ctx, scope, contracts.ID, entryIDs(recorded))
		if err != nil {
			t.Fatal(err)
		}
		if collection.ID != contracts.ID || collection.Name != "Contracts" {
			t.Fatalf("collection = %+v", collection)
		}
		// The document of another collection is not named, even when asked.
		travel, ok := documents[recorded[0].ID]
		if len(documents) != 2 || !ok || travel.Name != recorded[0].Name || travel.Path != "policies/travel.md" || travel.Source.ID != archives.ID || travel.Source.Name != "Archives" {
			t.Fatalf("documents = %+v", documents)
		}
		if _, named := documents[recorded[2].ID]; named {
			t.Fatal("a document of another collection was named")
		}

		// A document removed from the collection is no longer named.
		if _, err := f.collections.RemoveDocuments(ctx, f.a1, f.actorA, contracts.ID, []string{recorded[1].ID}); err != nil {
			t.Fatal(err)
		}
		if _, documents, err := store.Describe(ctx, scope, contracts.ID, entryIDs(recorded[:2])); err != nil || len(documents) != 1 {
			t.Fatalf("after removal = %+v, %v", documents, err)
		}

		// Another organization or tenant names nothing, nor does an unknown
		// collection or an empty set.
		for name, other := range map[string]indexing.Scope{
			"a sibling organization": indexScope(t, sourceTenantA, sourceOrgA2),
			"another tenant":         indexScope(t, sourceTenantB, sourceOrgB1),
		} {
			collection, documents, err := store.Describe(ctx, other, contracts.ID, entryIDs(recorded))
			if err != nil || collection.ID != "" || len(documents) != 0 {
				t.Errorf("%s = %+v, %+v, %v", name, collection, documents, err)
			}
		}
		if collection, documents, err := store.Describe(ctx, scope, "93000000-0000-4000-8000-0000000000ff", entryIDs(recorded)); err != nil || collection.ID != "" || len(documents) != 0 {
			t.Fatalf("unknown collection = %+v, %+v, %v", collection, documents, err)
		}
		if collection, documents, err := store.Describe(ctx, scope, contracts.ID, nil); err != nil || collection.ID != "" || documents != nil {
			t.Fatalf("empty set = %+v, %+v, %v", collection, documents, err)
		}
	})
}
