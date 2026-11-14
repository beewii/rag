package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/beewii/rag/internal/core/collections/domain"
)

const (
	tenant       = "0b9f6d1e-5a52-4d0a-9d3e-6f1f0a3c2b10"
	organization = "7c1d2e3f-4a5b-4c6d-8e7f-901a2b3c4d5e"
	collectionID = "4f8b2a1c-3d5e-4f60-8a7b-9c0d1e2f3a4b"
)

var (
	actor   = domain.Actor{UserID: organization, RequestID: strings.Repeat("a", 32)}
	version = time.Date(2026, 11, 14, 10, 0, 0, 123456000, time.UTC)
)

type fakeStore struct {
	calls   []string
	created domain.Collection
	updated domain.Collection
	version time.Time
	err     error
}

func (f *fakeStore) List(context.Context, domain.Scope) ([]domain.Collection, error) {
	f.calls = append(f.calls, "list")
	return []domain.Collection{{ID: collectionID, Name: "Contracts"}}, f.err
}

func (f *fakeStore) Get(_ context.Context, _ domain.Scope, id string) (domain.Collection, error) {
	f.calls = append(f.calls, "get")
	return domain.Collection{ID: id, Name: "Contracts"}, f.err
}

func (f *fakeStore) Create(_ context.Context, _ domain.Scope, _ domain.Actor, item domain.Collection) (domain.Collection, error) {
	f.calls = append(f.calls, "create")
	f.created = item
	item.ID, item.UpdatedAt = collectionID, version
	return item, f.err
}

func (f *fakeStore) Update(_ context.Context, _ domain.Scope, _ domain.Actor, item domain.Collection, version time.Time) (domain.Collection, error) {
	f.calls = append(f.calls, "update")
	f.updated, f.version = item, version
	return item, f.err
}

func (f *fakeStore) Delete(context.Context, domain.Scope, domain.Actor, string) error {
	f.calls = append(f.calls, "delete")
	return f.err
}

func newService(t *testing.T, store *fakeStore) (*Collections, domain.Scope) {
	t.Helper()
	service, err := New(store)
	if err != nil {
		t.Fatal(err)
	}
	scope, err := domain.NewScope(tenant, organization)
	if err != nil {
		t.Fatal(err)
	}
	return service, scope
}

func TestNewNeedsAStore(t *testing.T) {
	if _, err := New(nil); err == nil {
		t.Fatal("New(nil) succeeded")
	}
}

func TestCreateNormalizesAndIgnoresTheIdentifierAndVersionOfTheDraft(t *testing.T) {
	store := &fakeStore{}
	service, scope := newService(t, store)
	created, err := service.Create(context.Background(), scope, actor, domain.Collection{ID: "planted", Name: " Contracts ", Description: " Signed ", UpdatedAt: version})
	if err != nil {
		t.Fatal(err)
	}
	if store.created != (domain.Collection{Name: "Contracts", Description: "Signed"}) {
		t.Fatalf("stored draft = %+v", store.created)
	}
	if created.ID != collectionID || !created.UpdatedAt.Equal(version) {
		t.Fatalf("created = %+v", created)
	}
}

func TestEditPassesTheVersionItIsBasedOn(t *testing.T) {
	store := &fakeStore{}
	service, scope := newService(t, store)
	if _, err := service.Edit(context.Background(), scope, actor, domain.Collection{ID: collectionID, Name: " Renamed ", UpdatedAt: version}); err != nil {
		t.Fatal(err)
	}
	if store.updated.Name != "Renamed" || store.updated.ID != collectionID || !store.version.Equal(version) {
		t.Fatalf("update = %+v at %v", store.updated, store.version)
	}
}

func TestEditNeedsAVersion(t *testing.T) {
	store := &fakeStore{}
	service, scope := newService(t, store)
	if _, err := service.Edit(context.Background(), scope, actor, domain.Collection{ID: collectionID, Name: "Renamed"}); !errors.Is(err, domain.ErrInvalidCollection) {
		t.Fatalf("err = %v, want ErrInvalidCollection", err)
	}
	if len(store.calls) != 0 {
		t.Fatalf("store called: %v", store.calls)
	}
}

func TestInvalidInputNeverReachesTheStore(t *testing.T) {
	store := &fakeStore{}
	service, scope := newService(t, store)
	ctx := context.Background()
	stranger := domain.Actor{UserID: organization}
	checks := map[string]error{}
	_, checks["list without scope"] = service.List(ctx, domain.Scope{})
	_, checks["read without scope"] = service.Collection(ctx, domain.Scope{}, collectionID)
	_, checks["read bad id"] = service.Collection(ctx, scope, "planted")
	_, checks["create without actor"] = service.Create(ctx, scope, stranger, domain.Collection{Name: "Contracts"})
	_, checks["create bad name"] = service.Create(ctx, scope, actor, domain.Collection{Name: " "})
	_, checks["edit bad id"] = service.Edit(ctx, scope, actor, domain.Collection{ID: "planted", Name: "Contracts", UpdatedAt: version})
	_, checks["edit bad name"] = service.Edit(ctx, scope, actor, domain.Collection{ID: collectionID, UpdatedAt: version})
	checks["remove without actor"] = service.Remove(ctx, scope, stranger, collectionID)
	checks["remove bad id"] = service.Remove(ctx, scope, actor, "planted")
	for name, err := range checks {
		if !errors.Is(err, domain.ErrInvalidScope) && !errors.Is(err, domain.ErrInvalidCollection) {
			t.Errorf("%s: err = %v, want a validation error", name, err)
		}
	}
	if len(store.calls) != 0 {
		t.Fatalf("store called: %v", store.calls)
	}
}

func TestStoreErrorsAreWrapped(t *testing.T) {
	store := &fakeStore{err: domain.ErrConflict}
	service, scope := newService(t, store)
	ctx := context.Background()
	_, listErr := service.List(ctx, scope)
	_, readErr := service.Collection(ctx, scope, collectionID)
	_, createErr := service.Create(ctx, scope, actor, domain.Collection{Name: "Contracts"})
	_, editErr := service.Edit(ctx, scope, actor, domain.Collection{ID: collectionID, Name: "Contracts", UpdatedAt: version})
	removeErr := service.Remove(ctx, scope, actor, collectionID)
	for _, err := range []error{listErr, readErr, createErr, editErr, removeErr} {
		if !errors.Is(err, domain.ErrConflict) || err == domain.ErrConflict {
			t.Errorf("err = %v, want a wrapped ErrConflict", err)
		}
	}
}
