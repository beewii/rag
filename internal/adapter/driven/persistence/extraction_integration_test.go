//go:build integration

package persistence

import (
	"errors"
	"testing"

	"github.com/beewii/rag/internal/core/sources/catalog"
	sources "github.com/beewii/rag/internal/core/sources/domain"
)

func TestRecordExtractionKeepsTheOutcomeOfOneRevision(t *testing.T) {
	eachSyncCluster(t, func(t *testing.T, h *syncHarness) {
		ctx := t.Context()
		source := h.withCredential(t, h.a1, h.actorA, "Archives", h.keyring)
		worker, store := h.worker(t, newPagedConnector(3), &recordingIndex{})
		worker.Process(ctx, h.claim(t, store))
		entries := byProvider(h.catalog(t, h.a1, source.ID))
		entry, err := h.sourceFixture.catalog.Get(ctx, h.a1, source.ID, entries["doc-001"].ID)
		if err != nil || entry.Revision != 1 || entry.Extraction != (catalog.Extraction{State: catalog.ExtractionPending}) {
			t.Fatalf("new entry = %+v, %v", entry, err)
		}

		extracted := catalog.Extraction{State: catalog.ExtractionExtracted, OCR: true}
		for range 2 {
			if err := h.sourceFixture.catalog.RecordExtraction(ctx, h.a1, source.ID, entry.ID, 1, extracted); err != nil {
				t.Fatal(err)
			}
		}
		if got, _ := h.sourceFixture.catalog.Get(ctx, h.a1, source.ID, entry.ID); got.Extraction != extracted || got.Revision != 1 || got.State != entry.State {
			t.Fatalf("recorded entry = %+v", got)
		}
		if err := h.sourceFixture.catalog.RecordExtraction(ctx, h.a1, source.ID, entry.ID, 2, catalog.Extraction{State: catalog.ExtractionPending}); !errors.Is(err, catalog.ErrStaleRevision) {
			t.Fatalf("stale revision = %v", err)
		}
		if err := h.sourceFixture.catalog.RecordExtraction(ctx, h.a1, source.ID, entry.ID, 1, catalog.Extraction{State: catalog.ExtractionFailed}); !errors.Is(err, catalog.ErrInvalidEntry) {
			t.Fatalf("a failure without a reason = %v", err)
		}
		for _, scope := range []sources.Scope{h.a2, h.b1} {
			if err := h.sourceFixture.catalog.RecordExtraction(ctx, scope, source.ID, entry.ID, 1, extracted); !errors.Is(err, sources.ErrNotFound) {
				t.Errorf("record from another scope = %v", err)
			}
		}
		if err := h.sourceFixture.catalog.RecordExtraction(ctx, h.a1, source.ID, "94000000-0000-4000-8000-0000000000ff", 1, extracted); !errors.Is(err, sources.ErrNotFound) {
			t.Errorf("unknown entry = %v", err)
		}
		if err := h.store.Delete(ctx, h.a1, h.actorA, source.ID); err != nil {
			t.Fatal(err)
		}
		if err := h.sourceFixture.catalog.RecordExtraction(ctx, h.a1, source.ID, entry.ID, 1, extracted); !errors.Is(err, sources.ErrNotFound) {
			t.Errorf("record for a removed source = %v", err)
		}
	})
}

func TestAContentChangeMakesTheExtractionPendingAgain(t *testing.T) {
	eachSyncCluster(t, func(t *testing.T, h *syncHarness) {
		ctx := t.Context()
		source := h.withCredential(t, h.a1, h.actorA, "Archives", h.keyring)
		connector := newPagedConnector(150)
		worker, store := h.worker(t, connector, &recordingIndex{})
		worker.Process(ctx, h.claim(t, store))
		entries := byProvider(h.catalog(t, h.a1, source.ID))
		failed := catalog.Extraction{State: catalog.ExtractionFailed, Reason: catalog.ReasonCorrupted}
		for _, id := range []string{"doc-005", "doc-120"} {
			if err := h.sourceFixture.catalog.RecordExtraction(ctx, h.a1, source.ID, entries[id].ID, 1, failed); err != nil {
				t.Fatal(err)
			}
		}

		// doc-005 changes, on the first page; doc-120 does not, on the second.
		connector.versions["doc-005"] = `"etag-new"`
		h.due(t, source.ID)
		worker.Process(ctx, h.claim(t, store))
		changed, _ := h.sourceFixture.catalog.Get(ctx, h.a1, source.ID, entries["doc-005"].ID)
		if changed.Revision != 2 || changed.Extraction != (catalog.Extraction{State: catalog.ExtractionPending}) {
			t.Fatalf("changed entry = revision %d, %+v", changed.Revision, changed.Extraction)
		}
		kept, _ := h.sourceFixture.catalog.Get(ctx, h.a1, source.ID, entries["doc-120"].ID)
		if kept.Revision != 1 || kept.Extraction != failed {
			t.Fatalf("unchanged entry = revision %d, %+v", kept.Revision, kept.Extraction)
		}
		// An extraction of the previous revision no longer lands.
		if err := h.sourceFixture.catalog.RecordExtraction(ctx, h.a1, source.ID, changed.ID, 1, failed); !errors.Is(err, catalog.ErrStaleRevision) {
			t.Fatalf("record of the previous revision = %v", err)
		}

		// A discovery that sees the same content keeps both.
		h.due(t, source.ID)
		worker.Process(ctx, h.claim(t, store))
		if again, _ := h.sourceFixture.catalog.Get(ctx, h.a1, source.ID, changed.ID); again.Revision != 2 {
			t.Fatalf("an unchanged discovery moved the revision to %d", again.Revision)
		}
		if again, _ := h.sourceFixture.catalog.Get(ctx, h.a1, source.ID, kept.ID); again.Extraction != failed {
			t.Fatalf("an unchanged discovery reset the outcome: %+v", again.Extraction)
		}
	})
}
