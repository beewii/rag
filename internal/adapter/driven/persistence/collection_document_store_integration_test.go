//go:build integration

package persistence

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/golang-migrate/migrate/v4"
	"github.com/jackc/pgx/v5"

	collections "github.com/beewii/rag/internal/core/collections/domain"
	"github.com/beewii/rag/internal/core/sources/catalog"
	sources "github.com/beewii/rag/internal/core/sources/domain"
)

// linkFacts counts the link facts of a tenant for one action.
func (f *collectionFixture) linkFacts(t *testing.T, tenant, action string) int {
	t.Helper()
	var count int
	asTenant(t, f.owner, tenant, func(tx pgx.Tx) error {
		return tx.QueryRow(context.Background(), `SELECT count(*) FROM tenancy_events WHERE tenant_id=$1 AND subject_type='collection_document' AND action=$2`,
			tenant, action).Scan(&count)
	})
	return count
}

func (f *collectionFixture) countLinks(t *testing.T, tenant string) int {
	t.Helper()
	var count int
	asTenant(t, f.owner, tenant, func(tx pgx.Tx) error {
		return tx.QueryRow(context.Background(), `SELECT count(*) FROM collection_documents WHERE tenant_id=$1`, tenant).Scan(&count)
	})
	return count
}

func (f *collectionFixture) collection(t *testing.T, scope collections.Scope, actor collections.Actor, name string) collections.Collection {
	t.Helper()
	item, err := f.collections.Create(t.Context(), scope, actor, collections.Collection{Name: name})
	if err != nil {
		t.Fatal(err)
	}
	return item
}

func (f *collectionFixture) documents(t *testing.T, scope collections.Scope, collectionID string) []string {
	t.Helper()
	page, err := f.collections.Documents(t.Context(), scope, collectionID, collections.DocumentQuery{Limit: collections.MaxPageLength})
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]string, 0, len(page.Documents))
	for _, item := range page.Documents {
		ids = append(ids, item.EntryID)
	}
	return ids
}

func entryIDs(entries []catalog.Entry) []string {
	ids := make([]string, 0, len(entries))
	for _, entry := range entries {
		ids = append(ids, entry.ID)
	}
	return ids
}

func TestCollectionDocumentsStayInTheirOrganization(t *testing.T) {
	eachCollectionCluster(t, func(t *testing.T, f *collectionFixture) {
		ctx := t.Context()
		archives := f.source(t, f.sourceFixture.a1, f.sourceFixture.actorA, "Archives")
		reports := f.source(t, f.sourceFixture.a1, f.sourceFixture.actorA, "Reports")
		sibling := f.source(t, f.sourceFixture.a2, f.sourceFixture.actorA, "Sibling")
		mine := f.record(t, f.sourceFixture.a1, archives.ID, catalogRun1, catalogEntry("contracts/b.pdf"), catalogEntry("contracts/a.pdf"))
		theirs := f.record(t, f.sourceFixture.a1, reports.ID, catalogRun1, catalogEntry("reports/2026.pdf"))
		foreign := f.record(t, f.sourceFixture.a2, sibling.ID, catalogRun1, catalogEntry("contracts/a.pdf"))
		contracts := f.collection(t, f.a1, f.actorA, "Contracts")

		if added, err := f.collections.AddDocuments(ctx, f.a1, f.actorA, contracts.ID, entryIDs(mine)); err != nil || added != 2 {
			t.Fatalf("add = %d, %v", added, err)
		}
		if added, err := f.collections.AddDocuments(ctx, f.a1, f.actorA, contracts.ID, entryIDs(mine)); err != nil || added != 0 {
			t.Fatalf("repeated add = %d, %v", added, err)
		}
		if facts := f.linkFacts(t, sourceTenantA, collections.EventDocumentAdded); facts != 2 {
			t.Fatalf("added facts = %d, want one per new link", facts)
		}
		// Ordered by path: a.pdf before b.pdf.
		if listed := f.documents(t, f.a1, contracts.ID); len(listed) != 2 || listed[0] != mine[1].ID || listed[1] != mine[0].ID {
			t.Fatalf("documents = %v", listed)
		}

		// An entry of another organization refuses the whole batch.
		mixed := []string{theirs[0].ID, foreign[0].ID}
		if _, err := f.collections.AddDocuments(ctx, f.a1, f.actorA, contracts.ID, mixed); !errors.Is(err, collections.ErrDocumentGone) {
			t.Fatalf("add across organizations = %v", err)
		}
		if f.countLinks(t, sourceTenantA) != 2 {
			t.Fatal("a refused batch linked documents")
		}
		// The composite keys refuse the same link written directly.
		if err := f.appExec(t, sourceTenantA, `INSERT INTO collection_documents (tenant_id, organization_id, collection_id, entry_id) VALUES ($1, $2, $3, $4)`,
			sourceTenantA, sourceOrgA1, contracts.ID, foreign[0].ID); !pgCode(err, "23503") {
			t.Fatalf("direct link across organizations = %v", err)
		}
		if err := f.appExec(t, sourceTenantA, `INSERT INTO collection_documents (tenant_id, organization_id, collection_id, entry_id) VALUES ($1, $2, $3, $4)`,
			sourceTenantA, sourceOrgA2, contracts.ID, foreign[0].ID); !pgCode(err, "23503") {
			t.Fatalf("direct link to a collection of another organization = %v", err)
		}
		// Row security refuses a link written for another tenant.
		if err := f.appExec(t, sourceTenantB, `INSERT INTO collection_documents (tenant_id, organization_id, collection_id, entry_id) VALUES ($1, $2, $3, $4)`,
			sourceTenantA, sourceOrgA1, contracts.ID, theirs[0].ID); err == nil {
			t.Fatal("a link of another tenant was accepted")
		}

		// Another organization or tenant sees and changes nothing.
		for name, scope := range map[string]collections.Scope{"a sibling organization": f.a2, "another tenant": f.b1, "another tenant naming the organization": collectionScope(t, sourceTenantB, sourceOrgA1)} {
			if _, err := f.collections.Documents(ctx, scope, contracts.ID, collections.DocumentQuery{Limit: 10}); !errors.Is(err, collections.ErrNotFound) {
				t.Errorf("%s lists the documents: %v", name, err)
			}
			if _, err := f.collections.Candidates(ctx, scope, contracts.ID, collections.DocumentQuery{Limit: 10}); !errors.Is(err, collections.ErrNotFound) {
				t.Errorf("%s lists the candidates: %v", name, err)
			}
			if _, err := f.collections.RemoveDocuments(ctx, scope, f.actorA, contracts.ID, entryIDs(mine)); !errors.Is(err, collections.ErrNotFound) && !errors.Is(err, collections.ErrOwnerDeleted) {
				t.Errorf("%s removes the documents: %v", name, err)
			}
		}
		if f.countLinks(t, sourceTenantA) != 2 {
			t.Fatal("another scope removed links")
		}

		// The candidates are the other entries of the organization.
		candidates, err := f.collections.Candidates(ctx, f.a1, contracts.ID, collections.DocumentQuery{Limit: 10})
		if err != nil || len(candidates.Documents) != 1 || candidates.Documents[0].EntryID != theirs[0].ID || candidates.Documents[0].SourceName != "Reports" {
			t.Fatalf("candidates = %+v, %v", candidates, err)
		}
		listed, err := f.collections.Sources(ctx, f.a1)
		if err != nil || len(listed) != 2 || listed[0].Name != "Archives" || listed[1].ID != reports.ID {
			t.Fatalf("sources = %+v, %v", listed, err)
		}

		// Removing a link takes effect on the next read, with no indexing.
		var tasks int
		asTenant(t, f.owner, sourceTenantA, func(tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT count(*) FROM indexing_tasks WHERE tenant_id=$1`, sourceTenantA).Scan(&tasks)
		})
		board := f.collection(t, f.a1, f.actorA, "Board")
		if _, err := f.collections.AddDocuments(ctx, f.a1, f.actorA, board.ID, []string{mine[0].ID}); err != nil {
			t.Fatal(err)
		}
		if removed, err := f.collections.RemoveDocuments(ctx, f.a1, f.actorA, contracts.ID, []string{mine[0].ID, theirs[0].ID}); err != nil || removed != 1 {
			t.Fatalf("remove = %d, %v", removed, err)
		}
		if removed, err := f.collections.RemoveDocuments(ctx, f.a1, f.actorA, contracts.ID, []string{mine[0].ID}); err != nil || removed != 0 {
			t.Fatalf("repeated remove = %d, %v", removed, err)
		}
		if facts := f.linkFacts(t, sourceTenantA, collections.EventDocumentRemoved); facts != 1 {
			t.Fatalf("removed facts = %d, want 1", facts)
		}
		if listed := f.documents(t, f.a1, contracts.ID); len(listed) != 1 || listed[0] != mine[1].ID {
			t.Fatalf("documents after the removal = %v", listed)
		}
		if listed := f.documents(t, f.a1, board.ID); len(listed) != 1 || listed[0] != mine[0].ID {
			t.Fatalf("the other collection lost the document: %v", listed)
		}
		var after int
		asTenant(t, f.owner, sourceTenantA, func(tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT count(*) FROM indexing_tasks WHERE tenant_id=$1`, sourceTenantA).Scan(&after)
		})
		if after != tasks {
			t.Fatalf("link changes queued %d indexing tasks", after-tasks)
		}

		// An unknown collection is not found, for a read or a write.
		const unknown = "93000000-0000-4000-8000-0000000000ee"
		if _, err := f.collections.Documents(ctx, f.a1, unknown, collections.DocumentQuery{Limit: 1}); !errors.Is(err, collections.ErrNotFound) {
			t.Fatalf("documents of an unknown collection = %v", err)
		}
		if _, err := f.collections.AddDocuments(ctx, f.a1, f.actorA, unknown, []string{mine[0].ID}); !errors.Is(err, collections.ErrNotFound) {
			t.Fatalf("add to an unknown collection = %v", err)
		}
	})
}

func TestCollectionDocumentsPageByPathAndFilterCandidates(t *testing.T) {
	eachCollectionCluster(t, func(t *testing.T, f *collectionFixture) {
		ctx := t.Context()
		archives := f.source(t, f.sourceFixture.a1, f.sourceFixture.actorA, "Archives")
		reports := f.source(t, f.sourceFixture.a1, f.sourceFixture.actorA, "Reports")
		f.record(t, f.sourceFixture.a1, archives.ID, catalogRun1, catalogEntry("a/Annual-Report.pdf"), catalogEntry("b/notes.txt"), catalogEntry("c/report-draft.pdf"))
		f.record(t, f.sourceFixture.a1, reports.ID, catalogRun1, catalogEntry("d/REPORT.pdf"), catalogEntry("ÉQUIPE/plan.txt"))
		contracts := f.collection(t, f.a1, f.actorA, "Contracts")

		var paths []string
		query := collections.DocumentQuery{Limit: 2}
		for {
			page, err := f.collections.Candidates(ctx, f.a1, contracts.ID, query)
			if err != nil {
				t.Fatal(err)
			}
			for _, item := range page.Documents {
				paths = append(paths, item.Path)
			}
			if page.Next == "" {
				break
			}
			query.After = page.Next
		}
		if strings.Join(paths, ",") != "a/Annual-Report.pdf,b/notes.txt,c/report-draft.pdf,d/REPORT.pdf,ÉQUIPE/plan.txt" {
			t.Fatalf("pages = %v", paths)
		}
		for name, tc := range map[string]struct {
			query collections.DocumentQuery
			want  string
		}{
			"contains, without case":   {collections.DocumentQuery{Contains: "report", Limit: 10}, "a/Annual-Report.pdf,c/report-draft.pdf,d/REPORT.pdf"},
			"literal pattern":          {collections.DocumentQuery{Contains: "%", Limit: 10}, ""},
			"non-ASCII path":           {collections.DocumentQuery{Contains: "équipe", Limit: 10}, "ÉQUIPE/plan.txt"},
			"source":                   {collections.DocumentQuery{SourceID: reports.ID, Limit: 10}, "d/REPORT.pdf,ÉQUIPE/plan.txt"},
			"source and contains":      {collections.DocumentQuery{SourceID: archives.ID, Contains: "draft", Limit: 10}, "c/report-draft.pdf"},
			"source of another tenant": {collections.DocumentQuery{SourceID: "93000000-0000-4000-8000-0000000000ef", Limit: 10}, ""},
		} {
			page, err := f.collections.Candidates(ctx, f.a1, contracts.ID, tc.query)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			var got []string
			for _, item := range page.Documents {
				got = append(got, item.Path)
			}
			if strings.Join(got, ",") != tc.want {
				t.Errorf("%s = %v, want %s", name, got, tc.want)
			}
		}

		// A cursor that left the listing is stale.
		first, err := f.collections.Candidates(ctx, f.a1, contracts.ID, collections.DocumentQuery{Limit: 1})
		if err != nil || first.Next == "" {
			t.Fatalf("first page = %+v, %v", first, err)
		}
		if _, err := f.collections.Documents(ctx, f.a1, contracts.ID, collections.DocumentQuery{After: first.Next, Limit: 1}); !errors.Is(err, collections.ErrStaleCursor) {
			t.Fatalf("documents after an unlinked entry = %v", err)
		}
		if _, err := f.collections.Candidates(ctx, f.a1, contracts.ID, collections.DocumentQuery{After: "93000000-0000-4000-8000-0000000000ef", Limit: 1}); !errors.Is(err, collections.ErrStaleCursor) {
			t.Fatalf("candidates after an unknown entry = %v", err)
		}
	})
}

func TestCollectionDocumentsLeaveWithTheirCollectionOrSource(t *testing.T) {
	eachCollectionCluster(t, func(t *testing.T, f *collectionFixture) {
		ctx := t.Context()
		archives := f.source(t, f.sourceFixture.a1, f.sourceFixture.actorA, "Archives")
		kept := f.source(t, f.sourceFixture.a1, f.sourceFixture.actorA, "Kept")
		removed := f.record(t, f.sourceFixture.a1, archives.ID, catalogRun1, catalogEntry("a.pdf"), catalogEntry("b.pdf"))
		stays := f.record(t, f.sourceFixture.a1, kept.ID, catalogRun1, catalogEntry("c.pdf"))
		contracts := f.collection(t, f.a1, f.actorA, "Contracts")
		board := f.collection(t, f.a1, f.actorA, "Board")
		for _, item := range []collections.Collection{contracts, board} {
			if _, err := f.collections.AddDocuments(ctx, f.a1, f.actorA, item.ID, append(entryIDs(removed), stays[0].ID)); err != nil {
				t.Fatal(err)
			}
		}

		// Removing a collection removes its links and keeps the entries.
		if err := f.collections.Delete(ctx, f.a1, f.actorA, board.ID); err != nil {
			t.Fatal(err)
		}
		if f.countLinks(t, sourceTenantA) != 3 || f.countEntries(t, sourceTenantA) != 3 {
			t.Fatalf("links=%d entries=%d after the removal of a collection", f.countLinks(t, sourceTenantA), f.countEntries(t, sourceTenantA))
		}
		if facts := f.linkFacts(t, sourceTenantA, collections.EventDocumentRemoved); facts != 3 {
			t.Fatalf("removed facts = %d, want 3", facts)
		}

		// Removing a source removes the links of its entries at once, though
		// the entries wait for their cleanup.
		if err := f.store.Delete(ctx, f.sourceFixture.a1, f.sourceFixture.actorA, archives.ID); err != nil {
			t.Fatal(err)
		}
		if listed := f.documents(t, f.a1, contracts.ID); len(listed) != 1 || listed[0] != stays[0].ID {
			t.Fatalf("documents after the removal of a source = %v", listed)
		}
		if f.countEntries(t, sourceTenantA) != 3 {
			t.Fatal("the leftovers were deleted before their cleanup")
		}
		if facts := f.linkFacts(t, sourceTenantA, collections.EventDocumentRemoved); facts != 5 {
			t.Fatalf("removed facts = %d, want 5", facts)
		}
		// A leftover is no candidate and cannot be linked again.
		if candidates, err := f.collections.Candidates(ctx, f.a1, contracts.ID, collections.DocumentQuery{Limit: 10}); err != nil || len(candidates.Documents) != 0 {
			t.Fatalf("candidates = %+v, %v", candidates, err)
		}
		if _, err := f.collections.AddDocuments(ctx, f.a1, f.actorA, contracts.ID, []string{removed[0].ID}); !errors.Is(err, collections.ErrDocumentGone) {
			t.Fatalf("add a leftover = %v", err)
		}
	})
}

func TestCollectionDocumentsLeaveWithTheirCatalogEntry(t *testing.T) {
	eachCollectionCluster(t, func(t *testing.T, f *collectionFixture) {
		ctx := t.Context()
		h := &syncHarness{sourceFixture: f.sourceFixture, keyring: testKeyring(t, "k1")}
		source := h.withCredential(t, h.a1, h.actorA, "Archives", h.keyring)
		connector := newPagedConnector(3)
		worker, store := h.worker(t, connector, &recordingIndex{})
		run := func() {
			t.Helper()
			h.due(t, source.ID)
			worker.Process(ctx, h.claim(t, store))
		}
		run()
		entries := byProvider(h.catalog(t, h.a1, source.ID))
		contracts := f.collection(t, f.a1, f.actorA, "Contracts")
		if _, err := f.collections.AddDocuments(ctx, f.a1, f.actorA, contracts.ID, []string{entries[docID(0)].ID, entries[docID(1)].ID}); err != nil {
			t.Fatal(err)
		}

		// One complete discovery that omits a document keeps its link.
		connector.gone[docID(0)] = true
		run()
		if listed := f.documents(t, f.a1, contracts.ID); len(listed) != 2 {
			t.Fatalf("a first miss removed links: %v", listed)
		}
		page, err := f.collections.Documents(ctx, f.a1, contracts.ID, collections.DocumentQuery{Limit: 10})
		if err != nil || !page.Documents[0].Missed {
			t.Fatalf("documents = %+v, %v, want the missed marker", page, err)
		}
		// The second takes the entry and its link out together.
		run()
		if listed := f.documents(t, f.a1, contracts.ID); len(listed) != 1 || listed[0] != entries[docID(1)].ID {
			t.Fatalf("documents after the removal of an entry = %v", listed)
		}
		if facts := f.linkFacts(t, sourceTenantA, collections.EventDocumentRemoved); facts != 0 {
			t.Fatalf("synchronization recorded %d facts, want none", facts)
		}

		// A link the removal of the source missed does not hold the cleanup
		// back.
		if err := h.store.Delete(ctx, h.a1, h.actorA, source.ID); err != nil {
			t.Fatal(err)
		}
		asTenant(t, f.owner, sourceTenantA, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `INSERT INTO collection_documents (tenant_id, organization_id, collection_id, entry_id) VALUES ($1, $2, $3, $4)`,
				sourceTenantA, sourceOrgA1, contracts.ID, entries[docID(2)].ID)
			return err
		})
		h.due(t, source.ID)
		cleanup, cleanupStore := h.worker(t, newPagedConnector(0), &recordingIndex{})
		cleanup.Process(ctx, h.claim(t, cleanupStore))
		if left := h.catalog(t, h.a1, source.ID); len(left) != 0 {
			t.Fatalf("cleanup left %d entries", len(left))
		}
		if f.countLinks(t, sourceTenantA) != 0 {
			t.Fatal("the cleanup left links")
		}
		// The removal of the source recorded the fact of the other link.
		if facts := f.linkFacts(t, sourceTenantA, collections.EventDocumentRemoved); facts != 1 {
			t.Fatalf("removed facts = %d, want the one of the removal of the source", facts)
		}
	})
}

func TestCollectionDocumentWritesAreRefusedForADeletedOwner(t *testing.T) {
	eachCollectionCluster(t, func(t *testing.T, f *collectionFixture) {
		ctx := t.Context()
		archives := f.source(t, f.sourceFixture.a1, f.sourceFixture.actorA, "Archives")
		entries := f.record(t, f.sourceFixture.a1, archives.ID, catalogRun1, catalogEntry("a.pdf"), catalogEntry("b.pdf"))
		contracts := f.collection(t, f.a1, f.actorA, "Contracts")
		if _, err := f.collections.AddDocuments(ctx, f.a1, f.actorA, contracts.ID, []string{entries[0].ID}); err != nil {
			t.Fatal(err)
		}
		if _, err := NewLifecycleStore(f.provision).ScheduleDeletion(ctx, journalActor, "organization", sourceTenantA, sourceOrgA1, nil, time.Hour); err != nil {
			t.Fatal(err)
		}
		if _, err := f.collections.AddDocuments(ctx, f.a1, f.actorA, contracts.ID, []string{entries[1].ID}); !errors.Is(err, collections.ErrOwnerDeleted) {
			t.Fatalf("add = %v", err)
		}
		if _, err := f.collections.RemoveDocuments(ctx, f.a1, f.actorA, contracts.ID, []string{entries[0].ID}); !errors.Is(err, collections.ErrOwnerDeleted) {
			t.Fatalf("remove = %v", err)
		}
		if err := f.appExec(t, sourceTenantA, `DELETE FROM collection_documents WHERE collection_id = $1`, contracts.ID); !pgCode(err, "P7501") {
			t.Fatalf("direct removal in a deleted organization = %v", err)
		}
		// Frozen links stay readable, for the export.
		if listed := f.documents(t, f.a1, contracts.ID); len(listed) != 1 {
			t.Fatalf("frozen documents = %v", listed)
		}
	})
}

func TestCollectionDocumentPurgeRemovesTheLinksOfItsOwner(t *testing.T) {
	eachCollectionCluster(t, func(t *testing.T, f *collectionFixture) {
		ctx := t.Context()
		for _, item := range []struct {
			scope       collections.Scope
			actor       collections.Actor
			sources     sources.Scope
			sourceActor sources.Actor
		}{{f.a1, f.actorA, f.sourceFixture.a1, f.sourceFixture.actorA}, {f.a2, f.actorA, f.sourceFixture.a2, f.sourceFixture.actorA}, {f.b1, f.actorB, f.sourceFixture.b1, f.sourceFixture.actorB}} {
			source := f.source(t, item.sources, item.sourceActor, "Archives")
			entries := f.record(t, item.sources, source.ID, catalogRun1, catalogEntry("a.pdf"))
			created := f.collection(t, item.scope, item.actor, "Contracts")
			if _, err := f.collections.AddDocuments(ctx, item.scope, item.actor, created.ID, entryIDs(entries)); err != nil {
				t.Fatal(err)
			}
		}

		// A hook that forgets the links leaves their foreign keys in the way.
		var hook string
		if err := f.owner.QueryRow(ctx, `SELECT pg_get_functiondef('public.purge_product_resources(text,uuid,uuid)'::regprocedure)`).Scan(&hook); err != nil {
			t.Fatal(err)
		}
		forgetful := strings.ReplaceAll(hook, "DELETE FROM public.collection_documents", "PERFORM 1 FROM public.collection_documents")
		if forgetful == hook {
			t.Fatal("the hook does not delete collection documents")
		}
		if _, err := f.owner.Exec(ctx, forgetful); err != nil {
			t.Fatal(err)
		}
		if err := f.purgeDue(t, "organization", sourceTenantA, sourceOrgA1); err == nil {
			t.Fatal("a purge that leaves links behind succeeded")
		}
		if f.countLinks(t, sourceTenantA) != 2 {
			t.Fatal("a failed purge removed links")
		}
		if _, err := f.owner.Exec(ctx, hook); err != nil {
			t.Fatal(err)
		}
		if count, err := NewLifecycleStore(f.worker).PurgeDue(ctx); err != nil || count != 1 {
			t.Fatalf("retried organization purge=%d %v", count, err)
		}
		if f.countLinks(t, sourceTenantA) != 1 {
			t.Fatal("the organization purge did not keep the links of its sibling only")
		}
		if err := f.purgeDue(t, "tenant", sourceTenantA, sourceTenantA); err != nil {
			t.Fatalf("tenant purge: %v", err)
		}
		if f.countLinks(t, sourceTenantA) != 0 || f.countLinks(t, sourceTenantB) != 1 {
			t.Fatal("the tenant purge did not remove exactly its links")
		}
	})
}

func TestCollectionDocumentMigrationExtendsAndRestoresThePurgeHook(t *testing.T) {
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
				_, _ = owner.Exec(`UPDATE schema_migrations SET version=33, dirty=false WHERE dirty AND version=32`)
				for _, table := range []string{"collection_documents", "collections", "catalog_entries", "sources"} {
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
			if err := engine.Steps(32); err != nil {
				t.Fatalf("migrate to 32: %v", err)
			}
			before := hook()
			if err := engine.Steps(1); err != nil {
				t.Fatalf("migrate to 33: %v", err)
			}
			after := hook()
			for _, kept := range []string{"DELETE FROM public.collection_documents", "DELETE FROM public.collections", "DELETE FROM public.sources", "public.purge_index_resources(kind, scope, target)"} {
				if !strings.Contains(after, kept) {
					t.Fatalf("hook after 000033 lacks %q: %q", kept, after)
				}
			}
			if strings.Index(after, "DELETE FROM public.collection_documents") > strings.Index(after, "DELETE FROM public.collections") {
				t.Fatal("the hook deletes collections before their links")
			}
			var forced, appDelete, appUpdate, publicGrant bool
			if err := owner.QueryRow(`SELECT relforcerowsecurity, has_table_privilege('rag_app', 'public.collection_documents', 'DELETE'),
				has_table_privilege('rag_app', 'public.collection_documents', 'UPDATE'), has_table_privilege('public', 'public.collection_documents', 'SELECT')
				FROM pg_class WHERE oid = 'public.collection_documents'::regclass`).Scan(&forced, &appDelete, &appUpdate, &publicGrant); err != nil || !forced || !appDelete || appUpdate || publicGrant {
				t.Fatalf("forced RLS=%t, rag_app DELETE=%t UPDATE=%t, PUBLIC SELECT=%t, %v", forced, appDelete, appUpdate, publicGrant, err)
			}

			// A rollback that would discard links is refused.
			const tenant, organization, source = "94000000-0000-4000-8000-000000000021", "94000000-0000-4000-8000-000000000022", "94000000-0000-4000-8000-000000000023"
			for _, statement := range []string{
				`INSERT INTO tenants (id, slug, name) VALUES ('` + tenant + `', 'documents-rollback', 'Rollback')`,
				`SELECT set_config('app.tenant_id', '` + tenant + `', false)`,
				`INSERT INTO organizations (id, tenant_id, slug, name) VALUES ('` + organization + `', '` + tenant + `', 'main', 'Main')`,
				`INSERT INTO collections (tenant_id, organization_id, name) VALUES ('` + tenant + `', '` + organization + `', 'Kept')`,
				`INSERT INTO catalog_entries (tenant_id, organization_id, source_id, provider_id, name, path, size, modified_at, content_state, last_seen_run_id)
					VALUES ('` + tenant + `', '` + organization + `', '` + source + `', 'a.pdf', 'a.pdf', 'a.pdf', 1, now(), 'new', gen_random_uuid())`,
				`INSERT INTO collection_documents (tenant_id, organization_id, collection_id, entry_id) SELECT '` + tenant + `', '` + organization + `', c.id, e.id FROM collections c, catalog_entries e`,
				`SELECT set_config('app.tenant_id', '', false)`,
			} {
				if _, err := owner.Exec(statement); err != nil {
					t.Fatalf("%s: %v", statement, err)
				}
			}
			if err := engine.Steps(-1); err == nil || !strings.Contains(err.Error(), "collection documents exist; migration 000033 cannot be rolled back") {
				t.Fatalf("rollback over a link = %v", err)
			}
			if _, err := owner.Exec(`UPDATE schema_migrations SET version=33, dirty=false WHERE dirty AND version=32`); err != nil {
				t.Fatal(err)
			}
			if body := hook(); body != after {
				t.Fatal("a refused rollback replaced the hook")
			}
			if _, err := owner.Exec(`ALTER TABLE collection_documents NO FORCE ROW LEVEL SECURITY`); err != nil {
				t.Fatal(err)
			}
			if _, err := owner.Exec(`DELETE FROM collection_documents`); err != nil {
				t.Fatal(err)
			}
			if err := engine.Steps(-1); err != nil {
				t.Fatalf("roll back 000033: %v", err)
			}
			var table bool
			if err := owner.QueryRow(`SELECT to_regclass('public.collection_documents') IS NOT NULL`).Scan(&table); err != nil || table {
				t.Fatalf("collection_documents table after rollback=%t %v", table, err)
			}
			if body := hook(); strings.TrimSpace(body) != strings.TrimSpace(before) {
				t.Fatalf("hook after rollback = %q, want the 000032 hook %q", body, before)
			}
			if err := engine.Steps(1); err != nil {
				t.Fatalf("migrate to 33 again: %v", err)
			}
		})
	}
}
