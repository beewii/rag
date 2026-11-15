package service

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/beewii/rag/internal/core/collections/domain"
)

const account = "11111111-2222-4333-8444-555555555555"

type fakeAccess struct {
	collections []string
	entries     []string
	calls       []string
	limit       int
	collection  string
	err         error
}

func (f *fakeAccess) ReadableCollections(_ context.Context, _ domain.Scope, accountID string) ([]string, error) {
	f.calls = append(f.calls, "collections:"+accountID)
	return f.collections, f.err
}

func (f *fakeAccess) ReadableEntries(_ context.Context, _ domain.Scope, accountID, collectionID string, limit int) ([]string, error) {
	f.calls = append(f.calls, "entries:"+accountID)
	f.limit, f.collection = limit, collectionID
	if limit < len(f.entries) {
		return f.entries[:limit], f.err
	}
	return f.entries, f.err
}

func newAccess(t *testing.T, store *fakeAccess) (*Access, domain.Scope) {
	t.Helper()
	access, err := NewAccess(store)
	if err != nil {
		t.Fatal(err)
	}
	scope, err := domain.NewScope(tenant, organization)
	if err != nil {
		t.Fatal(err)
	}
	return access, scope
}

func TestAccessNeedsAStore(t *testing.T) {
	if _, err := NewAccess(nil); err == nil {
		t.Fatal("an access service without a store was built")
	}
}

func TestReadableEntriesOfEveryReadableCollection(t *testing.T) {
	store := &fakeAccess{collections: []string{collectionID}, entries: []string{entryA, entryB}}
	access, scope := newAccess(t, store)
	entries, err := access.ReadableEntries(t.Context(), scope, account, "")
	if err != nil || len(entries) != 2 || store.collection != "" {
		t.Fatalf("entries = %v, %v, collection %q", entries, err, store.collection)
	}
	// One more than the bound is asked, to tell a full set from an overflow.
	if store.limit != domain.MaxReadableEntries+1 {
		t.Fatalf("limit = %d", store.limit)
	}
	readable, err := access.ReadableCollections(t.Context(), scope, account)
	if err != nil || len(readable) != 1 || readable[0] != collectionID {
		t.Fatalf("collections = %v, %v", readable, err)
	}
}

func TestReadableEntriesOfANamedCollection(t *testing.T) {
	store := &fakeAccess{collections: []string{collectionID}, entries: []string{entryA}}
	access, scope := newAccess(t, store)
	if entries, err := access.ReadableEntries(t.Context(), scope, account, collectionID); err != nil || len(entries) != 1 || store.collection != collectionID {
		t.Fatalf("entries = %v, %v, collection %q", entries, err, store.collection)
	}
	// A collection the member may not read, or a malformed one, answers as
	// an unknown one, and never falls back to the rest of the readable set.
	for _, other := range []string{"4f8b2a1c-3d5e-4f60-8a7b-9c0d1e2f3a4c", "collection"} {
		store.calls = nil
		if entries, err := access.ReadableEntries(t.Context(), scope, account, other); !errors.Is(err, domain.ErrNotFound) || entries != nil {
			t.Errorf("unreadable %q = %v, %v", other, entries, err)
		}
		for _, call := range store.calls {
			if call == "entries:"+account {
				t.Errorf("unreadable %q read entries", other)
			}
		}
	}
}

func TestReadableEntriesAreEmptyOrBoundedNeverWidened(t *testing.T) {
	store := &fakeAccess{}
	access, scope := newAccess(t, store)
	if entries, err := access.ReadableEntries(t.Context(), scope, account, ""); err != nil || len(entries) != 0 {
		t.Fatalf("empty set = %v, %v", entries, err)
	}
	full := make([]string, domain.MaxReadableEntries+1)
	for i := range full {
		full[i] = fmt.Sprintf("00000000-0000-4000-8000-%012d", i)
	}
	store.entries = full[:domain.MaxReadableEntries]
	if entries, err := access.ReadableEntries(t.Context(), scope, account, ""); err != nil || len(entries) != domain.MaxReadableEntries {
		t.Fatalf("a full set = %d, %v", len(entries), err)
	}
	store.entries = full
	if entries, err := access.ReadableEntries(t.Context(), scope, account, ""); !errors.Is(err, domain.ErrTooManyEntries) || entries != nil {
		t.Fatalf("an overflow = %d, %v", len(entries), err)
	}
}

func TestAccessValidatesBeforeTheStoreAndWrapsItsErrors(t *testing.T) {
	store := &fakeAccess{}
	access, scope := newAccess(t, store)
	if _, err := access.ReadableEntries(t.Context(), scope, "account", ""); !errors.Is(err, domain.ErrInvalidScope) {
		t.Fatalf("malformed account = %v", err)
	}
	if _, err := access.ReadableCollections(t.Context(), domain.Scope{}, account); !errors.Is(err, domain.ErrInvalidScope) {
		t.Fatalf("zero scope = %v", err)
	}
	if len(store.calls) != 0 {
		t.Fatalf("invalid requests reached the store: %v", store.calls)
	}
	store.err = errors.New("database unavailable")
	if _, err := access.ReadableEntries(t.Context(), scope, account, ""); !errors.Is(err, store.err) {
		t.Fatalf("store failure = %v", err)
	}
}
