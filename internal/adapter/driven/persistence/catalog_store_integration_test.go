//go:build integration

package persistence

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/golang-migrate/migrate/v4"
	"github.com/jackc/pgx/v5"

	"github.com/beewii/rag/internal/core/sources/catalog"
	sources "github.com/beewii/rag/internal/core/sources/domain"
)

const (
	catalogRun1 = "96000000-0000-4000-8000-000000000001"
	catalogRun2 = "96000000-0000-4000-8000-000000000002"
)

func catalogEntry(providerID string) catalog.Entry {
	return catalog.Entry{ProviderID: providerID, Name: providerID[strings.LastIndex(providerID, "/")+1:], Path: providerID,
		Size: 128, ContentType: "application/pdf", ModifiedAt: time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC),
		Version: `"etag-1"`, State: catalog.ContentNew}
}

func (f *sourceFixture) source(t *testing.T, scope sources.Scope, actor sources.Actor, name string) sources.Source {
	t.Helper()
	item, err := f.store.Create(t.Context(), scope, actor, s3Draft(name))
	if err != nil {
		t.Fatal(err)
	}
	return item
}

func (f *sourceFixture) record(t *testing.T, scope sources.Scope, sourceID, runID string, entries ...catalog.Entry) []catalog.Entry {
	t.Helper()
	stored, err := f.catalog.RecordPage(t.Context(), scope, sourceID, runID, entries)
	if err != nil {
		t.Fatal(err)
	}
	return stored
}

// countEntries counts the entries of a tenant as the owner, whatever their
// source, including the entries a removed source left.
func (f *sourceFixture) countEntries(t *testing.T, tenant string) int {
	t.Helper()
	var count int
	asTenant(t, f.owner, tenant, func(tx pgx.Tx) error {
		return tx.QueryRow(context.Background(), `SELECT count(*) FROM catalog_entries WHERE tenant_id=$1`, tenant).Scan(&count)
	})
	return count
}

// appExec runs one statement as the data plane role under a tenant context.
func (f *sourceFixture) appExec(t *testing.T, tenant, statement string, args ...any) error {
	t.Helper()
	ctx := t.Context()
	tx, err := f.app.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT set_config('app.tenant_id', $1, true)`, tenant); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, statement, args...); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func TestCatalogKeepsEntriesInTheirSourceAndOrganization(t *testing.T) {
	eachSourceCluster(t, func(t *testing.T, f *sourceFixture) {
		ctx := t.Context()
		archives, reports := f.source(t, f.a1, f.actorA, "Archives"), f.source(t, f.a1, f.actorA, "Reports")
		stored := f.record(t, f.a1, archives.ID, catalogRun1, catalogEntry("2026/plan.pdf"))
		entry := stored[0]
		if !canonicalUUID(entry.ID) || entry.SourceID != archives.ID || entry.LastSeenRunID != catalogRun1 || entry.Missed || entry.State != catalog.ContentNew {
			t.Fatalf("stored entry = %+v", entry)
		}

		// The same provider identifier in another source is another entry.
		other := f.record(t, f.a1, reports.ID, catalogRun1, catalogEntry("2026/plan.pdf"))[0]
		if other.ID == entry.ID {
			t.Fatal("two sources share an entry")
		}

		// Another organization of the tenant and another tenant see nothing
		// and change nothing, even with the source identifier.
		for _, scope := range []sources.Scope{f.a2, f.b1} {
			if _, err := f.catalog.Get(ctx, scope, archives.ID, entry.ID); !errors.Is(err, sources.ErrNotFound) {
				t.Errorf("get from another scope: %v", err)
			}
			if _, err := f.catalog.Lookup(ctx, scope, archives.ID, []string{"2026/plan.pdf"}); !errors.Is(err, sources.ErrNotFound) {
				t.Errorf("lookup from another scope: %v", err)
			}
			if _, err := f.catalog.List(ctx, scope, archives.ID, catalog.ListRequest{Limit: 10}); !errors.Is(err, sources.ErrNotFound) {
				t.Errorf("list from another scope: %v", err)
			}
			changed := catalogEntry("2026/plan.pdf")
			changed.Size = 1
			if _, err := f.catalog.RecordPage(ctx, scope, archives.ID, catalogRun2, []catalog.Entry{changed}); !errors.Is(err, sources.ErrNotFound) {
				t.Errorf("record from another scope: %v", err)
			}
		}
		// An entry read through another source of the organization is absent.
		if _, err := f.catalog.Get(ctx, f.a1, reports.ID, entry.ID); !errors.Is(err, sources.ErrNotFound) {
			t.Errorf("get through another source: %v", err)
		}
		if got, err := f.catalog.Get(ctx, f.a1, archives.ID, entry.ID); err != nil || got.Size != 128 || got.LastSeenRunID != catalogRun1 {
			t.Fatalf("entry after refused writes = %+v, %v", got, err)
		}

		// Row security hides the entries from another tenant context.
		var visible int
		asTenant(t, f.app, sourceTenantB, func(tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT count(*) FROM catalog_entries`).Scan(&visible)
		})
		if visible != 0 {
			t.Fatalf("tenant B sees %d entries of tenant A", visible)
		}
		if err := f.appExec(t, sourceTenantB, `INSERT INTO catalog_entries (tenant_id, organization_id, source_id, provider_id, name, path, size, modified_at, content_state, last_seen_run_id)
			VALUES ($1, $2, $3, 'x', 'x', 'x', 0, now(), 'new', $4)`, sourceTenantA, sourceOrgA1, archives.ID, catalogRun1); err == nil {
			t.Fatal("tenant B wrote an entry of tenant A")
		}
	})
}

func canonicalUUID(value string) bool { return sources.ValidateID(value) == nil }

func TestCatalogRecordPageKeepsIdentityAndClearsTheMissedMarker(t *testing.T) {
	eachSourceCluster(t, func(t *testing.T, f *sourceFixture) {
		ctx := t.Context()
		source := f.source(t, f.a1, f.actorA, "Archives")
		first := f.record(t, f.a1, source.ID, catalogRun1, catalogEntry("b.pdf"), catalogEntry("a.pdf"))
		if first[0].ProviderID != "b.pdf" || first[1].ProviderID != "a.pdf" {
			t.Fatalf("stored entries out of order: %+v", first)
		}

		// A retried page keeps the entries.
		retried := f.record(t, f.a1, source.ID, catalogRun1, catalogEntry("b.pdf"), catalogEntry("a.pdf"))
		for i := range first {
			if retried[i].ID != first[i].ID || !retried[i].CreatedAt.Equal(first[i].CreatedAt) {
				t.Fatalf("retry replaced entry %d: %+v then %+v", i, first[i], retried[i])
			}
		}
		if f.countEntries(t, sourceTenantA) != 2 {
			t.Fatal("a retried page added entries")
		}

		// A pending change and the missed marker, set by synchronization.
		if err := f.appExec(t, sourceTenantA, `UPDATE catalog_entries SET missed=true, content_state='changed' WHERE id=$1`, first[0].ID); err != nil {
			t.Fatal(err)
		}
		changed := catalogEntry("b.pdf")
		changed.State, changed.Name, changed.Path, changed.Size, changed.Version = catalog.ContentChanged, "B.pdf", "renamed/B.pdf", 256, `"etag-2"`
		changed.ContentType, changed.Fingerprint = "", "sha256:00"
		again := f.record(t, f.a1, source.ID, catalogRun2, changed)[0]
		if again.ID != first[0].ID || again.Missed || again.LastSeenRunID != catalogRun2 || again.State != catalog.ContentChanged ||
			again.Name != "B.pdf" || again.Path != "renamed/B.pdf" || again.Size != 256 || again.Version != `"etag-2"` ||
			again.ContentType != "" || again.Fingerprint != "sha256:00" || again.UpdatedAt.Before(first[0].UpdatedAt) {
			t.Fatalf("entry seen again = %+v", again)
		}
		// The store keeps the state given, whatever the stored one.
		unchanged := changed
		unchanged.State = catalog.ContentUnchanged
		if got := f.record(t, f.a1, source.ID, catalogRun2, unchanged)[0]; got.State != catalog.ContentUnchanged {
			t.Fatalf("state = %q", got.State)
		}

		found, err := f.catalog.Lookup(ctx, f.a1, source.ID, []string{"b.pdf", "a.pdf", "unknown.pdf"})
		if err != nil || len(found) != 2 || found["b.pdf"].ID != first[0].ID || found["a.pdf"].ID != first[1].ID {
			t.Fatalf("lookup = %+v, %v", found, err)
		}
		if missed, err := f.catalog.Lookup(ctx, f.a1, source.ID, []string{"B.PDF"}); err != nil || len(missed) != 0 {
			t.Fatalf("lookup ignores case: %+v, %v", missed, err)
		}

		// A page the domain refuses writes nothing, and nothing of it.
		invalid := catalogEntry("c.pdf")
		invalid.Size = -1
		for name, entries := range map[string][]catalog.Entry{
			"invalid entry": {catalogEntry("d.pdf"), invalid},
			"duplicate":     {catalogEntry("d.pdf"), catalogEntry("d.pdf")},
			"empty":         nil,
		} {
			if _, err := f.catalog.RecordPage(ctx, f.a1, source.ID, catalogRun2, entries); !errors.Is(err, catalog.ErrInvalidEntry) {
				t.Errorf("%s: %v", name, err)
			}
		}
		if _, err := f.catalog.RecordPage(ctx, f.a1, source.ID, "run", []catalog.Entry{catalogEntry("d.pdf")}); !errors.Is(err, catalog.ErrInvalidEntry) {
			t.Errorf("invalid run: %v", err)
		}
		if f.countEntries(t, sourceTenantA) != 2 {
			t.Fatal("a refused page wrote entries")
		}
	})
}

func TestCatalogRecordPageWritesAFullPage(t *testing.T) {
	eachSourceCluster(t, func(t *testing.T, f *sourceFixture) {
		source := f.source(t, f.a1, f.actorA, "Archives")
		page := make([]catalog.Entry, sources.MaxPageLength)
		for i := range page {
			page[i] = catalogEntry(fmt.Sprintf("folder/%04d-%s.pdf", i, strings.Repeat("é", 400)))
		}
		page[0].ProviderID, page[0].Path = strings.Repeat("k", catalog.MaxProviderIDBytes), strings.Repeat("p", catalog.MaxPathBytes)
		stored := f.record(t, f.a1, source.ID, catalogRun1, page...)
		if len(stored) != len(page) || stored[0].ProviderID != page[0].ProviderID || stored[len(page)-1].ProviderID != page[len(page)-1].ProviderID {
			t.Fatalf("stored %d entries", len(stored))
		}
		if f.countEntries(t, sourceTenantA) != sources.MaxPageLength {
			t.Fatal("a full page was not stored")
		}
	})
}

func TestCatalogWritesAreRefusedForARemovedSourceOrADeletedOwner(t *testing.T) {
	eachSourceCluster(t, func(t *testing.T, f *sourceFixture) {
		ctx := t.Context()
		removed, kept := f.source(t, f.a1, f.actorA, "Removed"), f.source(t, f.a1, f.actorA, "Kept")
		f.record(t, f.a1, removed.ID, catalogRun1, catalogEntry("a.pdf"))
		entry := f.record(t, f.a1, kept.ID, catalogRun1, catalogEntry("a.pdf"))[0]
		if err := f.store.Delete(ctx, f.a1, f.actorA, removed.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := f.catalog.RecordPage(ctx, f.a1, removed.ID, catalogRun2, []catalog.Entry{catalogEntry("b.pdf")}); !errors.Is(err, sources.ErrNotFound) {
			t.Fatalf("record for a removed source: %v", err)
		}
		if _, err := f.catalog.List(ctx, f.a1, removed.ID, catalog.ListRequest{Limit: 10}); !errors.Is(err, sources.ErrNotFound) {
			t.Fatalf("list a removed source: %v", err)
		}
		if _, err := f.catalog.Lookup(ctx, f.a1, removed.ID, []string{"a.pdf"}); !errors.Is(err, sources.ErrNotFound) {
			t.Fatalf("lookup in a removed source: %v", err)
		}
		// Its entries wait for the cleanup of the source.
		if f.countEntries(t, sourceTenantA) != 2 {
			t.Fatal("the removal of a source deleted its entries")
		}

		if _, err := NewLifecycleStore(f.provision).ScheduleDeletion(ctx, journalActor, "organization", sourceTenantA, sourceOrgA1, nil, time.Hour); err != nil {
			t.Fatal(err)
		}
		if _, err := f.catalog.RecordPage(ctx, f.a1, kept.ID, catalogRun2, []catalog.Entry{catalogEntry("a.pdf")}); !errors.Is(err, sources.ErrOwnerDeleted) {
			t.Fatalf("record for a deleted organization: %v", err)
		}
		// The trigger refuses a direct write of the data plane role too.
		if err := f.appExec(t, sourceTenantA, `UPDATE catalog_entries SET missed=true WHERE id=$1`, entry.ID); !pgCode(err, "P7501") {
			t.Fatalf("direct write in a deleted organization: %v", err)
		}
		if err := f.appExec(t, sourceTenantA, `DELETE FROM catalog_entries WHERE id=$1`, entry.ID); !pgCode(err, "P7501") {
			t.Fatalf("direct delete in a deleted organization: %v", err)
		}
		// A frozen catalog stays readable, for its export.
		if got, err := f.catalog.Get(ctx, f.a1, kept.ID, entry.ID); err != nil || got.LastSeenRunID != catalogRun1 {
			t.Fatalf("frozen entry = %+v, %v", got, err)
		}
		// The sibling organization is not frozen.
		sibling := f.source(t, f.a2, f.actorA, "Sibling")
		f.record(t, f.a2, sibling.ID, catalogRun1, catalogEntry("a.pdf"))

		if _, err := NewLifecycleStore(f.provision).ScheduleDeletion(ctx, journalActor, "tenant", sourceTenantA, sourceTenantA, nil, time.Hour); err != nil {
			t.Fatal(err)
		}
		if _, err := f.catalog.RecordPage(ctx, f.a2, sibling.ID, catalogRun2, []catalog.Entry{catalogEntry("a.pdf")}); !errors.Is(err, sources.ErrOwnerDeleted) {
			t.Fatalf("record for a deleted tenant: %v", err)
		}
		other := f.source(t, f.b1, f.actorB, "Other tenant")
		f.record(t, f.b1, other.ID, catalogRun1, catalogEntry("a.pdf"))
	})
}

// waitForLockWait returns once a backend waits for a lock.
func (f *sourceFixture) waitForLockWait(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		var waiting bool
		if err := f.owner.QueryRow(t.Context(), `SELECT EXISTS (SELECT 1 FROM pg_locks WHERE NOT granted)`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("no backend waits for a lock")
}

func TestCatalogWriteNeverLandsAfterTheRemovalOfItsSource(t *testing.T) {
	eachSourceCluster(t, func(t *testing.T, f *sourceFixture) {
		ctx := t.Context()
		source := f.source(t, f.a1, f.actorA, "Archives")

		// A removal in progress makes a catalog write wait, then refuses it.
		removal, err := f.app.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = removal.Rollback(ctx) }()
		if _, err := removal.Exec(ctx, `SELECT set_config('app.tenant_id', $1, true)`, sourceTenantA); err != nil {
			t.Fatal(err)
		}
		if _, err := removal.Exec(ctx, `DELETE FROM sources WHERE id=$1`, source.ID); err != nil {
			t.Fatal(err)
		}
		result := make(chan error, 1)
		go func() {
			_, err := f.catalog.RecordPage(ctx, f.a1, source.ID, catalogRun1, []catalog.Entry{catalogEntry("a.pdf")})
			result <- err
		}()
		f.waitForLockWait(t)
		if err := removal.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		if err := <-result; !errors.Is(err, sources.ErrNotFound) {
			t.Fatalf("write after a removal: %v", err)
		}
		if f.countEntries(t, sourceTenantA) != 0 {
			t.Fatal("a write landed after the removal of its source")
		}
	})
}

func TestCatalogSourceLockBlocksRemovalOnly(t *testing.T) {
	eachSourceCluster(t, func(t *testing.T, f *sourceFixture) {
		ctx := t.Context()
		source := f.source(t, f.a1, f.actorA, "Archives")
		write, err := f.app.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = write.Rollback(ctx) }()
		if _, err := write.Exec(ctx, `SELECT set_config('app.tenant_id', $1, true)`, sourceTenantA); err != nil {
			t.Fatal(err)
		}
		if err := LockLifecycleWrites(ctx, write); err != nil {
			t.Fatal(err)
		}
		if err := lockCatalogSource(ctx, write, f.a1, source.ID); err != nil {
			t.Fatal(err)
		}

		// An edit of the source and another catalog write proceed.
		edit := source
		edit.Name = "Renamed"
		short, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		if _, err := f.store.Update(short, f.a1, f.actorA, edit, source.UpdatedAt); err != nil {
			t.Fatalf("edit during a catalog write: %v", err)
		}
		if _, err := f.catalog.RecordPage(short, f.a1, source.ID, catalogRun1, []catalog.Entry{catalogEntry("a.pdf")}); err != nil {
			t.Fatalf("concurrent catalog write: %v", err)
		}

		// The removal waits for the write to end.
		removed := make(chan error, 1)
		go func() { removed <- f.store.Delete(ctx, f.a1, f.actorA, source.ID) }()
		f.waitForLockWait(t)
		select {
		case err := <-removed:
			t.Fatalf("the removal did not wait: %v", err)
		default:
		}
		if err := write.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		if err := <-removed; err != nil {
			t.Fatalf("removal after the write: %v", err)
		}
		if _, err := f.catalog.RecordPage(ctx, f.a1, source.ID, catalogRun2, []catalog.Entry{catalogEntry("b.pdf")}); !errors.Is(err, sources.ErrNotFound) {
			t.Fatalf("write after the removal: %v", err)
		}
	})
}

func TestCatalogListPagesByPath(t *testing.T) {
	eachSourceCluster(t, func(t *testing.T, f *sourceFixture) {
		ctx := t.Context()
		source, other := f.source(t, f.a1, f.actorA, "Archives"), f.source(t, f.a1, f.actorA, "Other")
		if page, err := f.catalog.List(ctx, f.a1, source.ID, catalog.ListRequest{Limit: 10}); err != nil || len(page.Entries) != 0 || page.Next != "" {
			t.Fatalf("empty catalog = %+v, %v", page, err)
		}

		// Byte order: upper case, then lower case, then accented letters.
		paths := []string{"é.pdf", "b/2.pdf", "B.pdf", "a.pdf", "b/1.pdf"}
		var entries []catalog.Entry
		for _, path := range paths {
			entries = append(entries, catalogEntry(path))
		}
		stored := f.record(t, f.a1, source.ID, catalogRun1, entries...)
		otherEntry := f.record(t, f.a1, other.ID, catalogRun1, catalogEntry("0.pdf"))[0]
		want := []string{"B.pdf", "a.pdf", "b/1.pdf", "b/2.pdf", "é.pdf"}

		var got []string
		after := ""
		for pages := 0; ; pages++ {
			page, err := f.catalog.List(ctx, f.a1, source.ID, catalog.ListRequest{Limit: 2, After: after})
			if err != nil {
				t.Fatal(err)
			}
			for _, entry := range page.Entries {
				got = append(got, entry.Path)
			}
			if page.Next == "" {
				if pages != 2 {
					t.Fatalf("read %d pages, want 3", pages+1)
				}
				break
			}
			if page.Next != page.Entries[len(page.Entries)-1].ID {
				t.Fatalf("next = %q, want the last entry", page.Next)
			}
			after = page.Next
		}
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Fatalf("listing = %v, want %v", got, want)
		}
		if page, err := f.catalog.List(ctx, f.a1, source.ID, catalog.ListRequest{Limit: len(paths)}); err != nil || len(page.Entries) != len(paths) || page.Next != "" {
			t.Fatalf("exact page = %d entries, next %q, %v", len(page.Entries), page.Next, err)
		}

		// Filters, alone and together.
		if err := f.appExec(t, sourceTenantA, `UPDATE catalog_entries SET missed=true, content_state='unchanged' WHERE id=$1`, stored[1].ID); err != nil {
			t.Fatal(err)
		}
		if err := f.appExec(t, sourceTenantA, `UPDATE catalog_entries SET content_state='failed' WHERE id=$1`, stored[2].ID); err != nil {
			t.Fatal(err)
		}
		state := func(value catalog.ContentState) *catalog.ContentState { return &value }
		flag := func(value bool) *bool { return &value }
		for name, test := range map[string]struct {
			filter catalog.Filter
			want   []string
		}{
			"new":                  {catalog.Filter{State: state(catalog.ContentNew)}, []string{"a.pdf", "b/1.pdf", "é.pdf"}},
			"failed":               {catalog.Filter{State: state(catalog.ContentFailed)}, []string{"B.pdf"}},
			"missed":               {catalog.Filter{Missed: flag(true)}, []string{"b/2.pdf"}},
			"seen":                 {catalog.Filter{Missed: flag(false)}, []string{"B.pdf", "a.pdf", "b/1.pdf", "é.pdf"}},
			"missed and new":       {catalog.Filter{State: state(catalog.ContentNew), Missed: flag(true)}, nil},
			"missed and unchanged": {catalog.Filter{State: state(catalog.ContentUnchanged), Missed: flag(true)}, []string{"b/2.pdf"}},
		} {
			page, err := f.catalog.List(ctx, f.a1, source.ID, catalog.ListRequest{Limit: 10, Filter: test.filter})
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			var paths []string
			for _, entry := range page.Entries {
				paths = append(paths, entry.Path)
			}
			if strings.Join(paths, ",") != strings.Join(test.want, ",") {
				t.Errorf("%s: %v, want %v", name, paths, test.want)
			}
		}

		// A cursor from another source or of a removed entry is stale.
		if _, err := f.catalog.List(ctx, f.a1, source.ID, catalog.ListRequest{Limit: 2, After: otherEntry.ID}); !errors.Is(err, catalog.ErrStaleCursor) {
			t.Fatalf("cursor of another source: %v", err)
		}
		if err := f.appExec(t, sourceTenantA, `DELETE FROM indexing_tasks WHERE entry_id=$1`, stored[3].ID); err != nil {
			t.Fatal(err)
		}
		if err := f.appExec(t, sourceTenantA, `DELETE FROM catalog_entries WHERE id=$1`, stored[3].ID); err != nil {
			t.Fatal(err)
		}
		if _, err := f.catalog.List(ctx, f.a1, source.ID, catalog.ListRequest{Limit: 2, After: stored[3].ID}); !errors.Is(err, catalog.ErrStaleCursor) {
			t.Fatalf("cursor of a removed entry: %v", err)
		}
		if _, err := f.catalog.List(ctx, f.a1, source.ID, catalog.ListRequest{Limit: 0}); !errors.Is(err, catalog.ErrInvalidEntry) {
			t.Fatalf("zero limit: %v", err)
		}
	})
}

func TestCatalogPurgeRemovesTheEntriesOfItsOwner(t *testing.T) {
	eachSourceCluster(t, func(t *testing.T, f *sourceFixture) {
		ctx := t.Context()
		a1, removed := f.source(t, f.a1, f.actorA, "Archives"), f.source(t, f.a1, f.actorA, "Removed")
		a2, b1 := f.source(t, f.a2, f.actorA, "Archives"), f.source(t, f.b1, f.actorB, "Archives")
		f.record(t, f.a1, a1.ID, catalogRun1, catalogEntry("a.pdf"))
		f.record(t, f.a1, removed.ID, catalogRun1, catalogEntry("a.pdf"))
		f.record(t, f.a2, a2.ID, catalogRun1, catalogEntry("a.pdf"))
		f.record(t, f.b1, b1.ID, catalogRun1, catalogEntry("a.pdf"))
		if err := f.store.Delete(ctx, f.a1, f.actorA, removed.ID); err != nil {
			t.Fatal(err)
		}

		// A hook that forgets the catalog leaves its foreign key in the way:
		// the purge fails and rolls back.
		var hook string
		if err := f.owner.QueryRow(ctx, `SELECT pg_get_functiondef('public.purge_product_resources(text,uuid,uuid)'::regprocedure)`).Scan(&hook); err != nil {
			t.Fatal(err)
		}
		if _, err := f.owner.Exec(ctx, `CREATE OR REPLACE FUNCTION purge_product_resources(kind text, scope uuid, target uuid) RETURNS void
			LANGUAGE plpgsql SET search_path = pg_catalog AS $$ BEGIN
				IF kind = 'organization' THEN DELETE FROM public.sources WHERE tenant_id = scope AND organization_id = target; END IF;
				PERFORM public.purge_index_resources(kind, scope, target); END $$`); err != nil {
			t.Fatal(err)
		}
		if err := f.purgeDue(t, "organization", sourceTenantA, sourceOrgA1); err == nil {
			t.Fatal("a purge that leaves catalog entries behind succeeded")
		}
		if f.countEntries(t, sourceTenantA) != 3 || f.countSources(t, sourceTenantA) != 2 {
			t.Fatal("a failed purge removed entries or sources")
		}
		if _, err := f.owner.Exec(ctx, hook); err != nil {
			t.Fatal(err)
		}
		if count, err := NewLifecycleStore(f.worker).PurgeDue(ctx); err != nil || count != 1 {
			t.Fatalf("retried organization purge=%d %v", count, err)
		}
		// The organization purge removed the entries the removed source left.
		if f.countEntries(t, sourceTenantA) != 1 {
			t.Fatalf("tenant A keeps %d entries after the purge of A1, want those of A2", f.countEntries(t, sourceTenantA))
		}
		if page, err := f.catalog.List(ctx, f.a2, a2.ID, catalog.ListRequest{Limit: 10}); err != nil || len(page.Entries) != 1 {
			t.Fatalf("the sibling organization lost its entries: %+v, %v", page, err)
		}

		if err := f.purgeDue(t, "tenant", sourceTenantA, sourceTenantA); err != nil {
			t.Fatalf("tenant purge: %v", err)
		}
		if f.countEntries(t, sourceTenantA) != 0 {
			t.Fatal("a purged tenant kept entries")
		}
		if f.countEntries(t, sourceTenantB) != 1 {
			t.Fatal("the other tenant lost its entries")
		}
	})
}

func TestCatalogMigrationRollback(t *testing.T) {
	for _, variable := range indexClusterVariables {
		t.Run(variable, func(t *testing.T) {
			databaseURL := os.Getenv(variable)
			if databaseURL == "" {
				t.Skip(variable + " is not set")
			}
			ctx := context.Background()
			engine, owner, err := newMigrationEngine(ctx, databaseURL)
			if err != nil {
				t.Fatal(err)
			}
			if err := engine.Down(); err != nil && !errors.Is(err, migrate.ErrNoChange) && !errors.Is(err, migrate.ErrNilVersion) {
				t.Fatalf("clear database: %v", err)
			}
			t.Cleanup(func() {
				_, _ = owner.Exec(`UPDATE schema_migrations SET version=25, dirty=false WHERE dirty AND version=24`)
				for _, table := range []string{"catalog_entries", "source_credentials", "sources"} {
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
			forced := func() bool {
				t.Helper()
				var force bool
				if err := owner.QueryRow(`SELECT relforcerowsecurity FROM pg_class WHERE oid = 'public.catalog_entries'::regclass`).Scan(&force); err != nil {
					t.Fatal(err)
				}
				return force
			}
			if err := engine.Steps(24); err != nil {
				t.Fatalf("migrate to 24: %v", err)
			}
			before := hook()
			if err := engine.Steps(1); err != nil {
				t.Fatalf("migrate to 25: %v", err)
			}
			if body := hook(); !strings.Contains(body, "DELETE FROM public.catalog_entries") || !strings.Contains(body, "DELETE FROM public.sources") ||
				!strings.Contains(body, "public.purge_index_resources(kind, scope, target)") {
				t.Fatalf("hook after 000025 = %q", body)
			}
			var public bool
			if err := owner.QueryRow(`SELECT has_function_privilege('public', 'public.purge_product_resources(text,uuid,uuid)', 'EXECUTE')`).Scan(&public); err != nil || public {
				t.Fatalf("hook executable by PUBLIC=%t %v", public, err)
			}
			if !forced() {
				t.Fatal("catalog entries are not under forced row security")
			}

			// A rollback that would discard entries is refused.
			const tenant, organization, source = "96000000-0000-4000-8000-0000000000f1", "96000000-0000-4000-8000-0000000000f2", "96000000-0000-4000-8000-0000000000f3"
			for _, statement := range []string{
				`INSERT INTO tenants (id, slug, name) VALUES ('` + tenant + `', 'catalog', 'Catalog')`,
				`SELECT set_config('app.tenant_id', '` + tenant + `', false)`,
				`INSERT INTO organizations (id, tenant_id, slug, name) VALUES ('` + organization + `', '` + tenant + `', 'main', 'Main')`,
				`INSERT INTO sources (id, tenant_id, organization_id, provider, name, location) VALUES ('` + source + `', '` + tenant + `', '` + organization + `', 's3', 'Kept', '{}')`,
				`INSERT INTO catalog_entries (tenant_id, organization_id, source_id, provider_id, name, path, size, modified_at, content_state, last_seen_run_id)
					VALUES ('` + tenant + `', '` + organization + `', '` + source + `', 'a.pdf', 'a.pdf', 'a.pdf', 1, now(), 'new', '` + catalogRun1 + `')`,
				`SELECT set_config('app.tenant_id', '', false)`,
			} {
				if _, err := owner.Exec(statement); err != nil {
					t.Fatalf("%s: %v", statement, err)
				}
			}
			if err := engine.Steps(-1); err == nil || !strings.Contains(err.Error(), "catalog entries exist; migration 000025 cannot be rolled back") {
				t.Fatalf("rollback over an entry = %v", err)
			}
			if _, err := owner.Exec(`UPDATE schema_migrations SET version=25, dirty=false WHERE dirty AND version=24`); err != nil {
				t.Fatal(err)
			}
			if body := hook(); !strings.Contains(body, "DELETE FROM public.catalog_entries") {
				t.Fatal("a refused rollback replaced the hook")
			}
			if !forced() {
				t.Fatal("a refused rollback lifted forced row security")
			}
			if _, err := owner.Exec(`ALTER TABLE catalog_entries NO FORCE ROW LEVEL SECURITY`); err != nil {
				t.Fatal(err)
			}
			if _, err := owner.Exec(`DELETE FROM catalog_entries`); err != nil {
				t.Fatal(err)
			}
			if err := engine.Steps(-1); err != nil {
				t.Fatalf("roll back 000025: %v", err)
			}
			var table bool
			if err := owner.QueryRow(`SELECT to_regclass('public.catalog_entries') IS NOT NULL`).Scan(&table); err != nil || table {
				t.Fatalf("catalog table after rollback=%t %v", table, err)
			}
			if body := hook(); strings.TrimSpace(body) != strings.TrimSpace(before) {
				t.Fatalf("hook after rollback = %q, want the 000024 hook %q", body, before)
			}
			if err := engine.Steps(1); err != nil {
				t.Fatalf("migrate to 25 again: %v", err)
			}
		})
	}
}
