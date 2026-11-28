package collectionaccess

import (
	"context"
	"errors"
	"testing"

	collections "github.com/beewii/rag/internal/core/collections/domain"
	indexing "github.com/beewii/rag/internal/core/indexing/domain"
)

const (
	tenant       = "0b9f6d1e-5a52-4d0a-9d3e-6f1f0a3c2b10"
	organization = "7c1d2e3f-4a5b-4c6d-8e7f-901a2b3c4d5e"
	account      = "11111111-2222-4333-8444-555555555555"
	collection   = "21111111-2222-4333-8444-555555555555"
)

type fakeAccess struct {
	entries []string
	err     error
	scope   collections.Scope
	asked   string
}

func (f *fakeAccess) ReadableEntries(_ context.Context, scope collections.Scope, accountID, collectionID string) ([]string, error) {
	f.scope, f.asked = scope, accountID+"/"+collectionID
	return f.entries, f.err
}

func TestReadableDocumentsAreTheReadableEntries(t *testing.T) {
	access := &fakeAccess{entries: []string{"e1", "e2"}}
	adapter, err := New(access)
	if err != nil {
		t.Fatal(err)
	}
	scope, _ := indexing.NewScope(tenant, organization)
	documents, err := adapter.ReadableDocuments(context.Background(), scope, account, collection)
	if err != nil || len(documents) != 2 || access.asked != account+"/"+collection || access.scope.TenantID() != tenant || access.scope.OrganizationID() != organization {
		t.Fatalf("documents = %v, %v, asked %q in %+v", documents, err, access.asked, access.scope)
	}
}

func TestReadableDocumentsTranslateTheErrorsOfAccess(t *testing.T) {
	scope, _ := indexing.NewScope(tenant, organization)
	other := errors.New("database unavailable")
	for given, want := range map[error]error{
		collections.ErrNotFound:       indexing.ErrUnknownCollection,
		collections.ErrTooManyEntries: indexing.ErrTooManyDocuments,
		collections.ErrInvalidScope:   indexing.ErrInvalidScope,
		other:                         other,
	} {
		adapter, _ := New(&fakeAccess{entries: []string{"e1"}, err: given})
		if documents, err := adapter.ReadableDocuments(context.Background(), scope, account, ""); !errors.Is(err, want) || documents != nil {
			t.Errorf("%v = %v, %v, want %v", given, documents, err, want)
		}
	}
	adapter, _ := New(&fakeAccess{})
	if _, err := adapter.ReadableDocuments(context.Background(), indexing.Scope{}, account, ""); !errors.Is(err, indexing.ErrInvalidScope) {
		t.Fatalf("zero scope = %v", err)
	}
	if _, err := New(nil); err == nil {
		t.Fatal("an adapter without access was built")
	}
}

// The two contexts bound the readable set alike: what access returns, the
// index accepts.
func TestTheReadableBoundIsTheSearchBound(t *testing.T) {
	if collections.MaxReadableEntries != indexing.MaxSearchDocuments {
		t.Fatalf("MaxReadableEntries = %d, MaxSearchDocuments = %d", collections.MaxReadableEntries, indexing.MaxSearchDocuments)
	}
}
