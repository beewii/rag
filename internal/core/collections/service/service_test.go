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
	calls     []string
	created   domain.Collection
	updated   domain.Collection
	version   time.Time
	query     domain.DocumentQuery
	selection []string
	err       error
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

func (f *fakeStore) Documents(_ context.Context, _ domain.Scope, _ string, query domain.DocumentQuery) (domain.DocumentPage, error) {
	f.calls, f.query = append(f.calls, "documents"), query
	return domain.DocumentPage{}, f.err
}

func (f *fakeStore) Candidates(_ context.Context, _ domain.Scope, _ string, query domain.DocumentQuery) (domain.DocumentPage, error) {
	f.calls, f.query = append(f.calls, "candidates"), query
	return domain.DocumentPage{}, f.err
}

func (f *fakeStore) Sources(context.Context, domain.Scope) ([]domain.Source, error) {
	f.calls = append(f.calls, "sources")
	return nil, f.err
}

func (f *fakeStore) AddDocuments(_ context.Context, _ domain.Scope, _ domain.Actor, _ string, entryIDs []string) (int, error) {
	f.calls, f.selection = append(f.calls, "add"), entryIDs
	return len(entryIDs), f.err
}

func (f *fakeStore) RemoveDocuments(_ context.Context, _ domain.Scope, _ domain.Actor, _ string, entryIDs []string) (int, error) {
	f.calls, f.selection = append(f.calls, "remove-documents"), entryIDs
	return len(entryIDs), f.err
}

func (f *fakeStore) Grants(context.Context, domain.Scope, string) ([]domain.Grant, error) {
	f.calls = append(f.calls, "grants")
	return nil, f.err
}

func (f *fakeStore) Grantees(context.Context, domain.Scope, string) ([]domain.Grantee, error) {
	f.calls = append(f.calls, "grantees")
	return nil, f.err
}

func (f *fakeStore) Grant(_ context.Context, _ domain.Scope, _ domain.Actor, _ string, kind domain.SubjectKind, _ string) (bool, error) {
	f.calls = append(f.calls, "grant:"+string(kind))
	return true, f.err
}

func (f *fakeStore) Revoke(_ context.Context, _ domain.Scope, _ domain.Actor, _ string, kind domain.SubjectKind, _ string) (bool, error) {
	f.calls = append(f.calls, "revoke:"+string(kind))
	return true, f.err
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

const (
	entryA = "00000000-0000-4000-8000-00000000000a"
	entryB = "00000000-0000-4000-8000-00000000000b"
)

func TestDocumentChangesNormalizeTheSelectionBeforeTheStore(t *testing.T) {
	store := &fakeStore{}
	service, scope := newService(t, store)
	if added, err := service.AddDocuments(t.Context(), scope, actor, collectionID, []string{entryB, entryA, entryB}); err != nil || added != 2 {
		t.Fatalf("add = %d, %v", added, err)
	}
	if len(store.selection) != 2 || store.selection[0] != entryA || store.selection[1] != entryB {
		t.Fatalf("selection = %v, want it sorted without duplicates", store.selection)
	}
	if removed, err := service.RemoveDocuments(t.Context(), scope, actor, collectionID, []string{entryA}); err != nil || removed != 1 {
		t.Fatalf("remove = %d, %v", removed, err)
	}

	store.calls = nil
	for name, call := range map[string]func() error{
		"no selection": func() error { _, err := service.AddDocuments(t.Context(), scope, actor, collectionID, nil); return err },
		"bad entry": func() error {
			_, err := service.RemoveDocuments(t.Context(), scope, actor, collectionID, []string{"entry"})
			return err
		},
		"bad collection": func() error {
			_, err := service.AddDocuments(t.Context(), scope, actor, "collection", []string{entryA})
			return err
		},
		"no actor": func() error {
			_, err := service.AddDocuments(t.Context(), scope, domain.Actor{}, collectionID, []string{entryA})
			return err
		},
		"no scope": func() error {
			_, err := service.RemoveDocuments(t.Context(), domain.Scope{}, actor, collectionID, []string{entryA})
			return err
		},
		"bad query": func() error {
			_, err := service.Candidates(t.Context(), scope, collectionID, domain.DocumentQuery{})
			return err
		},
	} {
		if err := call(); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if len(store.calls) != 0 {
		t.Fatalf("invalid requests reached the store: %v", store.calls)
	}
}

func TestDocumentListingsKeepTheFiltersForTheCandidatesOnly(t *testing.T) {
	store := &fakeStore{}
	service, scope := newService(t, store)
	query := domain.DocumentQuery{SourceID: organization, Contains: " report ", Limit: 50}
	if _, err := service.Candidates(t.Context(), scope, collectionID, query); err != nil || store.query.SourceID != organization || store.query.Contains != "report" {
		t.Fatalf("candidates query = %+v, %v", store.query, err)
	}
	if _, err := service.Documents(t.Context(), scope, collectionID, query); err != nil || store.query.SourceID != "" || store.query.Contains != "" || store.query.Limit != 50 {
		t.Fatalf("documents query = %+v, %v", store.query, err)
	}
}

func TestDocumentStoreErrorsAreWrapped(t *testing.T) {
	store := &fakeStore{err: domain.ErrDocumentGone}
	service, scope := newService(t, store)
	if _, err := service.AddDocuments(t.Context(), scope, actor, collectionID, []string{entryA}); !errors.Is(err, domain.ErrDocumentGone) || !strings.Contains(err.Error(), "add collection documents") {
		t.Fatalf("add = %v", err)
	}
	store.err = domain.ErrNotFound
	if _, err := service.Documents(t.Context(), scope, collectionID, domain.DocumentQuery{Limit: 1}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("documents = %v", err)
	}
	if _, err := service.Sources(t.Context(), scope); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("sources = %v", err)
	}
}

func TestGrantsValidateTheSubjectBeforeTheStore(t *testing.T) {
	store := &fakeStore{}
	service, scope := newService(t, store)
	if given, err := service.Grant(t.Context(), scope, actor, collectionID, domain.SubjectTeam, entryA); err != nil || !given {
		t.Fatalf("grant = %v, %v", given, err)
	}
	if revoked, err := service.Revoke(t.Context(), scope, actor, collectionID, domain.SubjectMember, entryA); err != nil || !revoked {
		t.Fatalf("revoke = %v, %v", revoked, err)
	}
	if strings.Join(store.calls, ",") != "grant:team,revoke:member" {
		t.Fatalf("calls = %v", store.calls)
	}
	store.calls = nil
	for name, call := range map[string]func() error{
		"unknown kind": func() error {
			_, err := service.Grant(t.Context(), scope, actor, collectionID, "organization", entryA)
			return err
		},
		"bad subject": func() error {
			_, err := service.Revoke(t.Context(), scope, actor, collectionID, domain.SubjectTeam, "team")
			return err
		},
		"bad collection": func() error {
			_, err := service.Grant(t.Context(), scope, actor, "collection", domain.SubjectTeam, entryA)
			return err
		},
		"no actor": func() error {
			_, err := service.Grant(t.Context(), scope, domain.Actor{}, collectionID, domain.SubjectTeam, entryA)
			return err
		},
		"grants of a bad collection": func() error { _, err := service.Grants(t.Context(), scope, "collection"); return err },
		"grantees without scope":     func() error { _, err := service.Grantees(t.Context(), domain.Scope{}, collectionID); return err },
	} {
		if err := call(); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if len(store.calls) != 0 {
		t.Fatalf("invalid requests reached the store: %v", store.calls)
	}
	store.err = domain.ErrSubjectGone
	if _, err := service.Grant(t.Context(), scope, actor, collectionID, domain.SubjectMember, entryA); !errors.Is(err, domain.ErrSubjectGone) || !strings.Contains(err.Error(), "grant collection") {
		t.Fatalf("grant = %v", err)
	}
}
