package collectionaccess

import (
	"context"
	"errors"
	"testing"

	collections "github.com/beewii/rag/internal/core/collections/domain"
	search "github.com/beewii/rag/internal/core/search/domain"
)

type fakeReadableSet struct {
	fakeAccess
	collections []string
	collErr     error
}

func (f *fakeReadableSet) ReadableCollections(context.Context, collections.Scope, string) ([]string, error) {
	return f.collections, f.collErr
}

func TestReadableSetIsTheReadableEntriesAndCollections(t *testing.T) {
	access := &fakeReadableSet{fakeAccess: fakeAccess{entries: []string{"e1"}}, collections: []string{collection}}
	adapter, err := NewSearch(access)
	if err != nil {
		t.Fatal(err)
	}
	scope, _ := search.NewScope(tenant, organization)
	entries, readable, err := adapter.ReadableSet(context.Background(), scope, account, collection)
	if err != nil || len(entries) != 1 || len(readable) != 1 || access.asked != account+"/"+collection || access.scope.OrganizationID() != organization {
		t.Fatalf("set = %v %v, %v, asked %q", entries, readable, err, access.asked)
	}
	if readable, err := adapter.ReadableCollectionSet(context.Background(), scope, account); err != nil || len(readable) != 1 {
		t.Fatalf("collections = %v, %v", readable, err)
	}
	// Collections are read whatever the entry set: above the bound too.
	bounded, _ := NewSearch(&fakeReadableSet{fakeAccess: fakeAccess{err: collections.ErrTooManyEntries}, collections: []string{collection}})
	if readable, err := bounded.ReadableCollectionSet(context.Background(), scope, account); err != nil || len(readable) != 1 {
		t.Fatalf("collections above the bound = %v, %v", readable, err)
	}
}

func TestReadableSetTranslatesTheErrorsOfAccess(t *testing.T) {
	scope, _ := search.NewScope(tenant, organization)
	other := errors.New("database unavailable")
	for given, want := range map[error]error{
		collections.ErrNotFound:       search.ErrNotFound,
		collections.ErrTooManyEntries: search.ErrTooManyEntries,
		collections.ErrInvalidScope:   search.ErrInvalidScope,
		other:                         other,
	} {
		for name, access := range map[string]*fakeReadableSet{
			"entries":     {fakeAccess: fakeAccess{err: given}},
			"collections": {collErr: given},
		} {
			adapter, _ := NewSearch(access)
			if entries, readable, err := adapter.ReadableSet(context.Background(), scope, account, ""); !errors.Is(err, want) || entries != nil || readable != nil {
				t.Errorf("%s %v = %v %v, %v, want %v", name, given, entries, readable, err, want)
			}
		}
		adapter, _ := NewSearch(&fakeReadableSet{collErr: given})
		if readable, err := adapter.ReadableCollectionSet(context.Background(), scope, account); !errors.Is(err, want) || readable != nil {
			t.Errorf("collections %v = %v, %v, want %v", given, readable, err, want)
		}
	}
	adapter, _ := NewSearch(&fakeReadableSet{})
	if _, _, err := adapter.ReadableSet(context.Background(), search.Scope{}, account, ""); !errors.Is(err, search.ErrInvalidScope) {
		t.Fatalf("zero scope = %v", err)
	}
	if _, err := adapter.ReadableCollectionSet(context.Background(), search.Scope{}, account); !errors.Is(err, search.ErrInvalidScope) {
		t.Fatalf("zero scope for collections = %v", err)
	}
	if _, err := NewSearch(nil); err == nil {
		t.Fatal("a search adapter without access was built")
	}
}
